from contextlib import closing
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import socket
import sqlite3
from tempfile import TemporaryDirectory
from threading import Event, Thread
import unittest
from unittest.mock import patch

import feedparser

import rss
from subscriptions import apply_command, bootstrap, state, subscriptions


class SubscriptionTests(unittest.TestCase):
    def setUp(self):
        self.temp = TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name) / 'rss.sqlite3'
        self.db = state(self.path)
        self.addCleanup(self.db.close)
        bootstrap(self.db, (), ())

    def issue(self, target, text):
        with self.db:
            return apply_command(self.db, target, text)

    def test_multiple_feeds_scoped_to_private_and_group_targets(self):
        self.issue('owner', '/rss add https://example.com/a')
        self.issue('owner', '/rss add https://example.com/b')
        self.issue('admins', 'RSS 添加 https://example.com/c')
        self.assertIn('共 2 个', self.issue('owner', '/rss list'))
        self.assertNotIn('example.com/c', self.issue('owner', '/rss list'))
        self.assertIn('共 1 个', self.issue('admins', 'RSS 列表'))
        self.assertIn('不存在', self.issue('admins', '/rss remove 1'))
        self.assertIn('已删除', self.issue('owner', '/rss remove 1'))
        self.assertEqual(len(subscriptions(self.db)), 2)
        self.assertIn('暂无', self.issue('stranger', '/rss list'))

    def test_duplicate_validation_and_pagination(self):
        self.assertIn('用法', self.issue('owner', '/rss add ftp://example.com/feed'))
        for index in range(6):
            self.issue('owner', f'/rss add https://example.com/{index}')
        self.assertIn('已订阅', self.issue('owner', '/rss add https://example.com/0'))
        self.assertIn('1/2 页', self.issue('owner', '/rss list'))
        self.assertIn('2/2 页', self.issue('owner', '/rss list 2'))
        self.assertNotIn('example.com/0', self.issue('owner', '/rss list 2'))
        self.assertIn('超出', self.issue('owner', '/rss list 3'))
        self.assertIn('用法', self.issue('owner', '/rss remove 99999999999999999999999999'))
        self.assertLess(len(self.issue('owner', '/rss help').encode()), 1800)

    def test_independent_baseline_and_targeted_outbox(self):
        self.issue('owner', '/rss add https://example.com/feed')
        first = feedparser.parse(b'<rss version="2.0"><channel><title>Site</title><item><guid>first</guid><title>First</title></item></channel></rss>')
        second = feedparser.parse(b'<rss version="2.0"><channel><title>Site</title><item><guid>second</guid><title>Second</title></item><item><guid>first</guid></item></channel></rss>')
        self.assertEqual(rss.record_entries(self.db, 1, first, False), (True, 1))
        self.issue('admins', '/rss add https://example.com/feed')
        self.assertEqual(rss.record_entries(self.db, 1, second, False), (False, 1))
        self.assertEqual(rss.record_entries(self.db, 2, second, False), (True, 2))
        pending = self.db.execute('SELECT * FROM outbox').fetchall()
        self.assertEqual(len(pending), 1)
        self.assertEqual(json.loads(pending[0]['payload'])['targets'], ['owner'])
        self.assertEqual(rss.record_entries(self.db, 1, second, False), (False, 0))
        self.issue('owner', '/rss remove 1')
        self.assertEqual(self.db.execute('SELECT count(*) FROM outbox').fetchone()[0], 0)
        self.assertEqual(self.db.execute('SELECT count(*) FROM seen').fetchone()[0], 2)
        self.assertEqual(rss.record_entries(self.db, 1, second, False), (False, 0))
        self.issue('owner', '/rss add https://example.com/feed')
        self.assertGreater(subscriptions(self.db)[-1]['id'], 2)

    def test_restart_and_one_time_environment_seeding(self):
        with closing(state(self.path)) as reopened:
            bootstrap(reopened, ('https://example.com/should-not-be-reimported',), ('owner',))
            self.assertEqual(len(subscriptions(reopened)), 0)
        self.issue('owner', '/rss add https://example.com/feed')
        with closing(state(self.path)) as reopened:
            self.assertEqual(len(subscriptions(reopened)), 1)

    def test_legacy_migration_preserves_baseline_and_pending_payload(self):
        old_path = Path(self.temp.name) / 'legacy.sqlite3'
        url = 'https://example.com/feed'
        key = hashlib.sha256(json.dumps([url, 'first'], ensure_ascii=True).encode()).hexdigest()
        payload = json.dumps({'message': 'old queued message', 'targets': ['owner'], 'idempotency_key': 'rss-old'})
        with closing(sqlite3.connect(old_path)) as db:
            db.executescript('CREATE TABLE feeds(url TEXT PRIMARY KEY); CREATE TABLE entries(seq INTEGER PRIMARY KEY,feed TEXT,item_key TEXT,pending_payload TEXT);')
            db.execute('INSERT INTO feeds VALUES (?)', (url,))
            db.execute('INSERT INTO entries VALUES (1,?,?,?)', (url, key, payload))
            db.commit()
        with closing(state(old_path)) as db:
            bootstrap(db, (url,), ('owner',))
            self.assertEqual(subscriptions(db)[0]['initialized'], 1)
            parsed = feedparser.parse(b'<rss version="2.0"><channel><item><guid>first</guid></item></channel></rss>')
            self.assertEqual(rss.record_entries(db, 1, parsed, False), (False, 0))
            self.assertEqual(db.execute('SELECT payload FROM outbox').fetchone()[0], payload)
            bootstrap(db, (url,), ('owner',))
            self.assertEqual(db.execute('SELECT count(*) FROM outbox').fetchone()[0], 1)

    def test_legacy_unsubscribe_cancels_old_merged_queue(self):
        self.issue('owner', '/rss add https://example.com/feed')
        payload = json.dumps({'message': 'legacy', 'targets': ['owner', 'admins'], 'idempotency_key': 'old'})
        with self.db:
            self.db.execute('INSERT INTO outbox(item_key,payload,legacy_feed) VALUES (?,?,?)',
                            ('old', payload, 'https://example.com/feed'))
        response = self.issue('owner', '/rss remove 1')
        self.assertIn('旧版合并', response)
        self.assertEqual(self.db.execute('SELECT count(*) FROM outbox').fetchone()[0], 0)

    def test_poll_fetches_shared_feed_once(self):
        self.issue('owner', '/rss add https://example.com/feed')
        self.issue('admins', '/rss add https://example.com/feed')
        parsed = feedparser.parse(b'<rss version="2.0"><channel><item><guid>first</guid></item></channel></rss>')
        with patch.object(rss, 'fetch_feed', return_value=parsed) as fetch:
            rss.poll(self.db, False, Event())
            fetch.assert_called_once()
        self.assertTrue(all(row['initialized'] for row in subscriptions(self.db)))

    def test_fetch_atom_and_reject_unsafe_addresses_and_redirects(self):
        class MockFeed(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                if self.path == '/redirect':
                    self.send_response(302)
                    self.send_header('Location', 'http://127.0.0.1/private')
                    self.end_headers()
                    return
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b'<feed xmlns="http://www.w3.org/2005/Atom"><title>Site</title>'
                                 b'<entry><title>Post</title><link href="/post"/></entry></feed>')

        for url in ('http://127.0.0.1/rss', 'http://[::1]/', 'http://10.0.0.1', 'http://user:pwd@example.com'):
            self.assertIn('用法', self.issue('owner', '/rss add ' + url))
        with ThreadingHTTPServer(('127.0.0.1', 0), MockFeed) as server:
            worker = Thread(target=server.serve_forever, daemon=True)
            worker.start()
            try:
                def dial(address, *args, **kwargs):
                    self.assertEqual(address, ('8.8.8.8', 80))
                    return socket.create_connection(server.server_address, timeout=2)

                addresses = [(socket.AF_INET, socket.SOCK_STREAM, 6, '', ('8.8.8.8', 80))]
                original = socket.getaddrinfo
                with patch('rss.socket.getaddrinfo', side_effect=lambda host, *a, **kw: addresses if host == 'feed.test' else original(host, *a, **kw)), \
                     patch('urllib3.util.connection.create_connection', side_effect=dial):
                    parsed = rss.fetch_feed('http://feed.test/atom')
                    self.assertEqual(parsed.entries[0].link, 'http://feed.test/post')
                    with self.assertRaises(ValueError):
                        rss.fetch_feed('http://feed.test/redirect')
                    with patch.object(rss, 'MAX_FEED_BYTES', 16), self.assertRaises(ValueError):
                        rss.fetch_feed('http://feed.test/atom')
            finally:
                server.shutdown()
                worker.join()

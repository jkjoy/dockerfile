"""RSS polling inside the official QQ bot. No HTTP command server or API tokens."""
from contextlib import closing
import hashlib
from io import BytesIO
import json
import logging
import re
import socket
import threading
import time
from urllib.parse import urljoin, urlsplit

import requests
import urllib3

from subscriptions import bootstrap, http_url, public_ip, state, subscriptions


LOG = logging.getLogger('qq_bot.rss')
MAX_FEED_BYTES = 5 * 1024 * 1024


def fetch_feed(url):
    import feedparser

    for _ in range(5):
        if not http_url(url):
            raise ValueError('invalid feed URL')
        request = requests.Request('GET', url).prepare()
        parts = urlsplit(request.url)
        secure = parts.scheme == 'https'
        port = parts.port or (443 if secure else 80)
        # Dial the validated address, not a second DNS lookup. Keep TLS SNI and Host.
        addresses = socket.getaddrinfo(parts.hostname, port, type=socket.SOCK_STREAM)
        addresses.sort(key=lambda entry: entry[0] != socket.AF_INET)
        address = next((a[4][0] for a in addresses if public_ip(a[4][0])), None)
        if not address:
            raise ValueError('non-public feed')
        if secure:
            pool = urllib3.HTTPSConnectionPool(address, port, server_hostname=parts.hostname,
                                               assert_hostname=parts.hostname, cert_reqs='CERT_REQUIRED')
        else:
            pool = urllib3.HTTPConnectionPool(address, port)
        with pool, pool.urlopen('GET', request.path_url, redirect=False, retries=False, preload_content=False,
                                timeout=urllib3.Timeout(connect=5, read=15),
                                headers={'Host': parts.netloc, 'Accept-Encoding': 'identity',
                                         'User-Agent': 'QQ-Official-Bot-RSS/1.0'}) as response:
            if response.status in (301, 302, 303, 307, 308) and response.headers.get('location'):
                url = urljoin(request.url, response.headers['location'])
                continue
            if response.status != 200:
                raise ValueError('feed HTTP error')
            data = response.read(MAX_FEED_BYTES + 1, decode_content=False)
            if len(data) > MAX_FEED_BYTES:
                raise ValueError('feed exceeds 5 MiB')
        parsed = feedparser.parse(BytesIO(data), response_headers={'content-location': request.url})
        if not parsed.version or (parsed.bozo and not parsed.entries):
            raise ValueError('not RSS or Atom')
        return parsed
    raise ValueError('too many redirects')


def clean_text(value, limit):
    value = ' '.join(re.sub(r'[\x00-\x1f\x7f]', ' ', str(value)).split())
    return value.encode('utf-8', errors='replace')[:limit].decode('utf-8', errors='ignore')


def record_entries(db, subscription_id, feed, include_links):
    source = clean_text(feed.feed.get('title', ''), 180) or 'RSS'
    added = 0
    with db:
        db.execute('BEGIN IMMEDIATE')
        sub = db.execute('SELECT * FROM subscriptions WHERE id=?', (subscription_id,)).fetchone()
        if sub is None:  # A QQ command may have removed it during the fetch.
            return False, 0
        first_poll = not sub['initialized']
        for item in reversed(feed.entries):
            link = item.get('link', '').strip()
            title = clean_text(item.get('title', ''), 400)
            fallback = [title, item.get('published') or item.get('updated'), item.get('summary')]
            identity = item.get('id', '').strip() or link or fallback
            # Preserve the old entry hashes for migration from the environment-only version.
            key_material = json.dumps([sub['url'], identity], ensure_ascii=True).encode()
            item_key = hashlib.sha256(key_material).hexdigest()
            inserted = db.execute('INSERT OR IGNORE INTO seen VALUES (?, ?)', (sub['id'], item_key)).rowcount
            added += inserted
            if inserted and not first_poll:
                message = f'【RSS】{source}\n{title or "无标题"}'
                if include_links and http_url(link) and len((message + '\n' + link).encode('utf-8')) <= 1800:
                    message += '\n' + link
                payload = json.dumps({
                    'message': message,
                    'targets': [sub['target']],
                    'idempotency_key': f'rss-{sub["id"]}-{item_key}',
                }, ensure_ascii=False)
                db.execute('INSERT INTO outbox(subscription_id,item_key,payload) VALUES (?,?,?)',
                           (sub['id'], item_key, payload))
        db.execute('UPDATE subscriptions SET initialized=1,last_error=NULL WHERE id=?', (sub['id'],))
    return first_poll, added


def poll(db, include_links, stop, new_only=False):
    grouped = {}
    for sub in subscriptions(db):
        if new_only and (sub['initialized'] or sub['last_error']):
            continue
        grouped.setdefault(sub['url'], []).append(sub['id'])
    for url, ids in grouped.items():
        if stop.is_set():
            return
        try:
            parsed = fetch_feed(url)
        except Exception as exc:
            LOG.warning('Feed for subscription #%s fetch failed (%s)', ids[0], type(exc).__name__)
            with db:
                db.executemany('UPDATE subscriptions SET last_error=? WHERE id=?',
                               [(type(exc).__name__, sub_id) for sub_id in ids])
            continue
        for sub_id in ids:
            first_poll, added = record_entries(db, sub_id, parsed, include_links)
            if first_poll:
                LOG.info('Subscription #%s initialized with %s existing entries', sub_id, added)
            elif added:
                LOG.info('Subscription #%s has %s new entries', sub_id, added)


class RssWorker:
    def __init__(self, settings, store, delivery):
        self.settings = settings
        self.store = store
        self.delivery = delivery
        self.stop_event = threading.Event()
        self.wake_event = threading.Event()
        self.thread = None
        with closing(state(store.rss_path)) as db:
            bootstrap(db, settings.rss_feeds, settings.rss_targets)
            self.enabled = bool(settings.allowed_users or db.execute('SELECT 1 FROM subscriptions LIMIT 1').fetchone()
                                or db.execute('SELECT 1 FROM outbox LIMIT 1').fetchone())

    def _run(self):
        next_poll = 0
        with closing(state(self.store.rss_path)) as db:
            while not self.stop_event.is_set():
                self.wake_event.clear()
                due = time.monotonic() >= next_poll
                wait = self.settings.rss_interval
                try:
                    poll(db, self.settings.include_links, self.stop_event, new_only=not due)
                    if db.execute('SELECT 1 FROM outbox LIMIT 1').fetchone():
                        if self.store.submit_rss():
                            self.delivery.wake_event.set()
                            wait = min(wait, 10)
                except Exception as exc:
                    LOG.error('RSS poll failed (%s)', type(exc).__name__)
                if due:
                    next_poll = time.monotonic() + self.settings.rss_interval
                if not self.stop_event.is_set():
                    self.wake_event.wait(min(wait, max(0, next_poll - time.monotonic())))

    def start(self):
        if not self.enabled or (self.thread and self.thread.is_alive()):
            return
        self.stop_event.clear()
        self.thread = threading.Thread(target=self._run, name='qq-rss', daemon=True)
        self.thread.start()

    def stop(self):
        self.stop_event.set()
        self.wake_event.set()
        if self.thread:
            self.thread.join(timeout=20)

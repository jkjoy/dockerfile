"""Per-target RSS storage shared with the signed QQ webhook."""
import ipaddress
import json
from pathlib import Path
import re
import sqlite3
from urllib.parse import urlsplit


MAX_URL_BYTES = 2048
HELP = ('RSS 指令：\n/rss add 订阅地址\n/rss list [页码]\n/rss remove 编号\n'
        '也可使用：RSS 添加 / RSS 列表 / RSS 删除\n新增订阅首次成功读取只建立基线，后续更新才推送。')


def public_ip(address):
    ip = ipaddress.ip_address(address)
    ip = getattr(ip, 'ipv4_mapped', None) or ip
    if ip.version == 6 and (ip not in ipaddress.ip_network('2000::/3') or ip.sixtofour or ip.teredo):
        return False
    return ip.is_global and not ip.is_multicast and not ip.is_reserved


def http_url(value):
    if not isinstance(value, str) or len(value.encode('utf-8')) > MAX_URL_BYTES:
        return False
    try:
        parts = urlsplit(value)
        host = (parts.hostname or '').rstrip('.').lower()
        if host == 'localhost' or '%' in host or '\\' in parts.netloc:
            return False
        try:
            ipaddress.ip_address(host)
        except ValueError:
            pass
        else:
            if not public_ip(host):
                return False
        return (parts.scheme in ('http', 'https') and bool(parts.hostname)
                and parts.username is None and parts.password is None and not parts.fragment
                and not re.search(r'[\s\x00-\x1f\x7f]', value) and parts.port != 0)
    except ValueError:
        return False


def state(path):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    db = sqlite3.connect(path, timeout=15)
    db.row_factory = sqlite3.Row
    db.execute('PRAGMA foreign_keys=ON')
    db.executescript('''
        CREATE TABLE IF NOT EXISTS rss_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS subscriptions (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            target TEXT NOT NULL,
            url TEXT NOT NULL,
            initialized INTEGER NOT NULL DEFAULT 0,
            last_error TEXT,
            UNIQUE(target, url)
        );
        CREATE TABLE IF NOT EXISTS seen (
            subscription_id INTEGER NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
            item_key TEXT NOT NULL,
            PRIMARY KEY(subscription_id, item_key)
        );
        CREATE TABLE IF NOT EXISTS outbox (
            seq INTEGER PRIMARY KEY AUTOINCREMENT,
            subscription_id INTEGER REFERENCES subscriptions(id) ON DELETE CASCADE,
            item_key TEXT NOT NULL,
            payload TEXT NOT NULL,
            last_attempt REAL NOT NULL DEFAULT 0,
            legacy_feed TEXT,
            UNIQUE(subscription_id, item_key)
        );
        CREATE TABLE IF NOT EXISTS rss_owners (
            target TEXT PRIMARY KEY, type TEXT NOT NULL, openid TEXT NOT NULL
        );
    ''')
    columns = {row[1] for row in db.execute('PRAGMA table_info(outbox)')}
    if 'last_attempt' not in columns:
        db.execute('ALTER TABLE outbox ADD COLUMN last_attempt REAL NOT NULL DEFAULT 0')
    if 'legacy_feed' not in columns:
        db.execute('ALTER TABLE outbox ADD COLUMN legacy_feed TEXT')
    db.execute('CREATE INDEX IF NOT EXISTS outbox_due ON outbox(last_attempt,seq)')
    db.commit()
    return db


def bootstrap(db, feeds, targets):
    """Import environment seeds once; preserve the previous version's baseline/queue."""
    with db:
        db.execute('BEGIN IMMEDIATE')
        if db.execute("SELECT 1 FROM rss_meta WHERE key='bootstrapped'").fetchone():
            return
        legacy = {row[0] for row in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}
        has_legacy = {'feeds', 'entries'} <= legacy
        if len(feeds) * len(targets) > 1000 or len(feeds) > 100:
            raise ValueError('initial subscriptions exceed capacity')
        for url in feeds:
            initialized = bool(has_legacy and db.execute('SELECT 1 FROM feeds WHERE url=?', (url,)).fetchone())
            for target in targets:
                cursor = db.execute('INSERT INTO subscriptions(target,url,initialized) VALUES (?,?,?)',
                                    (target, url, initialized))
                if has_legacy:
                    db.execute('INSERT INTO seen SELECT ?,item_key FROM entries WHERE feed=?',
                               (cursor.lastrowid, url))
        if has_legacy:
            db.execute('''INSERT INTO outbox(subscription_id,item_key,payload,legacy_feed)
                          SELECT NULL, 'legacy-' || seq, pending_payload, feed FROM entries
                          WHERE pending_payload IS NOT NULL''')
            # Historical tables are retained for inspection; the marker prevents reimporting them.
        db.execute("INSERT INTO rss_meta VALUES ('bootstrapped','1')")


def subscriptions(db):
    return db.execute('SELECT * FROM subscriptions ORDER BY id').fetchall()


def apply_command(db, target, text):
    parts = text.strip().split()
    if not parts or parts[0].lower() not in ('/rss', 'rss'):
        return HELP
    command = parts[1].lower() if len(parts) > 1 else 'help'
    if command in ('help', '帮助'):
        return HELP
    if command in ('add', '添加', '订阅'):
        if len(parts) != 3 or not http_url(parts[2]):
            return '用法：/rss add https://example.com/feed.xml（需要有效的 HTTP(S) 地址）'
        url = parts[2]
        existing = db.execute('SELECT id FROM subscriptions WHERE target=? AND url=?', (target, url)).fetchone()
        if existing:
            return f'本会话已订阅，编号 {existing["id"]}。'
        if db.execute('SELECT count(*) FROM subscriptions WHERE target=?', (target,)).fetchone()[0] >= 100:
            return '本会话已达到 100 个订阅上限，请先删除不需要的订阅。'
        if db.execute('SELECT count(*) FROM subscriptions').fetchone()[0] >= 1000:
            return '服务已达到 1000 个订阅上限，请联系管理员。'
        cursor = db.execute('INSERT INTO subscriptions(target,url) VALUES (?,?)', (target, url))
        return f'已添加订阅，编号 {cursor.lastrowid}。首次成功读取只记录已有文章，之后有更新才推送。'
    if command in ('list', '列表'):
        if len(parts) > 3 or (len(parts) == 3 and not re.fullmatch(r'[1-9][0-9]{0,5}', parts[2])):
            return '用法：/rss list [页码]'
        page = int(parts[2]) if len(parts) == 3 else 1
        count = db.execute('SELECT count(*) FROM subscriptions WHERE target=?', (target,)).fetchone()[0]
        if not count:
            return '本会话暂无订阅，使用 /rss add 订阅地址 添加。'
        pages = (count + 4) // 5
        if page > pages:
            return f'页码超出范围，共 {pages} 页。'
        rows = db.execute('SELECT * FROM subscriptions WHERE target=? ORDER BY id LIMIT 5 OFFSET ?',
                          (target, (page - 1) * 5)).fetchall()
        output = [f'本会话的 RSS 订阅（{page}/{pages} 页，共 {count} 个）：']
        for row in rows:
            status = '读取失败，下轮重试' if row['last_error'] else ('监控中' if row['initialized'] else '等待读取')
            url = row['url'].encode('utf-8')[:200].decode('utf-8', errors='ignore')
            if url != row['url']:
                url += '…'
            output.append(f'#{row["id"]} [{status}] {url}')
        return '\n'.join(output)
    if command in ('remove', '删除', '退订'):
        if len(parts) != 3 or not re.fullmatch(r'[1-9][0-9]{0,17}', parts[2]):
            return '用法：/rss remove 编号（编号可通过 /rss list 查看）'
        existing = db.execute('SELECT url FROM subscriptions WHERE id=? AND target=?', (int(parts[2]), target)).fetchone()
        if existing is None:
            return '本会话不存在该编号的订阅。'
        cancelled_legacy = 0
        for row in db.execute('SELECT seq,payload FROM outbox WHERE subscription_id IS NULL AND legacy_feed=?', (existing['url'],)).fetchall():
            if target in json.loads(row['payload'])['targets']:
                db.execute('DELETE FROM outbox WHERE seq=?', (row['seq'],))
                cancelled_legacy += 1
        db.execute('DELETE FROM subscriptions WHERE id=? AND target=?', (int(parts[2]), target))
        db.execute('DELETE FROM rss_owners WHERE target=? AND NOT EXISTS '
                   '(SELECT 1 FROM subscriptions WHERE target=?)', (target, target))
        response = '已删除订阅，本地等待提交的更新已取消；正在提交或已进入机器人队列的消息可能仍会送达。'
        if cancelled_legacy:
            response += '\n旧版合并通知已整条取消，其中其他接收目标也不会再收到这些待提交消息。'
        return response
    return HELP

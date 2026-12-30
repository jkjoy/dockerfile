from __future__ import annotations

import json
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Iterable, List, Optional

import aiosqlite

from app.config import DEFAULT_NOTIFY_TYPES, VALID_VISIBILITIES
from app.crypto import TokenCipher


@dataclass
class UserSettings:
    telegram_user_id: int
    chat_id: int
    active_account_id: Optional[int]
    default_visibility: str
    direct_post_enabled: bool
    notify_types: List[str]


@dataclass
class OAuthAppRecord:
    instance_url: str
    client_id: str
    client_secret: str
    app_name: str = ""
    website: str = ""


@dataclass
class AccountRecord:
    id: int
    telegram_user_id: int
    chat_id: int
    instance_url: str
    mastodon_account_id: str
    acct: str
    username: str
    display_name: str
    access_token: str
    last_notification_id: Optional[str]
    streaming_enabled: bool
    platform: str = "mastodon"

    @property
    def full_handle(self) -> str:
        host = self.instance_url.replace("https://", "").replace("http://", "").rstrip("/")
        if "@" in self.acct:
            return f"@{self.acct}"
        return f"@{self.username}@{host}"


@dataclass
class MessageLinkRecord:
    id: int
    chat_id: int
    telegram_message_id: Optional[int]
    account_row_id: int
    status_id: Optional[str]
    status_url: Optional[str]
    author_acct: Optional[str]
    visibility: str
    favourited: bool
    reblogged: bool
    bookmarked: bool
    is_own_status: bool
    notification_type: Optional[str]
    remote_account_id: Optional[str]
    remote_account_acct: Optional[str]
    following: bool


SCHEMA_SQL = """
PRAGMA journal_mode=WAL;
PRAGMA foreign_keys=ON;

CREATE TABLE IF NOT EXISTS users (
    telegram_user_id INTEGER PRIMARY KEY,
    chat_id INTEGER NOT NULL,
    active_account_id INTEGER,
    default_visibility TEXT NOT NULL DEFAULT 'public',
    direct_post_enabled INTEGER NOT NULL DEFAULT 1,
    notify_types TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS oauth_apps (
    instance_url TEXT PRIMARY KEY,
    client_id TEXT NOT NULL,
    client_secret TEXT NOT NULL,
    app_name TEXT NOT NULL DEFAULT '',
    website TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS accounts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    telegram_user_id INTEGER NOT NULL,
    chat_id INTEGER NOT NULL,
    instance_url TEXT NOT NULL,
    mastodon_account_id TEXT NOT NULL,
    acct TEXT NOT NULL,
    username TEXT NOT NULL,
    display_name TEXT NOT NULL,
    access_token TEXT NOT NULL,
    last_notification_id TEXT,
    streaming_enabled INTEGER NOT NULL DEFAULT 1,
    platform TEXT NOT NULL DEFAULT 'mastodon',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE(telegram_user_id, instance_url, mastodon_account_id),
    FOREIGN KEY(telegram_user_id) REFERENCES users(telegram_user_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS delivered_notifications (
    account_row_id INTEGER NOT NULL,
    notification_id TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY(account_row_id, notification_id),
    FOREIGN KEY(account_row_id) REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_delivered_notifications_created
ON delivered_notifications(account_row_id, created_at DESC);

CREATE TABLE IF NOT EXISTS message_links (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    chat_id INTEGER NOT NULL,
    telegram_message_id INTEGER,
    account_row_id INTEGER NOT NULL,
    status_id TEXT,
    status_url TEXT,
    author_acct TEXT,
    visibility TEXT NOT NULL DEFAULT 'public',
    favourited INTEGER NOT NULL DEFAULT 0,
    reblogged INTEGER NOT NULL DEFAULT 0,
    bookmarked INTEGER NOT NULL DEFAULT 0,
    is_own_status INTEGER NOT NULL DEFAULT 0,
    notification_type TEXT,
    remote_account_id TEXT,
    remote_account_acct TEXT,
    following INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    UNIQUE(chat_id, telegram_message_id),
    FOREIGN KEY(account_row_id) REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_message_links_status
ON message_links(account_row_id, status_id);
"""


class Database:
    def __init__(
        self,
        db_path: Path | str,
        encryption_key: str | None = None,
        default_visibility: str = "public",
    ) -> None:
        self.db_path = Path(db_path)
        self.cipher = TokenCipher(encryption_key)
        self.default_visibility = (
            default_visibility if default_visibility in VALID_VISIBILITIES else "public"
        )
        self._conn: Optional[aiosqlite.Connection] = None

    @property
    def conn(self) -> aiosqlite.Connection:
        if self._conn is None:
            raise RuntimeError("Database is not initialized. Call init() first.")
        return self._conn

    async def init(self) -> None:
        if str(self.db_path) != ":memory:":
            self.db_path.parent.mkdir(parents=True, exist_ok=True)
        self._conn = await aiosqlite.connect(str(self.db_path))
        self._conn.row_factory = aiosqlite.Row
        await self._conn.executescript(SCHEMA_SQL)
        # Lightweight schema migration for existing databases
        cursor = await self._conn.execute("PRAGMA table_info(accounts)")
        cols = {row["name"] for row in await cursor.fetchall()}
        if "platform" not in cols:
            await self._conn.execute(
                "ALTER TABLE accounts ADD COLUMN platform TEXT NOT NULL DEFAULT 'mastodon'"
            )
        cursor = await self._conn.execute("PRAGMA table_info(oauth_apps)")
        oauth_cols = {row["name"] for row in await cursor.fetchall()}
        if "app_name" not in oauth_cols:
            await self._conn.execute(
                "ALTER TABLE oauth_apps ADD COLUMN app_name TEXT NOT NULL DEFAULT ''"
            )
        if "website" not in oauth_cols:
            await self._conn.execute(
                "ALTER TABLE oauth_apps ADD COLUMN website TEXT NOT NULL DEFAULT ''"
            )
        await self._conn.commit()

    async def close(self) -> None:
        if self._conn is not None:
            await self._conn.close()
            self._conn = None

    # ---------- Users ----------

    async def ensure_user(self, telegram_user_id: int, chat_id: int) -> UserSettings:
        now = int(time.time())
        default_types_json = json.dumps(list(DEFAULT_NOTIFY_TYPES))
        await self.conn.execute(
            """
            INSERT INTO users (
                telegram_user_id, chat_id, active_account_id,
                default_visibility, direct_post_enabled, notify_types,
                created_at, updated_at
            )
            VALUES (?, ?, NULL, ?, 1, ?, ?, ?)
            ON CONFLICT(telegram_user_id) DO UPDATE SET
                chat_id = excluded.chat_id,
                updated_at = excluded.updated_at
            """,
            (
                telegram_user_id,
                chat_id,
                self.default_visibility,
                default_types_json,
                now,
                now,
            ),
        )
        await self.conn.commit()
        user = await self.get_user(telegram_user_id)
        assert user is not None
        return user

    async def get_user(self, telegram_user_id: int) -> Optional[UserSettings]:
        cursor = await self.conn.execute(
            "SELECT * FROM users WHERE telegram_user_id = ?",
            (telegram_user_id,),
        )
        row = await cursor.fetchone()
        if row is None:
            return None
        try:
            notify_types = json.loads(row["notify_types"])
            if not isinstance(notify_types, list):
                notify_types = list(DEFAULT_NOTIFY_TYPES)
        except json.JSONDecodeError:
            notify_types = list(DEFAULT_NOTIFY_TYPES)
        return UserSettings(
            telegram_user_id=row["telegram_user_id"],
            chat_id=row["chat_id"],
            active_account_id=row["active_account_id"],
            default_visibility=row["default_visibility"],
            direct_post_enabled=bool(row["direct_post_enabled"]),
            notify_types=[str(x) for x in notify_types],
        )

    async def set_user_visibility(self, telegram_user_id: int, visibility: str) -> None:
        if visibility not in VALID_VISIBILITIES:
            raise ValueError(f"Unsupported visibility: {visibility}")
        await self.conn.execute(
            "UPDATE users SET default_visibility = ?, updated_at = ? WHERE telegram_user_id = ?",
            (visibility, int(time.time()), telegram_user_id),
        )
        await self.conn.commit()

    async def set_user_direct_post(self, telegram_user_id: int, enabled: bool) -> None:
        await self.conn.execute(
            "UPDATE users SET direct_post_enabled = ?, updated_at = ? WHERE telegram_user_id = ?",
            (1 if enabled else 0, int(time.time()), telegram_user_id),
        )
        await self.conn.commit()

    async def set_user_notify_types(
        self, telegram_user_id: int, notify_types: Iterable[str]
    ) -> List[str]:
        cleaned = [t for t in DEFAULT_NOTIFY_TYPES if t in set(notify_types)]
        await self.conn.execute(
            "UPDATE users SET notify_types = ?, updated_at = ? WHERE telegram_user_id = ?",
            (json.dumps(cleaned), int(time.time()), telegram_user_id),
        )
        await self.conn.commit()
        return cleaned

    async def set_active_account(self, telegram_user_id: int, account_row_id: Optional[int]) -> None:
        await self.conn.execute(
            "UPDATE users SET active_account_id = ?, updated_at = ? WHERE telegram_user_id = ?",
            (account_row_id, int(time.time()), telegram_user_id),
        )
        await self.conn.commit()

    # ---------- OAuth Apps ----------

    async def get_oauth_app(self, instance_url: str) -> Optional[OAuthAppRecord]:
        cursor = await self.conn.execute(
            "SELECT * FROM oauth_apps WHERE instance_url = ?",
            (instance_url,),
        )
        row = await cursor.fetchone()
        if row is None:
            return None
        keys = row.keys()
        return OAuthAppRecord(
            instance_url=row["instance_url"],
            client_id=row["client_id"],
            client_secret=self.cipher.decrypt(row["client_secret"]),
            app_name=str(row["app_name"]) if "app_name" in keys and row["app_name"] else "",
            website=str(row["website"]) if "website" in keys and row["website"] else "",
        )

    async def save_oauth_app(
        self,
        instance_url: str,
        client_id: str,
        client_secret: str,
        *,
        app_name: str = "",
        website: str = "",
    ) -> OAuthAppRecord:
        now = int(time.time())
        enc_secret = self.cipher.encrypt(client_secret)
        await self.conn.execute(
            """
            INSERT INTO oauth_apps (instance_url, client_id, client_secret, app_name, website, created_at)
            VALUES (?, ?, ?, ?, ?, ?)
            ON CONFLICT(instance_url) DO UPDATE SET
                client_id = excluded.client_id,
                client_secret = excluded.client_secret,
                app_name = excluded.app_name,
                website = excluded.website
            """,
            (instance_url, client_id, enc_secret, app_name, website, now),
        )
        await self.conn.commit()
        return OAuthAppRecord(
            instance_url=instance_url,
            client_id=client_id,
            client_secret=client_secret,
            app_name=app_name,
            website=website,
        )

    # ---------- Mastodon Accounts ----------

    def _row_to_account(self, row: aiosqlite.Row) -> AccountRecord:
        keys = row.keys()
        platform = str(row["platform"]) if "platform" in keys and row["platform"] else "mastodon"
        return AccountRecord(
            id=row["id"],
            telegram_user_id=row["telegram_user_id"],
            chat_id=row["chat_id"],
            instance_url=row["instance_url"],
            mastodon_account_id=row["mastodon_account_id"],
            acct=row["acct"],
            username=row["username"],
            display_name=row["display_name"],
            access_token=self.cipher.decrypt(row["access_token"]),
            last_notification_id=row["last_notification_id"],
            streaming_enabled=bool(row["streaming_enabled"]),
            platform=platform,
        )

    async def upsert_account(
        self,
        *,
        telegram_user_id: int,
        chat_id: int,
        instance_url: str,
        mastodon_account_id: str,
        acct: str,
        username: str,
        display_name: str,
        access_token: str,
        last_notification_id: Optional[str] = None,
        platform: str = "mastodon",
    ) -> AccountRecord:
        await self.ensure_user(telegram_user_id, chat_id)
        now = int(time.time())
        enc_token = self.cipher.encrypt(access_token)
        await self.conn.execute(
            """
            INSERT INTO accounts (
                telegram_user_id, chat_id, instance_url, mastodon_account_id,
                acct, username, display_name, access_token,
                last_notification_id, streaming_enabled, platform, created_at, updated_at
            )
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)
            ON CONFLICT(telegram_user_id, instance_url, mastodon_account_id) DO UPDATE SET
                chat_id = excluded.chat_id,
                acct = excluded.acct,
                username = excluded.username,
                display_name = excluded.display_name,
                access_token = excluded.access_token,
                streaming_enabled = 1,
                platform = excluded.platform,
                updated_at = excluded.updated_at
            """,
            (
                telegram_user_id,
                chat_id,
                instance_url,
                mastodon_account_id,
                acct,
                username,
                display_name,
                enc_token,
                last_notification_id,
                platform,
                now,
                now,
            ),
        )
        await self.conn.commit()
        cursor = await self.conn.execute(
            """
            SELECT * FROM accounts
            WHERE telegram_user_id = ? AND instance_url = ? AND mastodon_account_id = ?
            """,
            (telegram_user_id, instance_url, mastodon_account_id),
        )
        row = await cursor.fetchone()
        assert row is not None
        account = self._row_to_account(row)
        await self.set_active_account(telegram_user_id, account.id)
        return account

    async def get_account_by_id(self, account_row_id: int) -> Optional[AccountRecord]:
        cursor = await self.conn.execute(
            "SELECT * FROM accounts WHERE id = ?",
            (account_row_id,),
        )
        row = await cursor.fetchone()
        return self._row_to_account(row) if row is not None else None

    async def list_user_accounts(self, telegram_user_id: int) -> List[AccountRecord]:
        cursor = await self.conn.execute(
            "SELECT * FROM accounts WHERE telegram_user_id = ? ORDER BY id ASC",
            (telegram_user_id,),
        )
        rows = await cursor.fetchall()
        return [self._row_to_account(r) for r in rows]

    async def list_all_streaming_accounts(self) -> List[AccountRecord]:
        cursor = await self.conn.execute(
            "SELECT * FROM accounts WHERE streaming_enabled = 1 ORDER BY id ASC"
        )
        rows = await cursor.fetchall()
        return [self._row_to_account(r) for r in rows]

    async def get_active_account(self, telegram_user_id: int) -> Optional[AccountRecord]:
        user = await self.get_user(telegram_user_id)
        if user and user.active_account_id is not None:
            acc = await self.get_account_by_id(user.active_account_id)
            if acc and acc.telegram_user_id == telegram_user_id:
                return acc
        accounts = await self.list_user_accounts(telegram_user_id)
        if not accounts:
            return None
        await self.set_active_account(telegram_user_id, accounts[0].id)
        return accounts[0]

    async def update_last_notification_id(
        self, account_row_id: int, notification_id: str
    ) -> None:
        await self.conn.execute(
            "UPDATE accounts SET last_notification_id = ?, updated_at = ? WHERE id = ?",
            (notification_id, int(time.time()), account_row_id),
        )
        await self.conn.commit()

    async def set_account_streaming(self, account_row_id: int, enabled: bool) -> None:
        await self.conn.execute(
            "UPDATE accounts SET streaming_enabled = ?, updated_at = ? WHERE id = ?",
            (1 if enabled else 0, int(time.time()), account_row_id),
        )
        await self.conn.commit()

    async def delete_account(self, telegram_user_id: int, account_row_id: int) -> bool:
        cursor = await self.conn.execute(
            "DELETE FROM accounts WHERE id = ? AND telegram_user_id = ?",
            (account_row_id, telegram_user_id),
        )
        await self.conn.commit()
        if cursor.rowcount == 0:
            return False
        user = await self.get_user(telegram_user_id)
        if user and user.active_account_id == account_row_id:
            remaining = await self.list_user_accounts(telegram_user_id)
            next_id = remaining[0].id if remaining else None
            await self.set_active_account(telegram_user_id, next_id)
        return True

    # ---------- Notification Dedup ----------

    async def mark_notification_delivered(
        self, account_row_id: int, notification_id: str, max_keep: int = 500
    ) -> bool:
        """Returns True if newly recorded, False if already delivered."""
        now = int(time.time())
        cursor = await self.conn.execute(
            """
            INSERT OR IGNORE INTO delivered_notifications (
                account_row_id, notification_id, created_at
            ) VALUES (?, ?, ?)
            """,
            (account_row_id, notification_id, now),
        )
        inserted = cursor.rowcount > 0
        if inserted:
            await self.conn.execute(
                """
                DELETE FROM delivered_notifications
                WHERE account_row_id = ?
                  AND notification_id NOT IN (
                      SELECT notification_id FROM delivered_notifications
                      WHERE account_row_id = ?
                      ORDER BY created_at DESC, rowid DESC
                      LIMIT ?
                  )
                """,
                (account_row_id, account_row_id, max_keep),
            )
        await self.conn.commit()
        return inserted

    async def is_notification_delivered(
        self, account_row_id: int, notification_id: str
    ) -> bool:
        cursor = await self.conn.execute(
            """
            SELECT 1 FROM delivered_notifications
            WHERE account_row_id = ? AND notification_id = ?
            """,
            (account_row_id, notification_id),
        )
        return (await cursor.fetchone()) is not None

    # ---------- Message Links ----------

    def _row_to_link(self, row: aiosqlite.Row) -> MessageLinkRecord:
        return MessageLinkRecord(
            id=row["id"],
            chat_id=row["chat_id"],
            telegram_message_id=row["telegram_message_id"],
            account_row_id=row["account_row_id"],
            status_id=row["status_id"],
            status_url=row["status_url"],
            author_acct=row["author_acct"],
            visibility=row["visibility"],
            favourited=bool(row["favourited"]),
            reblogged=bool(row["reblogged"]),
            bookmarked=bool(row["bookmarked"]),
            is_own_status=bool(row["is_own_status"]),
            notification_type=row["notification_type"],
            remote_account_id=row["remote_account_id"],
            remote_account_acct=row["remote_account_acct"],
            following=bool(row["following"]),
        )

    async def save_message_link(
        self,
        *,
        chat_id: int,
        telegram_message_id: Optional[int],
        account_row_id: int,
        status_id: Optional[str] = None,
        status_url: Optional[str] = None,
        author_acct: Optional[str] = None,
        visibility: str = "public",
        favourited: bool = False,
        reblogged: bool = False,
        bookmarked: bool = False,
        is_own_status: bool = False,
        notification_type: Optional[str] = None,
        remote_account_id: Optional[str] = None,
        remote_account_acct: Optional[str] = None,
        following: bool = False,
    ) -> MessageLinkRecord:
        now = int(time.time())
        cursor = await self.conn.execute(
            """
            INSERT INTO message_links (
                chat_id, telegram_message_id, account_row_id,
                status_id, status_url, author_acct, visibility,
                favourited, reblogged, bookmarked, is_own_status,
                notification_type, remote_account_id, remote_account_acct,
                following, created_at
            )
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(chat_id, telegram_message_id) DO UPDATE SET
                account_row_id = excluded.account_row_id,
                status_id = excluded.status_id,
                status_url = excluded.status_url,
                author_acct = excluded.author_acct,
                visibility = excluded.visibility,
                favourited = excluded.favourited,
                reblogged = excluded.reblogged,
                bookmarked = excluded.bookmarked,
                is_own_status = excluded.is_own_status,
                notification_type = excluded.notification_type,
                remote_account_id = excluded.remote_account_id,
                remote_account_acct = excluded.remote_account_acct,
                following = excluded.following
            """,
            (
                chat_id,
                telegram_message_id,
                account_row_id,
                status_id,
                status_url,
                author_acct,
                visibility,
                1 if favourited else 0,
                1 if reblogged else 0,
                1 if bookmarked else 0,
                1 if is_own_status else 0,
                notification_type,
                remote_account_id,
                remote_account_acct,
                1 if following else 0,
                now,
            ),
        )
        await self.conn.commit()
        if telegram_message_id is not None:
            link = await self.get_message_link_by_telegram_msg(chat_id, telegram_message_id)
        else:
            assert cursor.lastrowid is not None
            link = await self.get_message_link_by_id(int(cursor.lastrowid))
        assert link is not None
        return link

    async def bind_message_link_telegram_id(
        self, link_id: int, telegram_message_id: int
    ) -> Optional[MessageLinkRecord]:
        await self.conn.execute(
            "UPDATE message_links SET telegram_message_id = ? WHERE id = ?",
            (telegram_message_id, link_id),
        )
        await self.conn.commit()
        return await self.get_message_link_by_id(link_id)

    async def delete_message_link(self, link_id: int) -> None:
        await self.conn.execute("DELETE FROM message_links WHERE id = ?", (link_id,))
        await self.conn.commit()

    async def get_message_link_by_id(self, link_id: int) -> Optional[MessageLinkRecord]:
        cursor = await self.conn.execute(
            "SELECT * FROM message_links WHERE id = ?",
            (link_id,),
        )
        row = await cursor.fetchone()
        return self._row_to_link(row) if row is not None else None

    async def get_message_link_by_telegram_msg(
        self, chat_id: int, telegram_message_id: int
    ) -> Optional[MessageLinkRecord]:
        cursor = await self.conn.execute(
            "SELECT * FROM message_links WHERE chat_id = ? AND telegram_message_id = ?",
            (chat_id, telegram_message_id),
        )
        row = await cursor.fetchone()
        return self._row_to_link(row) if row is not None else None

    async def update_message_link_flags(
        self,
        link_id: int,
        *,
        favourited: Optional[bool] = None,
        reblogged: Optional[bool] = None,
        bookmarked: Optional[bool] = None,
        following: Optional[bool] = None,
    ) -> Optional[MessageLinkRecord]:
        fields = []
        values: list[object] = []
        if favourited is not None:
            fields.append("favourited = ?")
            values.append(1 if favourited else 0)
        if reblogged is not None:
            fields.append("reblogged = ?")
            values.append(1 if reblogged else 0)
        if bookmarked is not None:
            fields.append("bookmarked = ?")
            values.append(1 if bookmarked else 0)
        if following is not None:
            fields.append("following = ?")
            values.append(1 if following else 0)
        if fields:
            values.append(link_id)
            await self.conn.execute(
                f"UPDATE message_links SET {', '.join(fields)} WHERE id = ?",
                tuple(values),
            )
            await self.conn.commit()
        return await self.get_message_link_by_id(link_id)

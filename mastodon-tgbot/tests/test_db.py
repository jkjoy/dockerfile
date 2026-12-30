from __future__ import annotations

import pytest

from app.crypto import ENC_PREFIX
from app.db import Database


@pytest.mark.asyncio
async def test_user_and_multi_account_lifecycle(tmp_path):
    db_file = tmp_path / "test.db"
    db = Database(db_file, encryption_key="super-secret-test-key", default_visibility="unlisted")
    await db.init()
    try:
        user = await db.ensure_user(1001, 2001)
        assert user.telegram_user_id == 1001
        assert user.default_visibility == "unlisted"
        assert user.direct_post_enabled is True
        assert "mention" in user.notify_types

        acc1 = await db.upsert_account(
            telegram_user_id=1001,
            chat_id=2001,
            instance_url="https://mastodon.social",
            mastodon_account_id="42",
            acct="alice",
            username="alice",
            display_name="Alice",
            access_token="tok-alice-1",
            last_notification_id="100",
        )
        assert acc1.access_token == "tok-alice-1"
        assert acc1.full_handle == "@alice@mastodon.social"

        # Verify access_token is actually encrypted at rest in SQLite
        cursor = await db.conn.execute("SELECT access_token FROM accounts WHERE id = ?", (acc1.id,))
        raw_row = await cursor.fetchone()
        assert raw_row is not None
        assert raw_row["access_token"].startswith(ENC_PREFIX)
        assert "tok-alice-1" not in raw_row["access_token"]

        acc2 = await db.upsert_account(
            telegram_user_id=1001,
            chat_id=2001,
            instance_url="https://m.cmx.im",
            mastodon_account_id="99",
            acct="bob",
            username="bob",
            display_name="Bob",
            access_token="tok-bob-2",
        )
        active = await db.get_active_account(1001)
        assert active is not None
        assert active.id == acc2.id

        # Delete active account -> falls back to acc1
        deleted = await db.delete_account(1001, acc2.id)
        assert deleted is True
        active_after = await db.get_active_account(1001)
        assert active_after is not None
        assert active_after.id == acc1.id
    finally:
        await db.close()


@pytest.mark.asyncio
async def test_notification_dedup_and_message_links(tmp_path):
    db = Database(tmp_path / "links.db")
    await db.init()
    try:
        acc = await db.upsert_account(
            telegram_user_id=1,
            chat_id=1,
            instance_url="https://example.social",
            mastodon_account_id="10",
            acct="tester",
            username="tester",
            display_name="Tester",
            access_token="secret",
        )

        assert await db.mark_notification_delivered(acc.id, "n1", max_keep=3) is True
        assert await db.mark_notification_delivered(acc.id, "n1", max_keep=3) is False
        assert await db.mark_notification_delivered(acc.id, "n2", max_keep=3) is True
        assert await db.mark_notification_delivered(acc.id, "n3", max_keep=3) is True
        assert await db.mark_notification_delivered(acc.id, "n4", max_keep=3) is True

        # Pruned to 3 entries
        cursor = await db.conn.execute(
            "SELECT COUNT(*) AS c FROM delivered_notifications WHERE account_row_id = ?",
            (acc.id,),
        )
        row = await cursor.fetchone()
        assert row["c"] == 3

        # Reserve nullable telegram_message_id then bind it
        link = await db.save_message_link(
            chat_id=1,
            telegram_message_id=None,
            account_row_id=acc.id,
            status_id="st-555",
            status_url="https://example.social/@tester/st-555",
            author_acct="other@remote.tld",
            visibility="public",
        )
        assert link.telegram_message_id is None
        bound = await db.bind_message_link_telegram_id(link.id, 777)
        assert bound is not None
        assert bound.telegram_message_id == 777

        fetched = await db.get_message_link_by_telegram_msg(1, 777)
        assert fetched is not None
        assert fetched.id == link.id

        updated = await db.update_message_link_flags(
            link.id, favourited=True, reblogged=True, bookmarked=True
        )
        assert updated is not None
        assert updated.favourited is True
        assert updated.reblogged is True
        assert updated.bookmarked is True

        saved_app = await db.save_oauth_app(
            "https://example.social",
            "cid-1",
            "sec-1",
            app_name="Mastodon Telegram Bot",
            website="https://tgbot.nai9.com",
        )
        assert saved_app.website == "https://tgbot.nai9.com"
        fetched_app = await db.get_oauth_app("https://example.social")
        assert fetched_app is not None
        assert fetched_app.app_name == "Mastodon Telegram Bot"
        assert fetched_app.website == "https://tgbot.nai9.com"
    finally:
        await db.close()

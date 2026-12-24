from __future__ import annotations

import asyncio
import json
from types import SimpleNamespace
from unittest.mock import AsyncMock, MagicMock

import pytest

from app.bot_handlers import BotController
from app.config import Settings
from app.db import Database
from app.mastodon_client import MastodonClient
from app.misskey_client import (
    MisskeyClient,
    mfm_to_html,
    normalize_misskey_note,
    normalize_misskey_notification,
)
from app.stream_manager import StreamManager


def test_mfm_to_html_and_normalizers():
    rendered = mfm_to_html("Hello **Misskey** `x < y` [link](https://example.com)\nhttps://misskey.io")
    assert "<b>Misskey</b>" in rendered
    assert "<code>x &lt; y</code>" in rendered
    assert '<a href="https://example.com">link</a>' in rendered
    assert '<a href="https://misskey.io">https://misskey.io</a>' in rendered

    # Pure renote -> normalized with reblog field
    raw_renote = {
        "id": "rn001",
        "createdAt": "2026-12-24T12:00:00.000Z",
        "visibility": "home",
        "text": None,
        "user": {"id": "u1", "username": "booster", "host": None, "name": "Booster"},
        "renote": {
            "id": "orig001",
            "createdAt": "2026-12-24T11:30:00.000Z",
            "visibility": "public",
            "text": "Original note",
            "cw": "剧透",
            "myReaction": "❤️",
            "reactions": {"❤️": 3, "👍": 2},
            "repliesCount": 1,
            "renoteCount": 4,
            "user": {"id": "u2", "username": "author", "host": "sharkey.tld", "name": "Author"},
            "files": [{"id": "f1", "type": "image/png", "url": "https://sharkey.tld/1.png", "isSensitive": False}],
        },
    }
    normalized = normalize_misskey_note(raw_renote, "https://misskey.io")
    assert normalized["visibility"] == "unlisted"
    assert "reblog" in normalized
    inner = normalized["reblog"]
    assert inner["id"] == "orig001"
    assert inner["spoiler_text"] == "剧透"
    assert inner["favourited"] is True
    assert inner["favourites_count"] == 5
    assert inner["account"]["acct"] == "author@sharkey.tld"
    assert inner["media_attachments"][0]["type"] == "image"

    # Reaction notification
    raw_notif = {
        "id": "n001",
        "type": "reaction",
        "reaction": "🔥",
        "user": {"id": "u3", "username": "fan", "host": None, "name": "Fan"},
        "note": {
            "id": "orig001",
            "text": "Hello",
            "visibility": "public",
            "user": {"id": "u2", "username": "me", "host": None, "name": "Me"},
        },
    }
    norm_notif = normalize_misskey_notification(raw_notif, "https://misskey.io")
    assert norm_notif["type"] == "pleroma:emoji_reaction"
    assert norm_notif["emoji"] == "🔥"
    assert norm_notif["status"]["id"] == "orig001"


@pytest.mark.asyncio
async def test_misskey_client_rest_calls():
    class _FakeResp:
        def __init__(self, status: int, body):
            self.status = status
            self.reason = "OK"
            self.headers = {"Content-Type": "application/json"}
            self._body = body

        async def json(self, content_type=None):
            return self._body

        async def text(self):
            return str(self._body)

        async def __aenter__(self):
            return self

        async def __aexit__(self, *args):
            return None

    fake_session = MagicMock()
    fake_session.closed = False
    fake_session.post = MagicMock(
        side_effect=[
            _FakeResp(200, {"ok": True, "token": "mk-tok-1", "user": {"id": "u1", "username": "alice", "name": "Alice"}}),
            _FakeResp(200, {"createdNote": {"id": "n100", "text": "Hi", "visibility": "followers", "user": {"id": "u1", "username": "alice"}}}),
            _FakeResp(204, {}),
        ]
    )

    transport = MastodonClient(session=fake_session)
    mk = MisskeyClient(transport)

    url = mk.build_miauth_url("https://misskey.io", "sess123", app_name="TestBot")
    assert url.startswith("https://misskey.io/miauth/sess123?")
    assert "write%3Anotes" in url

    checked = await mk.check_miauth("https://misskey.io", "sess123")
    assert checked["token"] == "mk-tok-1"
    assert checked["user"]["username"] == "alice"

    created = await mk.create_status(
        "https://misskey.io",
        "mk-tok-1",
        status="Hi",
        visibility="private",
    )
    assert created["id"] == "n100"
    assert created["visibility"] == "private"
    post_call = fake_session.post.call_args_list[1]
    assert post_call.kwargs["json"]["visibility"] == "followers"
    assert post_call.kwargs["json"]["i"] == "mk-tok-1"

    fav = await mk.favourite("https://misskey.io", "mk-tok-1", "n100")
    assert fav["favourited"] is True
    assert fake_session.post.call_args_list[2].args[0] == "https://misskey.io/api/notes/reactions/create"


@pytest.mark.asyncio
async def test_misskey_miauth_login_and_action_routing(tmp_path):
    settings = Settings(
        telegram_bot_token="123:fake",
        allowed_telegram_users={700},
        database_path=tmp_path / "mk_bot.db",
    )
    db = Database(settings.database_path)
    await db.init()
    try:
        bot = AsyncMock()
        mastodon = AsyncMock()
        misskey = AsyncMock()
        misskey.detect_software = AsyncMock(return_value="sharkey")
        misskey.build_miauth_url = MagicMock(return_value="https://sh.example/miauth/abc")
        misskey.check_miauth = AsyncMock(
            return_value={"token": "sh-tok", "user": {"id": "mk-1", "username": "neo"}}
        )
        misskey.verify_credentials = AsyncMock(
            return_value={"id": "mk-1", "username": "neo", "acct": "neo", "display_name": "Neo"}
        )
        misskey.get_notifications = AsyncMock(return_value=[{"id": "mk-n0"}])
        misskey.favourite = AsyncMock(return_value={"id": "mk-note-1", "favourited": True})

        controller = BotController(
            settings=settings,
            db=db,
            mastodon=mastodon,
            misskey=misskey,
            bot=bot,
        )

        # 1. /login sh.example detects Sharkey and sends MiAuth keyboard
        login_msg = SimpleNamespace(
            chat_id=700,
            reply_text=AsyncMock(),
        )
        upd_login = SimpleNamespace(
            effective_user=SimpleNamespace(id=700),
            effective_chat=SimpleNamespace(id=700),
            effective_message=login_msg,
            callback_query=None,
        )
        await controller.cmd_login(upd_login, SimpleNamespace(args=["sh.example"]))
        login_msg.reply_text.assert_awaited_once()
        markup = login_msg.reply_text.call_args.kwargs["reply_markup"]
        cb_data = markup.inline_keyboard[1][0].callback_data
        assert cb_data.startswith("miauth:")

        # 2. User clicks "我已完成授权" callback -> binds account with platform="misskey"
        query_auth = SimpleNamespace(
            data=cb_data,
            message=SimpleNamespace(chat_id=700, message_id=50),
            answer=AsyncMock(),
            edit_message_text=AsyncMock(),
        )
        upd_cb = SimpleNamespace(
            effective_user=SimpleNamespace(id=700),
            effective_chat=SimpleNamespace(id=700),
            effective_message=None,
            callback_query=query_auth,
        )
        await controller.on_callback(upd_cb, SimpleNamespace(args=[]))

        acc = await db.get_active_account(700)
        assert acc is not None
        assert acc.platform == "misskey"
        assert acc.full_handle == "@neo@sh.example"

        # 3. Clicking Like button on a linked note routes to MisskeyClient, not MastodonClient
        link = await db.save_message_link(
            chat_id=700,
            telegram_message_id=99,
            account_row_id=acc.id,
            status_id="mk-note-1",
            author_acct="other",
            visibility="public",
        )
        query_fav = SimpleNamespace(
            data=f"act:fav:{link.id}",
            message=SimpleNamespace(chat_id=700, message_id=99),
            answer=AsyncMock(),
            edit_message_reply_markup=AsyncMock(),
        )
        upd_fav = SimpleNamespace(
            effective_user=SimpleNamespace(id=700),
            effective_chat=SimpleNamespace(id=700),
            effective_message=None,
            callback_query=query_fav,
        )
        await controller.on_callback(upd_fav, SimpleNamespace(args=[]))
        misskey.favourite.assert_awaited_once_with("https://sh.example", "sh-tok", "mk-note-1")
        mastodon.favourite.assert_not_awaited()
    finally:
        await db.close()


@pytest.mark.asyncio
async def test_misskey_ws_frame_and_hollo_polling_mode(tmp_path):
    db = Database(tmp_path / "mk_stream.db")
    await db.init()
    try:
        # 1. Misskey WS notification frame dispatch
        mk_acc = await db.upsert_account(
            telegram_user_id=30,
            chat_id=30,
            instance_url="https://misskey.io",
            mastodon_account_id="mk-u1",
            acct="mku",
            username="mku",
            display_name="MKU",
            access_token="mk-tok",
            last_notification_id="mk-n0",
            platform="misskey",
        )
        delivered = []

        async def on_notif(account, notif):
            delivered.append((account.id, notif["id"], notif["type"], notif.get("emoji")))

        manager = StreamManager(
            db=db,
            mastodon=AsyncMock(),
            misskey=AsyncMock(),
            on_notification=on_notif,
        )
        frame = json.dumps(
            {
                "type": "channel",
                "body": {
                    "id": "main-notif",
                    "type": "notification",
                    "body": {
                        "id": "mk-n1",
                        "type": "reaction",
                        "reaction": "✨",
                        "user": {"id": "u2", "username": "bob", "host": None, "name": "Bob"},
                    },
                },
            }
        )
        await manager._handle_misskey_ws_frame(mk_acc, frame)
        assert delivered == [(mk_acc.id, "mk-n1", "pleroma:emoji_reaction", "✨")]

        # 2. Hollo account automatically enters REST polling mode without opening WS
        hollo_acc = await db.upsert_account(
            telegram_user_id=31,
            chat_id=31,
            instance_url="https://hollo.example",
            mastodon_account_id="h-1",
            acct="hollo_user",
            username="hollo_user",
            display_name="Hollo User",
            access_token="h-tok",
            last_notification_id="h-n0",
            platform="mastodon",
        )
        mastodon = AsyncMock()
        mastodon.get_notifications = AsyncMock(return_value=[])
        mastodon.get_instance_info = AsyncMock(
            return_value={"software": "hollo", "streaming_url": "wss://hollo.example"}
        )
        mastodon.open_stream = MagicMock()

        mgr_hollo = StreamManager(
            db=db,
            mastodon=mastodon,
            on_notification=AsyncMock(),
            poll_interval_seconds=60,
        )
        mgr_hollo.start_account(hollo_acc)
        await asyncio.sleep(0.05)

        assert mgr_hollo.get_software(hollo_acc.id) == "hollo"
        assert mgr_hollo.get_status(hollo_acc.id).startswith("polling")
        mastodon.open_stream.assert_not_called()

        await mgr_hollo.stop_all()
    finally:
        await db.close()

from __future__ import annotations

from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest

from app.bot_handlers import BotController
from app.config import Settings
from app.db import Database


def _make_message(
    *,
    message_id: int = 1,
    chat_id: int = 500,
    text: str | None = None,
    reply_to_message: object | None = None,
    chat_type: str = "private",
):
    msg = SimpleNamespace(
        message_id=message_id,
        chat_id=chat_id,
        chat=SimpleNamespace(id=chat_id, type=chat_type),
        text=text,
        caption=None,
        media_group_id=None,
        reply_to_message=reply_to_message,
        photo=[],
        video=None,
        animation=None,
        audio=None,
        document=None,
        reply_text=AsyncMock(return_value=SimpleNamespace(message_id=message_id + 100)),
        delete=AsyncMock(),
    )
    return msg


@pytest.mark.asyncio
async def test_notification_delivery_button_actions_and_quote_reply(tmp_path):
    settings = Settings(
        telegram_bot_token="123:fake",
        allowed_telegram_users={500},
        database_path=tmp_path / "bot.db",
    )
    db = Database(settings.database_path)
    await db.init()
    try:
        acc = await db.upsert_account(
            telegram_user_id=500,
            chat_id=500,
            instance_url="https://mastodon.social",
            mastodon_account_id="1",
            acct="me",
            username="me",
            display_name="Me",
            access_token="tok",
        )

        bot = AsyncMock()
        bot.send_message = AsyncMock(return_value=SimpleNamespace(message_id=888))
        mastodon = AsyncMock()
        mastodon.favourite = AsyncMock(return_value={"id": "st-9", "favourited": True})
        mastodon.bookmark = AsyncMock(return_value={"id": "st-9", "bookmarked": True})
        mastodon.create_status = AsyncMock(
            return_value={
                "id": "st-reply-1",
                "url": "https://mastodon.social/@me/st-reply-1",
                "visibility": "direct",
                "content": "<p>@alice 收到啦！</p>",
                "favourited": False,
                "reblogged": False,
                "bookmarked": False,
                "media_attachments": [],
            }
        )

        controller = BotController(settings=settings, db=db, mastodon=mastodon, bot=bot)

        # 1. Deliver a direct mention notification
        notif = {
            "id": "n-1",
            "type": "mention",
            "account": {"id": "2", "acct": "alice", "display_name": "Alice", "url": "https://mastodon.social/@alice"},
            "status": {
                "id": "st-9",
                "url": "https://mastodon.social/@alice/st-9",
                "visibility": "direct",
                "content": "<p>@me 你好呀</p>",
                "account": {"id": "2", "acct": "alice", "username": "alice"},
                "favourited": False,
                "reblogged": False,
                "bookmarked": False,
                "media_attachments": [],
            },
        }
        await controller.deliver_notification(acc, notif)
        bot.send_message.assert_awaited_once()

        link = await db.get_message_link_by_telegram_msg(500, 888)
        assert link is not None
        assert link.status_id == "st-9"
        assert link.visibility == "direct"

        # 2. Click Like button (act:fav:<link_id>)
        query = SimpleNamespace(
            data=f"act:fav:{link.id}",
            message=SimpleNamespace(chat_id=500, message_id=888),
            answer=AsyncMock(),
            edit_message_reply_markup=AsyncMock(),
        )
        upd_cb = SimpleNamespace(
            effective_user=SimpleNamespace(id=500),
            effective_chat=SimpleNamespace(id=500),
            effective_message=None,
            callback_query=query,
        )
        await controller.on_callback(upd_cb, SimpleNamespace(args=[]))
        mastodon.favourite.assert_awaited_once_with("https://mastodon.social", "tok", "st-9")
        query.edit_message_reply_markup.assert_awaited_once()
        refreshed = await db.get_message_link_by_id(link.id)
        assert refreshed is not None and refreshed.favourited is True

        # 3. Quote-reply to Telegram message 888 -> publishes Mastodon reply preserving direct visibility
        reply_msg = _make_message(
            message_id=900,
            chat_id=500,
            text="收到啦！",
            reply_to_message=SimpleNamespace(message_id=888),
        )
        upd_reply = SimpleNamespace(
            effective_user=SimpleNamespace(id=500),
            effective_chat=SimpleNamespace(id=500),
            effective_message=reply_msg,
            callback_query=None,
        )
        await controller.on_message(upd_reply, SimpleNamespace(args=[]))

        mastodon.create_status.assert_awaited_once()
        call_kwargs = mastodon.create_status.call_args.kwargs
        assert call_kwargs["in_reply_to_id"] == "st-9"
        assert call_kwargs["visibility"] == "direct"
        assert call_kwargs["status"] == "@alice 收到啦！"

        # 4. Unauthorized user is blocked by whitelist
        unauth_msg = _make_message(message_id=901, chat_id=999, text="hi")
        upd_unauth = SimpleNamespace(
            effective_user=SimpleNamespace(id=999),
            effective_chat=SimpleNamespace(id=999),
            effective_message=unauth_msg,
            callback_query=None,
        )
        await controller.on_message(upd_unauth, SimpleNamespace(args=[]))
        unauth_msg.reply_text.assert_awaited_once()
        assert "没有权限" in unauth_msg.reply_text.call_args.args[0]
    finally:
        await db.close()


@pytest.mark.asyncio
async def test_parse_text_modifiers():
    settings = Settings(telegram_bot_token="123:fake")
    controller = BotController(
        settings=settings,
        db=AsyncMock(),
        mastodon=AsyncMock(),
        bot=AsyncMock(),
    )
    body, vis, spoiler = controller._parse_text_modifiers("!private CW: 剧透\n这是正文内容", "public")
    assert vis == "private"
    assert spoiler == "剧透"
    assert body == "这是正文内容"


@pytest.mark.asyncio
async def test_home_timeline_command_and_pagination(tmp_path):
    settings = Settings(
        telegram_bot_token="123:fake",
        allowed_telegram_users={500},
        database_path=tmp_path / "tl.db",
    )
    db = Database(settings.database_path)
    await db.init()
    try:
        acc = await db.upsert_account(
            telegram_user_id=500,
            chat_id=500,
            instance_url="https://mastodon.social",
            mastodon_account_id="1",
            acct="me",
            username="me",
            display_name="Me",
            access_token="tok",
        )

        msg_ids = iter([1001, 1002, 1003, 1004, 1005])
        bot = AsyncMock()
        bot.send_message = AsyncMock(
            side_effect=lambda **kwargs: SimpleNamespace(message_id=next(msg_ids))
        )

        mastodon = AsyncMock()
        mastodon.get_home_timeline = AsyncMock(
            side_effect=[
                [
                    {
                        "id": "outer-200",
                        "account": {"id": "2", "acct": "bob", "display_name": "Bob"},
                        "reblog": {
                            "id": "orig-150",
                            "url": "https://remote.tld/@alice/orig-150",
                            "visibility": "public",
                            "content": "<p>Boosted post</p>",
                            "account": {"id": "3", "acct": "alice@remote.tld", "display_name": "Alice"},
                            "favourited": False,
                            "reblogged": False,
                            "bookmarked": False,
                            "media_attachments": [],
                        },
                    },
                    {
                        "id": "outer-199",
                        "url": "https://mastodon.social/@carol/outer-199",
                        "visibility": "public",
                        "content": "<p>Regular post</p>",
                        "account": {"id": "4", "acct": "carol", "display_name": "Carol"},
                        "favourited": True,
                        "reblogged": False,
                        "bookmarked": False,
                        "media_attachments": [],
                    },
                ],
                [
                    {
                        "id": "outer-198",
                        "url": "https://mastodon.social/@dave/outer-198",
                        "visibility": "public",
                        "content": "<p>Older post</p>",
                        "account": {"id": "5", "acct": "dave", "display_name": "Dave"},
                        "favourited": False,
                        "reblogged": False,
                        "bookmarked": False,
                        "media_attachments": [],
                    }
                ],
            ]
        )

        controller = BotController(settings=settings, db=db, mastodon=mastodon, bot=bot)

        # 1. Run /home 2
        home_msg = _make_message(message_id=10, chat_id=500, text="/home 2")
        upd_home = SimpleNamespace(
            effective_user=SimpleNamespace(id=500),
            effective_chat=SimpleNamespace(id=500),
            effective_message=home_msg,
            callback_query=None,
        )
        await controller.cmd_home(upd_home, SimpleNamespace(args=["2"]))

        mastodon.get_home_timeline.assert_awaited_with(
            "https://mastodon.social", "tok", limit=2, max_id=None
        )
        # 2 status messages + 1 navigation bar
        assert bot.send_message.await_count == 3

        # Boosted item linked to underlying original status ID (orig-150), not outer-200
        link_boosted = await db.get_message_link_by_telegram_msg(500, 1001)
        assert link_boosted is not None
        assert link_boosted.status_id == "orig-150"
        assert link_boosted.author_acct == "alice@remote.tld"

        # 2. Click "加载更早" pagination button
        query = SimpleNamespace(
            data=f"tl:more:{acc.id}:outer-199:2",
            message=SimpleNamespace(chat_id=500, message_id=1003),
            answer=AsyncMock(),
            edit_message_reply_markup=AsyncMock(),
        )
        upd_more = SimpleNamespace(
            effective_user=SimpleNamespace(id=500),
            effective_chat=SimpleNamespace(id=500),
            effective_message=None,
            callback_query=query,
        )
        await controller.on_callback(upd_more, SimpleNamespace(args=[]))

        query.edit_message_reply_markup.assert_awaited_once_with(reply_markup=None)
        mastodon.get_home_timeline.assert_awaited_with(
            "https://mastodon.social", "tok", limit=2, max_id="outer-199"
        )
        assert bot.send_message.await_count == 5
    finally:
        await db.close()


@pytest.mark.asyncio
async def test_reply_button_clears_pending_state_so_next_message_posts_new_toot(tmp_path):
    settings = Settings(
        telegram_bot_token="123:fake",
        allowed_telegram_users={500},
        database_path=tmp_path / "reply_clear.db",
    )
    db = Database(settings.database_path)
    await db.init()
    try:
        acc = await db.upsert_account(
            telegram_user_id=500,
            chat_id=500,
            instance_url="https://mastodon.social",
            mastodon_account_id="1",
            acct="me",
            username="me",
            display_name="Me",
            access_token="tok",
        )
        notif_link = await db.save_message_link(
            chat_id=500,
            telegram_message_id=46,
            account_row_id=acc.id,
            status_id="st-target",
            author_acct="friend@remote.tld",
            visibility="public",
            notification_type="mention",
        )

        bot = AsyncMock()
        bot.send_message = AsyncMock(return_value=SimpleNamespace(message_id=47))
        mastodon = AsyncMock()
        mastodon.create_status = AsyncMock(
            side_effect=[
                {
                    "id": "st-reply",
                    "url": "https://mastodon.social/@me/st-reply",
                    "visibility": "unlisted",
                    "content": "<p>@friend@remote.tld 好的</p>",
                    "media_attachments": [],
                },
                {
                    "id": "st-new",
                    "url": "https://mastodon.social/@me/st-new",
                    "visibility": "public",
                    "content": "<p>这是一条全新的嘟文</p>",
                    "media_attachments": [],
                },
            ]
        )

        controller = BotController(settings=settings, db=db, mastodon=mastodon, bot=bot)

        # 1. User clicks "回复" button on message 46 -> sends ForceReply prompt msg 47
        query = SimpleNamespace(
            data=f"act:rep:{notif_link.id}",
            message=SimpleNamespace(chat_id=500, message_id=46),
            answer=AsyncMock(),
        )
        await controller.on_callback(
            SimpleNamespace(
                effective_user=SimpleNamespace(id=500),
                effective_chat=SimpleNamespace(id=500),
                effective_message=None,
                callback_query=query,
            ),
            SimpleNamespace(args=[]),
        )
        assert (500, 500) in controller._pending_replies

        # 2. User answers the ForceReply prompt (Telegram sets reply_to_message=47)
        reply_msg = _make_message(
            message_id=48,
            chat_id=500,
            text="好的",
            reply_to_message=SimpleNamespace(message_id=47),
        )
        await controller.on_message(
            SimpleNamespace(
                effective_user=SimpleNamespace(id=500),
                effective_chat=SimpleNamespace(id=500),
                effective_message=reply_msg,
                callback_query=None,
            ),
            SimpleNamespace(args=[]),
        )
        assert (500, 500) not in controller._pending_replies
        assert mastodon.create_status.call_args_list[0].kwargs["in_reply_to_id"] == "st-target"

        # 3. User sends a brand-new unquoted message -> MUST post as a standalone toot
        standalone_msg = _make_message(
            message_id=50,
            chat_id=500,
            text="这是一条全新的嘟文",
            reply_to_message=None,
        )
        await controller.on_message(
            SimpleNamespace(
                effective_user=SimpleNamespace(id=500),
                effective_chat=SimpleNamespace(id=500),
                effective_message=standalone_msg,
                callback_query=None,
            ),
            SimpleNamespace(args=[]),
        )
        second_kwargs = mastodon.create_status.call_args_list[1].kwargs
        assert second_kwargs["in_reply_to_id"] is None
        assert second_kwargs["visibility"] == "public"
        assert second_kwargs["status"] == "这是一条全新的嘟文"
    finally:
        await db.close()



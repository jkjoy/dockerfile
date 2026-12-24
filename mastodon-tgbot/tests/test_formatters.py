from __future__ import annotations

from app.db import AccountRecord, MessageLinkRecord
from app.formatters import (
    build_status_keyboard,
    build_timeline_nav_keyboard,
    format_notification_message,
    format_timeline_status_message,
    mastodon_html_to_telegram_html,
)


def _sample_account() -> AccountRecord:
    return AccountRecord(
        id=1,
        telegram_user_id=100,
        chat_id=100,
        instance_url="https://mastodon.social",
        mastodon_account_id="10",
        acct="me",
        username="me",
        display_name="Me",
        access_token="tok",
        last_notification_id=None,
        streaming_enabled=True,
    )


def test_mastodon_html_to_telegram_html():
    raw = (
        '<p>Hello <strong>World</strong> &amp; <a href="https://example.com/a/b/c">'
        '<span class="invisible">https://</span>'
        '<span class="ellipsis">example.com/a</span>'
        '<span class="invisible">/b/c</span></a></p>'
        "<p>Line 1<br />Line 2 <code>x &lt; y</code></p>"
    )
    converted = mastodon_html_to_telegram_html(raw)
    assert "<b>World</b>" in converted
    assert '<a href="https://example.com/a/b/c">example.com/a…</a>' in converted
    assert "Line 1\nLine 2 <code>x &lt; y</code>" in converted


def test_format_notification_with_cw_and_poll():
    notif = {
        "id": "501",
        "type": "mention",
        "account": {
            "id": "20",
            "acct": "alice@remote.org",
            "display_name": "Alice",
            "url": "https://remote.org/@alice",
        },
        "status": {
            "id": "900",
            "visibility": "unlisted",
            "spoiler_text": "剧透警告",
            "content": "<p>正文内容在这里</p>",
            "poll": {
                "expired": True,
                "votes_count": 10,
                "options": [
                    {"title": "选项A", "votes_count": 7},
                    {"title": "选项B", "votes_count": 3},
                ],
            },
            "media_attachments": [
                {"type": "image", "url": "https://remote.org/img.jpg", "description": "一张图"}
            ],
        },
    }
    text = format_notification_message(_sample_account(), notif, show_account_badge=True)
    assert "提及 / 回复" in text
    assert "@me@mastodon.social" in text
    assert "⚠️ <b>CW:</b> 剧透警告" in text
    assert "<tg-spoiler>正文内容在这里</tg-spoiler>" in text
    assert "选项A — 7 票 (70%)" in text
    assert "🖼 图片 1" in text


def test_build_status_keyboard_variants():
    # Direct status: no reblog button
    direct_link = MessageLinkRecord(
        id=5,
        chat_id=1,
        telegram_message_id=10,
        account_row_id=1,
        status_id="st1",
        status_url="https://mastodon.social/@a/st1",
        author_acct="a",
        visibility="direct",
        favourited=True,
        reblogged=False,
        bookmarked=False,
        is_own_status=False,
        notification_type="mention",
        remote_account_id="2",
        remote_account_acct="a",
        following=False,
    )
    kb = build_status_keyboard(direct_link)
    assert kb is not None
    callbacks = [btn.callback_data for row in kb.inline_keyboard for btn in row if btn.callback_data]
    assert "act:fav:5" in callbacks
    assert "act:bmk:5" in callbacks
    assert "act:reb:5" not in callbacks
    assert "act:del:5" not in callbacks

    # Own public status with confirm_delete
    own_link = MessageLinkRecord(
        id=6,
        chat_id=1,
        telegram_message_id=11,
        account_row_id=1,
        status_id="st2",
        status_url="https://mastodon.social/@me/st2",
        author_acct="me",
        visibility="public",
        favourited=False,
        reblogged=False,
        bookmarked=False,
        is_own_status=True,
        notification_type=None,
        remote_account_id=None,
        remote_account_acct=None,
        following=False,
    )
    kb_own = build_status_keyboard(own_link)
    assert kb_own is not None
    cbs_own = [btn.callback_data for row in kb_own.inline_keyboard for btn in row if btn.callback_data]
    assert "act:reb:6" in cbs_own
    assert "act:del:6" in cbs_own

    kb_confirm = build_status_keyboard(own_link, confirm_delete=True)
    assert kb_confirm is not None
    cbs_confirm = [btn.callback_data for row in kb_confirm.inline_keyboard for btn in row]
    assert cbs_confirm == ["act:delok:6", "act:delno:6"]

    # Follow request notification
    freq_link = MessageLinkRecord(
        id=7,
        chat_id=1,
        telegram_message_id=12,
        account_row_id=1,
        status_id=None,
        status_url="https://remote/@bob",
        author_acct="bob",
        visibility="public",
        favourited=False,
        reblogged=False,
        bookmarked=False,
        is_own_status=False,
        notification_type="follow_request",
        remote_account_id="88",
        remote_account_acct="bob",
        following=False,
    )
    kb_freq = build_status_keyboard(freq_link)
    assert kb_freq is not None
    cbs_freq = [btn.callback_data for row in kb_freq.inline_keyboard for btn in row if btn.callback_data]
    assert cbs_freq == ["act:facc:7", "act:frej:7"]


def test_format_timeline_status_reblog_and_nav_keyboard():
    boosted_item = {
        "id": "outer-999",
        "account": {
            "id": "30",
            "acct": "booster",
            "display_name": "Booster",
            "url": "https://mastodon.social/@booster",
        },
        "reblog": {
            "id": "orig-123",
            "created_at": "2026-12-24T10:15:30.000Z",
            "visibility": "public",
            "spoiler_text": "",
            "content": "<p>Original timeline toot</p>",
            "replies_count": 2,
            "reblogs_count": 5,
            "favourites_count": 11,
            "account": {
                "id": "40",
                "acct": "author@remote.tld",
                "display_name": "Author",
                "url": "https://remote.tld/@author",
            },
            "media_attachments": [],
        },
    }
    text = format_timeline_status_message(_sample_account(), boosted_item, show_account_badge=True)
    assert "转嘟了" in text
    assert "Booster" in text
    assert "Author" in text
    assert "Original timeline toot" in text
    assert "2026-12-24 10:15 UTC" in text
    assert "💬 2 · 🔁 5 · ❤️ 11" in text

    nav = build_timeline_nav_keyboard(1, next_max_id="outer-999", limit=5)
    cbs = [btn.callback_data for row in nav.inline_keyboard for btn in row]
    assert cbs == ["tl:more:1:outer-999:5", "tl:refresh:1:5"]


def test_format_pleroma_reaction_and_gotosocial_ulid_nav():
    notif = {
        "id": "ApxNotif01",
        "type": "pleroma:emoji_reaction",
        "emoji": "🔥",
        "account": {"id": "ApxUser1", "acct": "neo@pleroma.tld", "display_name": "Neo"},
        "status": {
            "id": "ApxPost01",
            "visibility": "local",
            "content": "<p>Pleroma local post</p>",
            "media_attachments": [],
        },
    }
    text = format_notification_message(_sample_account(), notif)
    assert "表情回应 🔥" in text
    assert "🏠 仅本站" in text

    # GoToSocial 26-char ULID fits comfortably in 64-byte callback_data
    ulid = "01JH23456789ABCDEFGHJKMNPQ"
    nav = build_timeline_nav_keyboard(99, next_max_id=ulid, limit=10)
    cbs = [btn.callback_data for row in nav.inline_keyboard for btn in row]
    assert cbs == [f"tl:more:99:{ulid}:10", "tl:refresh:99:10"]



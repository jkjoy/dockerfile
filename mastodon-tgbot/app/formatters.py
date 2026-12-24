from __future__ import annotations

import html
import re
from html.parser import HTMLParser
from typing import Any, Dict, Iterable, List, Optional

from telegram import InlineKeyboardButton, InlineKeyboardMarkup

from app.config import DEFAULT_NOTIFY_TYPES
from app.db import AccountRecord, MessageLinkRecord

NOTIFICATION_LABELS: Dict[str, tuple[str, str]] = {
    "mention": ("💬", "提及 / 回复"),
    "reblog": ("🔁", "转嘟"),
    "favourite": ("❤️", "点赞"),
    "follow": ("👤", "新关注"),
    "follow_request": ("🙋", "关注请求"),
    "poll": ("📊", "投票结果"),
    "status": ("🔔", "订阅嘟文"),
    "update": ("✏️", "嘟文编辑"),
    "quote": ("💭", "引用嘟文"),
    "pleroma:emoji_reaction": ("😀", "表情回应"),
    "pleroma:chat_mention": ("🗨️", "私聊消息"),
}

VISIBILITY_LABELS: Dict[str, str] = {
    "public": "🌐 公开 (public)",
    "unlisted": "🔓 不公开 (unlisted)",
    "private": "🔒 仅关注者 (private)",
    "direct": "✉️ 仅提及 (direct)",
}

VISIBILITY_SHORT: Dict[str, str] = {
    "public": "🌐 公开",
    "unlisted": "🔓 不公开",
    "private": "🔒 仅关注者",
    "direct": "✉️ 私信",
    "mutuals_only": "🤝 仅互关",
    "local": "🏠 仅本站",
}


class _MastodonHTMLConverter(HTMLParser):
    """Converts Mastodon status HTML into valid Telegram HTML."""

    def __init__(self) -> None:
        super().__init__(convert_charrefs=True)
        self._parts: List[str] = []
        self._open_tags: List[str] = []
        self._invisible_depth = 0
        self._ellipsis_depth = 0
        self._in_pre = False

    def handle_starttag(self, tag: str, attrs: list[tuple[str, Optional[str]]]) -> None:
        tag = tag.lower()
        attr_map = dict(attrs)
        classes = set((attr_map.get("class") or "").split())

        if tag == "span":
            if "invisible" in classes:
                self._invisible_depth += 1
                return
            if "ellipsis" in classes:
                self._ellipsis_depth += 1
                return
            return

        if self._invisible_depth > 0:
            return

        if tag == "br":
            self._parts.append("\n")
        elif tag == "p":
            if self._parts and not self._parts[-1].endswith("\n\n"):
                if self._parts[-1].endswith("\n"):
                    self._parts.append("\n")
                else:
                    self._parts.append("\n\n")
        elif tag == "li":
            if self._parts and not self._parts[-1].endswith("\n"):
                self._parts.append("\n")
            self._parts.append("• ")
        elif tag == "a":
            href = (attr_map.get("href") or "").strip()
            if href and href.startswith(("http://", "https://")):
                safe_href = html.escape(href, quote=True)
                self._parts.append(f'<a href="{safe_href}">')
                self._open_tags.append("a")
            else:
                self._open_tags.append("")
        elif tag in ("b", "strong"):
            self._parts.append("<b>")
            self._open_tags.append("b")
        elif tag in ("i", "em"):
            self._parts.append("<i>")
            self._open_tags.append("i")
        elif tag == "u":
            self._parts.append("<u>")
            self._open_tags.append("u")
        elif tag in ("s", "del", "strike"):
            self._parts.append("<s>")
            self._open_tags.append("s")
        elif tag == "pre":
            self._in_pre = True
            self._parts.append("<pre>")
            self._open_tags.append("pre")
        elif tag == "code":
            if not self._in_pre:
                self._parts.append("<code>")
                self._open_tags.append("code")
            else:
                self._open_tags.append("")
        elif tag == "blockquote":
            if self._parts and not self._parts[-1].endswith("\n"):
                self._parts.append("\n")
            self._parts.append("<blockquote>")
            self._open_tags.append("blockquote")

    def handle_endtag(self, tag: str) -> None:
        tag = tag.lower()
        if tag == "span":
            if self._invisible_depth > 0:
                self._invisible_depth -= 1
                return
            if self._ellipsis_depth > 0:
                self._ellipsis_depth -= 1
                self._parts.append("…")
                return
            return

        if self._invisible_depth > 0:
            return

        if tag == "p":
            if self._parts and not self._parts[-1].endswith("\n\n"):
                self._parts.append("\n\n")
            return

        mapped = {
            "a": "a",
            "b": "b",
            "strong": "b",
            "i": "i",
            "em": "i",
            "u": "u",
            "s": "s",
            "del": "s",
            "strike": "s",
            "pre": "pre",
            "code": "code",
            "blockquote": "blockquote",
        }.get(tag)

        if mapped and self._open_tags:
            top = self._open_tags.pop()
            if top == "pre":
                self._in_pre = False
            if top:
                self._parts.append(f"</{top}>")

    def handle_data(self, data: str) -> None:
        if self._invisible_depth > 0:
            return
        self._parts.append(html.escape(data, quote=False))

    def get_result(self) -> str:
        # Close any unclosed tags defensively
        while self._open_tags:
            tag = self._open_tags.pop()
            if tag:
                self._parts.append(f"</{tag}>")
        text = "".join(self._parts)
        text = re.sub(r"\n{3,}", "\n\n", text)
        return text.strip()


def mastodon_html_to_telegram_html(raw_html: Optional[str]) -> str:
    if not raw_html:
        return ""
    parser = _MastodonHTMLConverter()
    parser.feed(raw_html)
    parser.close()
    return parser.get_result()


def strip_html_to_plain(raw_html: Optional[str]) -> str:
    if not raw_html:
        return ""
    tg_html = mastodon_html_to_telegram_html(raw_html)
    plain = re.sub(r"<[^>]+>", "", tg_html)
    return html.unescape(plain).strip()


def truncate_plain(text: str, max_chars: int) -> str:
    if len(text) <= max_chars:
        return text
    return text[: max(0, max_chars - 1)].rstrip() + "…"


def _format_actor(actor: Dict[str, Any]) -> str:
    display_name = (actor.get("display_name") or "").strip()
    acct = (actor.get("acct") or actor.get("username") or "unknown").strip()
    url = (actor.get("url") or "").strip()
    label = f"{display_name} (@{acct})" if display_name else f"@{acct}"
    safe_label = html.escape(label, quote=False)
    if url.startswith(("http://", "https://")):
        return f'<a href="{html.escape(url, quote=True)}">{safe_label}</a>'
    return f"<b>{safe_label}</b>"


def _format_poll(poll: Dict[str, Any]) -> str:
    options = poll.get("options") or []
    if not options:
        return ""
    votes_count = int(poll.get("votes_count") or 0)
    lines = ["📊 <b>投票</b>:"]
    for opt in options:
        title = html.escape(str(opt.get("title") or ""), quote=False)
        votes = opt.get("votes_count")
        if votes is not None and votes_count > 0:
            pct = round(int(votes) * 100 / votes_count)
            lines.append(f"• {title} — {votes} 票 ({pct}%)")
        elif votes is not None:
            lines.append(f"• {title} — {votes} 票")
        else:
            lines.append(f"• {title}")
    if poll.get("expired"):
        lines.append(f"<i>已结束 · 共 {votes_count} 票</i>")
    return "\n".join(lines)


def _format_media_summary(attachments: List[Dict[str, Any]], include_links: bool = True) -> str:
    if not attachments:
        return ""
    type_icons = {
        "image": "🖼 图片",
        "gifv": "🎞 动图",
        "video": "🎬 视频",
        "audio": "🎵 音频",
        "unknown": "📎 附件",
    }
    lines = []
    for idx, item in enumerate(attachments, start=1):
        mtype = str(item.get("type") or "unknown")
        label = type_icons.get(mtype, "📎 附件")
        desc = (item.get("description") or "").strip()
        url = (item.get("url") or item.get("remote_url") or "").strip()
        suffix = f": {html.escape(truncate_plain(desc, 60), quote=False)}" if desc else ""
        if include_links and url.startswith(("http://", "https://")):
            lines.append(f'• <a href="{html.escape(url, quote=True)}">{label} {idx}</a>{suffix}')
        else:
            lines.append(f"• {label} {idx}{suffix}")
    return "\n".join(lines)


def format_notification_message(
    account: AccountRecord,
    notification: Dict[str, Any],
    *,
    show_account_badge: bool = False,
    include_media_links: bool = True,
    max_length: int = 3800,
) -> str:
    notif_type = str(notification.get("type") or "unknown")
    icon, label = NOTIFICATION_LABELS.get(notif_type, ("🔔", f"通知 ({notif_type})"))
    if notif_type == "pleroma:emoji_reaction":
        emoji = str(notification.get("emoji") or "").strip()
        if emoji:
            label = f"表情回应 {emoji}"
    actor = notification.get("account") or {}
    status = notification.get("status")

    header_parts = [f"{icon} <b>{html.escape(label, quote=False)}</b>"]
    if show_account_badge:
        header_parts.append(f"<i>[{html.escape(account.full_handle, quote=False)}]</i>")

    lines: List[str] = [" ".join(header_parts)]
    if actor:
        lines.append(f"来自 {_format_actor(actor)}")

    if isinstance(status, dict):
        vis = str(status.get("visibility") or "public")
        vis_badge = VISIBILITY_SHORT.get(vis, vis)
        spoiler = (status.get("spoiler_text") or "").strip()
        body_html = mastodon_html_to_telegram_html(status.get("content"))

        if len(body_html) > max_length - 600:
            plain_cut = truncate_plain(strip_html_to_plain(status.get("content")), max(200, max_length - 700))
            body_html = html.escape(plain_cut, quote=False)

        lines.append("")
        if spoiler:
            lines.append(f"⚠️ <b>CW:</b> {html.escape(spoiler, quote=False)}")
            if body_html:
                lines.append(f"<tg-spoiler>{body_html}</tg-spoiler>")
        elif body_html:
            lines.append(body_html)

        poll = status.get("poll")
        if isinstance(poll, dict):
            poll_text = _format_poll(poll)
            if poll_text:
                lines.append("")
                lines.append(poll_text)

        attachments = status.get("media_attachments") or []
        if attachments:
            media_text = _format_media_summary(attachments, include_links=include_media_links)
            if media_text:
                lines.append("")
                lines.append(media_text)

        lines.append("")
        lines.append(f"<i>{vis_badge} · 直接引用本消息即可回复</i>")
    elif notif_type == "follow":
        note = truncate_plain(strip_html_to_plain(actor.get("note")), 200)
        if note:
            lines.append("")
            lines.append(f"<blockquote>{html.escape(note, quote=False)}</blockquote>")
    elif notif_type == "follow_request":
        note = truncate_plain(strip_html_to_plain(actor.get("note")), 200)
        if note:
            lines.append("")
            lines.append(f"<blockquote>{html.escape(note, quote=False)}</blockquote>")
        lines.append("")
        lines.append("<i>可使用下方按钮同意或拒绝该关注请求</i>")

    result = "\n".join(lines).strip()
    if len(result) > max_length:
        # Fallback to plain-safe truncation so we never break an open HTML tag
        plain_fallback = truncate_plain(re.sub(r"<[^>]+>", "", result), max_length - 32)
        return html.escape(html.unescape(plain_fallback), quote=False)
    return result


def _format_created_at(raw_iso: Optional[str]) -> str:
    if not raw_iso:
        return ""
    text = str(raw_iso).strip()
    # Format ISO 8601 like "2026-12-24T10:15:30.000Z" -> "2026-12-24 10:15 UTC"
    match = re.match(r"^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2})", text)
    if match:
        suffix = " UTC" if text.endswith("Z") else ""
        return f"{match.group(1)} {match.group(2)}{suffix}"
    return text


def format_timeline_status_message(
    account: AccountRecord,
    raw_status: Dict[str, Any],
    *,
    show_account_badge: bool = False,
    include_media_links: bool = True,
    max_length: int = 3800,
) -> str:
    reblog = raw_status.get("reblog")
    is_reblog = isinstance(reblog, dict) and bool(reblog.get("id"))
    target = reblog if is_reblog else raw_status
    booster = raw_status.get("account") or {}
    author = target.get("account") or {}

    lines: List[str] = []
    if is_reblog:
        boost_line = f"🔁 {_format_actor(booster)} <b>转嘟了</b>"
        if show_account_badge:
            boost_line += f" <i>[{html.escape(account.full_handle, quote=False)}]</i>"
        lines.append(boost_line)
        lines.append(f"👤 {_format_actor(author)}")
    else:
        author_line = f"👤 {_format_actor(author)}"
        if show_account_badge:
            author_line += f" <i>[{html.escape(account.full_handle, quote=False)}]</i>"
        lines.append(author_line)

    vis = str(target.get("visibility") or "public")
    vis_badge = VISIBILITY_SHORT.get(vis, vis)
    spoiler = (target.get("spoiler_text") or "").strip()
    body_html = mastodon_html_to_telegram_html(target.get("content"))

    if len(body_html) > max_length - 600:
        plain_cut = truncate_plain(
            strip_html_to_plain(target.get("content")), max(200, max_length - 700)
        )
        body_html = html.escape(plain_cut, quote=False)

    lines.append("")
    if spoiler:
        lines.append(f"⚠️ <b>CW:</b> {html.escape(spoiler, quote=False)}")
        if body_html:
            lines.append(f"<tg-spoiler>{body_html}</tg-spoiler>")
    elif body_html:
        lines.append(body_html)

    poll = target.get("poll")
    if isinstance(poll, dict):
        poll_text = _format_poll(poll)
        if poll_text:
            lines.append("")
            lines.append(poll_text)

    attachments = target.get("media_attachments") or []
    if attachments:
        media_text = _format_media_summary(attachments, include_links=include_media_links)
        if media_text:
            lines.append("")
            lines.append(media_text)

    stats_parts: List[str] = [vis_badge]
    created_str = _format_created_at(target.get("created_at"))
    if created_str:
        stats_parts.append(created_str)

    replies_cnt = int(target.get("replies_count") or 0)
    reblogs_cnt = int(target.get("reblogs_count") or 0)
    favs_cnt = int(target.get("favourites_count") or 0)
    stats_parts.append(f"💬 {replies_cnt} · 🔁 {reblogs_cnt} · ❤️ {favs_cnt}")

    lines.append("")
    lines.append(f"<i>{' · '.join(stats_parts)}</i>")

    result = "\n".join(lines).strip()
    if len(result) > max_length:
        plain_fallback = truncate_plain(re.sub(r"<[^>]+>", "", result), max_length - 32)
        return html.escape(html.unescape(plain_fallback), quote=False)
    return result


def build_timeline_nav_keyboard(
    account_row_id: int,
    *,
    next_max_id: Optional[str],
    limit: int,
) -> InlineKeyboardMarkup:
    row: List[InlineKeyboardButton] = []
    if next_max_id:
        more_cb = f"tl:more:{account_row_id}:{next_max_id}:{limit}"
        if len(more_cb.encode("utf-8")) <= 64:
            row.append(InlineKeyboardButton("⬇️ 加载更早", callback_data=more_cb))
    row.append(
        InlineKeyboardButton(
            "🔄 刷新最新", callback_data=f"tl:refresh:{account_row_id}:{limit}"
        )
    )
    return InlineKeyboardMarkup([row])


def format_posted_status_message(
    account: AccountRecord,
    status: Dict[str, Any],
    *,
    is_reply: bool = False,
    reply_to_acct: Optional[str] = None,
) -> str:
    vis = str(status.get("visibility") or "public")
    vis_badge = VISIBILITY_SHORT.get(vis, vis)
    action_title = "✅ 已回复嘟文" if is_reply else "✅ 已发布嘟文"
    lines = [
        f"<b>{action_title}</b> · <i>{html.escape(account.full_handle, quote=False)}</i>",
    ]
    if is_reply and reply_to_acct:
        lines.append(f"回复目标: <code>@{html.escape(reply_to_acct, quote=False)}</code>")

    spoiler = (status.get("spoiler_text") or "").strip()
    if spoiler:
        lines.append(f"⚠️ <b>CW:</b> {html.escape(spoiler, quote=False)}")

    body = mastodon_html_to_telegram_html(status.get("content"))
    if body:
        if len(body) > 1500:
            body = html.escape(truncate_plain(strip_html_to_plain(status.get("content")), 1500), quote=False)
        lines.append("")
        lines.append(body)

    media = status.get("media_attachments") or []
    if media:
        lines.append(f"\n📎 已附带 {len(media)} 个媒体文件")

    lines.append(f"\n<i>{vis_badge} · 引用本消息可继续追评</i>")
    return "\n".join(lines)


def build_status_keyboard(
    link: MessageLinkRecord, *, confirm_delete: bool = False
) -> Optional[InlineKeyboardMarkup]:
    rows: List[List[InlineKeyboardButton]] = []

    if link.notification_type == "follow_request" and link.remote_account_id:
        rows.append(
            [
                InlineKeyboardButton("✅ 同意关注", callback_data=f"act:facc:{link.id}"),
                InlineKeyboardButton("❌ 拒绝请求", callback_data=f"act:frej:{link.id}"),
            ]
        )
        if link.status_url:
            rows.append([InlineKeyboardButton("🔗 查看主页", url=link.status_url)])
        return InlineKeyboardMarkup(rows)

    if link.notification_type == "follow" and link.remote_account_id and not link.status_id:
        flw_label = "👥 已关注 (取消)" if link.following else "➕ 回关"
        row = [InlineKeyboardButton(flw_label, callback_data=f"act:flw:{link.id}")]
        if link.status_url:
            row.append(InlineKeyboardButton("🔗 主页", url=link.status_url))
        rows.append(row)
        return InlineKeyboardMarkup(rows)

    if not link.status_id:
        if link.status_url:
            return InlineKeyboardMarkup([[InlineKeyboardButton("🔗 查看详情", url=link.status_url)]])
        return None

    if confirm_delete and link.is_own_status:
        rows.append(
            [
                InlineKeyboardButton("⚠️ 确认删除该嘟文", callback_data=f"act:delok:{link.id}"),
                InlineKeyboardButton("↩️ 取消", callback_data=f"act:delno:{link.id}"),
            ]
        )
        return InlineKeyboardMarkup(rows)

    fav_text = "❤️ 已赞" if link.favourited else "🤍 点赞"
    bmk_text = "🔖 已藏" if link.bookmarked else "🔖 收藏"
    row1 = [InlineKeyboardButton(fav_text, callback_data=f"act:fav:{link.id}")]

    can_reblog = link.visibility in ("public", "unlisted") or (
        link.is_own_status and link.visibility == "private"
    )
    if can_reblog:
        reb_text = "🔁 已转" if link.reblogged else "🔁 转嘟"
        row1.append(InlineKeyboardButton(reb_text, callback_data=f"act:reb:{link.id}"))

    row1.append(InlineKeyboardButton(bmk_text, callback_data=f"act:bmk:{link.id}"))
    rows.append(row1)

    row2 = [InlineKeyboardButton("💬 回复", callback_data=f"act:rep:{link.id}")]
    if link.is_own_status:
        row2.append(InlineKeyboardButton("🗑 删除", callback_data=f"act:del:{link.id}"))
    if link.status_url:
        row2.append(InlineKeyboardButton("🔗 原文", url=link.status_url))
    rows.append(row2)

    return InlineKeyboardMarkup(rows)


def build_notify_settings_keyboard(enabled_types: Iterable[str]) -> InlineKeyboardMarkup:
    enabled_set = set(enabled_types)
    rows: List[List[InlineKeyboardButton]] = []
    current_row: List[InlineKeyboardButton] = []
    for ntype in DEFAULT_NOTIFY_TYPES:
        icon, label = NOTIFICATION_LABELS.get(ntype, ("🔔", ntype))
        mark = "✅" if ntype in enabled_set else "⬜"
        current_row.append(
            InlineKeyboardButton(f"{mark} {icon} {label}", callback_data=f"ntf:{ntype}")
        )
        if len(current_row) == 2:
            rows.append(current_row)
            current_row = []
    if current_row:
        rows.append(current_row)
    return InlineKeyboardMarkup(rows)


def build_visibility_keyboard(current_visibility: str) -> InlineKeyboardMarkup:
    rows: List[List[InlineKeyboardButton]] = []
    for vis, label in VISIBILITY_LABELS.items():
        prefix = "✅ " if vis == current_visibility else ""
        rows.append([InlineKeyboardButton(f"{prefix}{label}", callback_data=f"vis:{vis}")])
    return InlineKeyboardMarkup(rows)


def build_accounts_keyboard(
    accounts: List[AccountRecord],
    active_account_id: Optional[int],
    stream_statuses: Dict[int, str],
) -> InlineKeyboardMarkup:
    rows: List[List[InlineKeyboardButton]] = []
    for acc in accounts:
        is_active = acc.id == active_account_id
        stream_state = stream_statuses.get(acc.id, "stopped")
        active_badge = "⭐ " if is_active else ""
        toggle_label = "⏸ 暂停推送" if acc.streaming_enabled else "▶️ 恢复推送"
        rows.append(
            [
                InlineKeyboardButton(
                    f"{active_badge}{acc.full_handle} ({stream_state})",
                    callback_data=f"acc:switch:{acc.id}",
                )
            ]
        )
        rows.append(
            [
                InlineKeyboardButton(toggle_label, callback_data=f"acc:toggle:{acc.id}"),
                InlineKeyboardButton("🗑 解绑账号", callback_data=f"acc:remove:{acc.id}"),
            ]
        )
    return InlineKeyboardMarkup(rows)

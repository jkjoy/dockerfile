from __future__ import annotations

import asyncio
import html
import logging
import mimetypes
import re
import time
import uuid
from dataclasses import dataclass
from typing import Any, Dict, List, Optional, Tuple, Union

from telegram import (
    Bot,
    ForceReply,
    InlineKeyboardButton,
    InlineKeyboardMarkup,
    InputMediaPhoto,
    Message,
    Update,
)
from telegram.constants import ParseMode
from telegram.error import BadRequest, TelegramError
from telegram.ext import (
    Application,
    CallbackQueryHandler,
    CommandHandler,
    ContextTypes,
    MessageHandler,
    filters,
)

from app.config import Settings, VALID_VISIBILITIES
from app.db import AccountRecord, Database, MessageLinkRecord
from app.formatters import (
    VISIBILITY_LABELS,
    build_accounts_keyboard,
    build_notify_settings_keyboard,
    build_status_keyboard,
    build_timeline_nav_keyboard,
    build_visibility_keyboard,
    format_notification_message,
    format_posted_status_message,
    format_timeline_status_message,
)
from app.mastodon_client import MastodonAPIError, MastodonClient, normalize_instance_url
from app.misskey_client import MisskeyClient
from app.stream_manager import StreamManager

logger = logging.getLogger(__name__)

VISIBILITY_PREFIX_RE = re.compile(r"^!(public|unlisted|private|direct)\b\s*", re.IGNORECASE)
CW_PREFIX_RE = re.compile(r"^cw\s*[:：]\s*(.+?)\n(.*)$", re.IGNORECASE | re.DOTALL)


@dataclass
class PendingOAuthLogin:
    instance_url: str
    client_id: str
    client_secret: str
    awaiting_instance: bool = False


@dataclass
class PendingMiAuthLogin:
    user_id: int
    chat_id: int
    instance_url: str
    software: str


class BotController:
    """Handles all Telegram commands, callbacks, replies, posting, and notification delivery."""

    def __init__(
        self,
        *,
        settings: Settings,
        db: Database,
        mastodon: MastodonClient,
        bot: Bot,
        misskey: Optional[MisskeyClient] = None,
    ) -> None:
        self.settings = settings
        self.db = db
        self.mastodon = mastodon
        self.misskey = misskey or MisskeyClient(mastodon)
        self.bot = bot
        self.stream_manager: Optional[StreamManager] = None

        self._pending_logins: Dict[int, PendingOAuthLogin] = {}
        self._pending_miauth: Dict[str, PendingMiAuthLogin] = {}
        # (chat_id, user_id) -> (link_id, monotonic_expires_at)
        self._pending_replies: Dict[Tuple[int, int], Tuple[int, float]] = {}
        self._media_groups: Dict[Tuple[int, str], List[Message]] = {}
        self._media_group_tasks: Dict[Tuple[int, str], asyncio.Task[None]] = {}

    PENDING_REPLY_TTL_SECONDS = 300.0

    def _client_for(self, account: AccountRecord) -> Union[MastodonClient, MisskeyClient]:
        return self.misskey if account.platform == "misskey" else self.mastodon

    def attach_stream_manager(self, manager: StreamManager) -> None:
        self.stream_manager = manager

    def register_handlers(self, app: Application) -> None:
        app.add_handler(CommandHandler(["start", "help"], self.cmd_start))
        app.add_handler(CommandHandler("login", self.cmd_login))
        app.add_handler(CommandHandler("login_token", self.cmd_login_token))
        app.add_handler(CommandHandler("cancel", self.cmd_cancel))
        app.add_handler(CommandHandler("accounts", self.cmd_accounts))
        app.add_handler(CommandHandler("switch", self.cmd_accounts))
        app.add_handler(CommandHandler(["post", "toot"], self.cmd_post))
        app.add_handler(CommandHandler("cw", self.cmd_cw))
        app.add_handler(CommandHandler(["home", "timeline", "tl"], self.cmd_home))
        app.add_handler(CommandHandler("visibility", self.cmd_visibility))
        app.add_handler(CommandHandler("notify", self.cmd_notify))
        app.add_handler(CommandHandler("settings", self.cmd_settings))
        app.add_handler(CommandHandler("status", self.cmd_status))
        app.add_handler(CallbackQueryHandler(self.on_callback))
        app.add_handler(
            MessageHandler(
                (filters.TEXT | filters.PHOTO | filters.VIDEO | filters.Document.ALL | filters.AUDIO | filters.ANIMATION)
                & ~filters.COMMAND,
                self.on_message,
            )
        )

    # ---------- Access Control ----------

    async def _check_access(self, update: Update) -> bool:
        user = update.effective_user
        if user is None:
            return False
        if self.settings.is_user_allowed(user.id):
            return True
        if update.callback_query:
            await update.callback_query.answer("无权限使用此机器人", show_alert=True)
        elif update.effective_message:
            await update.effective_message.reply_text("⛔ 你没有权限使用此机器人。")
        return False

    # ---------- Commands ----------

    async def cmd_start(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        assert user is not None and chat is not None
        await self.db.ensure_user(user.id, chat.id)

        text = (
            "🐘 <b>Fediverse Telegram 实时助手</b>\n\n"
            "兼容 <b>Mastodon、Pleroma / Akkoma、GoToSocial、Hollo、Misskey / Sharkey / Firefish</b> 实例，支持实时接收通知、拉取首页时间线，并在 Telegram 中一键点赞、转嘟/转帖、收藏、回复与发帖。\n\n"
            "<b>常用命令：</b>\n"
            "• <code>/login 实例域名</code> — 自动识别实例类型并授权绑定（OAuth / MiAuth）\n"
            "• <code>/login_token 实例地址 Token</code> — 直接用 Access Token 绑定\n"
            "• <code>/accounts</code> — 查看、切换、暂停或解绑账号\n"
            "• <code>/home [条数]</code> — 查看/拉取首页时间线（默认 5 条，支持翻页）\n"
            "• <code>/post 内容</code> — 发布新嘟文（私聊中也可直接发文字/图片）\n"
            "• <code>/cw 折叠标题 | 正文</code> — 发布带内容警告 (CW) 的嘟文\n"
            "• <code>/visibility</code> — 设置默认可见性（公开/不公开/仅关注者/私信）\n"
            "• <code>/notify</code> — 自定义接收哪些类型的实时通知\n"
            "• <code>/settings</code> — 机器人偏好设置\n"
            "• <code>/status</code> — 查看实时连接状态\n"
            "• <code>/cancel</code> — 取消当前输入操作\n\n"
            "💡 <b>快捷交互：</b>\n"
            "• 点击通知下方按钮即可 <b>点赞 / 转嘟 / 收藏 / 回复</b>\n"
            "• 在 Telegram 中直接 <b>引用回复</b> 任意通知或已发嘟文，即可回复到 Mastodon（支持图文）"
        )
        assert update.effective_message is not None
        await update.effective_message.reply_text(text, parse_mode=ParseMode.HTML)

    async def cmd_cancel(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        assert user is not None and chat is not None and update.effective_message is not None
        removed_login = self._pending_logins.pop(user.id, None)
        removed_reply = self._pending_replies.pop((chat.id, user.id), None)
        if removed_login or removed_reply:
            await update.effective_message.reply_text("已取消当前操作。")
        else:
            await update.effective_message.reply_text("当前没有进行中的操作。")

    async def cmd_login(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        assert user is not None and chat is not None and update.effective_message is not None
        await self.db.ensure_user(user.id, chat.id)

        if not context.args:
            self._pending_logins[user.id] = PendingOAuthLogin(
                instance_url="",
                client_id="",
                client_secret="",
                awaiting_instance=True,
            )
            await update.effective_message.reply_text(
                "请输入你的 Mastodon 实例域名（例如 <code>mastodon.social</code> 或 <code>m.cmx.im</code>），发送 /cancel 取消：",
                parse_mode=ParseMode.HTML,
                reply_markup=ForceReply(selective=True, input_field_placeholder="mastodon.social"),
            )
            return

        await self._start_oauth_for_instance(update.effective_message, user.id, context.args[0])

    async def _start_oauth_for_instance(
        self, message: Message, telegram_user_id: int, raw_instance: str
    ) -> None:
        try:
            instance_url = normalize_instance_url(raw_instance)
        except ValueError as exc:
            await message.reply_text(f"❌ {exc}")
            return

        # Auto-detect Misskey / Sharkey / Firefish instances and use MiAuth
        misskey_sw: Optional[str] = None
        try:
            misskey_sw = await self.misskey.detect_software(instance_url)
        except Exception as exc:
            logger.debug("Misskey probe failed on %s: %s", instance_url, exc)

        if misskey_sw:
            session_id = uuid.uuid4().hex
            self._pending_miauth[session_id] = PendingMiAuthLogin(
                user_id=telegram_user_id,
                chat_id=message.chat_id,
                instance_url=instance_url,
                software=misskey_sw,
            )
            auth_url = self.misskey.build_miauth_url(
                instance_url,
                session_id,
                app_name=self.settings.app_name,
            )
            keyboard = InlineKeyboardMarkup(
                [
                    [InlineKeyboardButton(f"🔐 前往 {misskey_sw} 授权 (MiAuth)", url=auth_url)],
                    [InlineKeyboardButton("✅ 我已完成授权，点击验证绑定", callback_data=f"miauth:{session_id}")],
                ]
            )
            await message.reply_text(
                f"已检测到 <b>{html.escape(misskey_sw)}</b> 实例：<b>{html.escape(instance_url)}</b>\n\n"
                "1️⃣ 点击上方链接前往浏览器同意授权\n"
                "2️⃣ 授权完成后回到这里，点击下方 <b>「✅ 我已完成授权」</b> 按钮即可完成绑定（无需复制授权码）。",
                parse_mode=ParseMode.HTML,
                reply_markup=keyboard,
            )
            return

        try:
            app_record = await self.db.get_oauth_app(instance_url)
            if (
                app_record is None
                or app_record.app_name != self.settings.app_name
                or app_record.website != self.settings.app_website
            ):
                registered = await self.mastodon.register_app(
                    instance_url,
                    app_name=self.settings.app_name,
                    website=self.settings.app_website,
                )
                app_record = await self.db.save_oauth_app(
                    instance_url,
                    str(registered["client_id"]),
                    str(registered["client_secret"]),
                    app_name=self.settings.app_name,
                    website=self.settings.app_website,
                )
        except Exception as exc:
            logger.exception("Failed to register OAuth app on %s", instance_url)
            await message.reply_text(f"❌ 无法连接到实例 {instance_url}：{exc}")
            return

        auth_url = self.mastodon.build_authorize_url(instance_url, app_record.client_id)
        self._pending_logins[telegram_user_id] = PendingOAuthLogin(
            instance_url=instance_url,
            client_id=app_record.client_id,
            client_secret=app_record.client_secret,
            awaiting_instance=False,
        )

        keyboard = InlineKeyboardMarkup(
            [[InlineKeyboardButton("🔐 前往 Mastodon 授权", url=auth_url)]]
        )
        await message.reply_text(
            f"请点击下方按钮前往 <b>{html.escape(instance_url)}</b> 完成授权，然后将页面显示的 <b>授权码 (Authorization Code)</b> 直接发送给我：\n\n"
            f"<i>发送 /cancel 可随时取消</i>",
            parse_mode=ParseMode.HTML,
            reply_markup=keyboard,
        )

    async def cmd_login_token(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        msg = update.effective_message
        assert user is not None and chat is not None and msg is not None

        if len(context.args or []) < 2:
            await msg.reply_text(
                "用法：<code>/login_token 实例域名 AccessToken</code>\n"
                "示例：<code>/login_token mastodon.social xxxxx</code>",
                parse_mode=ParseMode.HTML,
            )
            return

        raw_instance = context.args[0]
        token = context.args[1].strip()
        # Try to delete message containing sensitive token
        try:
            await msg.delete()
        except TelegramError:
            pass

        try:
            instance_url = normalize_instance_url(raw_instance)
            misskey_sw = await self.misskey.detect_software(instance_url)
            platform = "misskey" if misskey_sw else "mastodon"
            account = await self._bind_account_with_token(
                telegram_user_id=user.id,
                chat_id=chat.id,
                instance_url=instance_url,
                access_token=token,
                platform=platform,
            )
        except Exception as exc:
            await self.bot.send_message(chat_id=chat.id, text=f"❌ 绑定失败：{exc}")
            return

        await self.bot.send_message(
            chat_id=chat.id,
            text=(
                f"✅ 账号绑定成功：<b>{html.escape(account.full_handle)}</b>\n"
                f"实时通知流已自动启动，已设为当前默认账号。"
            ),
            parse_mode=ParseMode.HTML,
        )

    async def _bind_account_with_token(
        self,
        *,
        telegram_user_id: int,
        chat_id: int,
        instance_url: str,
        access_token: str,
        platform: str = "mastodon",
    ) -> AccountRecord:
        client = self.misskey if platform == "misskey" else self.mastodon
        profile = await client.verify_credentials(instance_url, access_token)
        mastodon_account_id = str(profile["id"])
        username = str(profile.get("username") or "")
        acct = str(profile.get("acct") or username)
        display_name = str(profile.get("display_name") or username)

        # Grab latest notification ID so first connect won't flood historical alerts
        last_notif_id: Optional[str] = None
        try:
            recent = await client.get_notifications(
                instance_url, access_token, limit=1
            )
            if recent:
                last_notif_id = str(recent[0].get("id") or "") or None
        except Exception as exc:
            logger.debug("Could not prefetch latest notification on login: %s", exc)

        account = await self.db.upsert_account(
            telegram_user_id=telegram_user_id,
            chat_id=chat_id,
            instance_url=instance_url,
            mastodon_account_id=mastodon_account_id,
            acct=acct,
            username=username,
            display_name=display_name,
            access_token=access_token,
            last_notification_id=last_notif_id,
            platform=platform,
        )
        if last_notif_id:
            await self.db.mark_notification_delivered(account.id, last_notif_id)

        if self.stream_manager is not None:
            self.stream_manager.start_account(account)

        return account

    async def cmd_accounts(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        msg = update.effective_message
        assert user is not None and msg is not None

        accounts = await self.db.list_user_accounts(user.id)
        if not accounts:
            await msg.reply_text("你尚未绑定任何 Mastodon 账号，请使用 /login 绑定。")
            return

        user_settings = await self.db.get_user(user.id)
        active_id = user_settings.active_account_id if user_settings else None
        statuses = {
            acc.id: (self.stream_manager.get_status(acc.id) if self.stream_manager else "n/a")
            for acc in accounts
        }
        keyboard = build_accounts_keyboard(accounts, active_id, statuses)
        await msg.reply_text(
            "👥 <b>已绑定的 Mastodon 账号</b>\n点击账号名可切换默认发嘟账号：",
            parse_mode=ParseMode.HTML,
            reply_markup=keyboard,
        )

    async def cmd_visibility(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        msg = update.effective_message
        assert user is not None and chat is not None and msg is not None
        user_settings = await self.db.ensure_user(user.id, chat.id)

        if context.args:
            choice = context.args[0].strip().lower()
            if choice not in VALID_VISIBILITIES:
                await msg.reply_text(
                    f"❌ 无效可见性，可选值：{', '.join(VALID_VISIBILITIES)}"
                )
                return
            await self.db.set_user_visibility(user.id, choice)
            await msg.reply_text(f"✅ 默认发嘟可见性已更新为：{VISIBILITY_LABELS[choice]}")
            return

        await msg.reply_text(
            f"当前默认发嘟可见性：<b>{VISIBILITY_LABELS[user_settings.default_visibility]}</b>\n请选择新的默认可见性：",
            parse_mode=ParseMode.HTML,
            reply_markup=build_visibility_keyboard(user_settings.default_visibility),
        )

    async def cmd_notify(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        msg = update.effective_message
        assert user is not None and chat is not None and msg is not None
        user_settings = await self.db.ensure_user(user.id, chat.id)

        await msg.reply_text(
            "🔔 <b>实时通知过滤设置</b>\n点击下方按钮开启或关闭对应类型的通知推送：",
            parse_mode=ParseMode.HTML,
            reply_markup=build_notify_settings_keyboard(user_settings.notify_types),
        )

    async def cmd_settings(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        msg = update.effective_message
        assert user is not None and chat is not None and msg is not None
        user_settings = await self.db.ensure_user(user.id, chat.id)

        await msg.reply_text(
            self._render_settings_text(user_settings.default_visibility, user_settings.direct_post_enabled),
            parse_mode=ParseMode.HTML,
            reply_markup=self._build_settings_keyboard(user_settings.direct_post_enabled),
        )

    def _render_settings_text(self, visibility: str, direct_post_enabled: bool) -> str:
        mode = "开启（私聊直接发文字/图片即发嘟）" if direct_post_enabled else "关闭（需使用 /post 命令发嘟）"
        return (
            "⚙️ <b>个人偏好设置</b>\n\n"
            f"• 默认可见性：<b>{VISIBILITY_LABELS.get(visibility, visibility)}</b>\n"
            f"• 私聊直发模式：<b>{mode}</b>\n\n"
            "提示：发嘟时在开头加上 <code>!unlisted</code> / <code>!private</code> / <code>!direct</code> 可临时指定本次可见性；"
            "第一行写 <code>CW: 标题</code> 可自动附加内容警告。"
        )

    def _build_settings_keyboard(self, direct_post_enabled: bool) -> InlineKeyboardMarkup:
        toggle_label = "📝 关闭私聊直发模式" if direct_post_enabled else "📝 开启私聊直发模式"
        return InlineKeyboardMarkup(
            [
                [InlineKeyboardButton(toggle_label, callback_data="cfg:toggle_direct")],
                [
                    InlineKeyboardButton("🌐 调整可见性", callback_data="cfg:open_vis"),
                    InlineKeyboardButton("🔔 通知过滤", callback_data="cfg:open_ntf"),
                ],
            ]
        )

    async def cmd_status(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        msg = update.effective_message
        assert user is not None and msg is not None

        accounts = await self.db.list_user_accounts(user.id)
        if not accounts:
            await msg.reply_text("当前未绑定任何 Mastodon 账号。使用 /login 开始。")
            return

        user_settings = await self.db.get_user(user.id)
        active_id = user_settings.active_account_id if user_settings else None
        lines = ["📡 <b>实时通知流状态</b>\n"]
        for acc in accounts:
            state = self.stream_manager.get_status(acc.id) if self.stream_manager else "stopped"
            software = (
                self.stream_manager.get_software(acc.id) if self.stream_manager else "unknown"
            )
            sw_part = f" | 后端: <code>{html.escape(software)}</code>" if software != "unknown" else ""
            star = " ⭐" if acc.id == active_id else ""
            lines.append(
                f"• <b>{html.escape(acc.full_handle)}</b>{star}\n"
                f"  状态: <code>{html.escape(state)}</code>{sw_part} | 推送开关: {'开启' if acc.streaming_enabled else '暂停'}"
            )
        await msg.reply_text("\n".join(lines), parse_mode=ParseMode.HTML)

    async def cmd_post(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        msg = update.effective_message
        assert user is not None and chat is not None and msg is not None

        raw_text = msg.text or ""
        parts = raw_text.split(maxsplit=1)
        body = parts[1].strip() if len(parts) > 1 else ""
        if not body:
            await msg.reply_text("用法：<code>/post 你的嘟文内容</code>", parse_mode=ParseMode.HTML)
            return

        self._pending_replies.pop((chat.id, user.id), None)
        await self._publish_status_from_messages(
            user_id=user.id,
            chat_id=chat.id,
            messages=[msg],
            override_text=body,
            reply_link=None,
        )

    async def cmd_cw(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        msg = update.effective_message
        assert user is not None and chat is not None and msg is not None

        raw_text = msg.text or ""
        parts = raw_text.split(maxsplit=1)
        rest = parts[1].strip() if len(parts) > 1 else ""
        spoiler = ""
        body = ""
        if "|" in rest:
            spoiler, body = [p.strip() for p in rest.split("|", 1)]
        elif "\n" in rest:
            spoiler, body = [p.strip() for p in rest.split("\n", 1)]

        if not spoiler or not body:
            await msg.reply_text(
                "用法：<code>/cw 折叠警告标题 | 嘟文正文</code>\n或者标题与正文换行分隔。",
                parse_mode=ParseMode.HTML,
            )
            return

        self._pending_replies.pop((chat.id, user.id), None)
        await self._publish_status_from_messages(
            user_id=user.id,
            chat_id=chat.id,
            messages=[msg],
            override_text=body,
            override_spoiler=spoiler,
            reply_link=None,
        )

    async def cmd_home(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        msg = update.effective_message
        assert user is not None and chat is not None and msg is not None

        account = await self.db.get_active_account(user.id)
        if account is None:
            await msg.reply_text("你尚未绑定 Mastodon 账号，请先使用 /login 绑定。")
            return

        limit = 5
        if context.args:
            try:
                limit = int(context.args[0])
            except ValueError:
                await msg.reply_text(
                    "用法：<code>/home [条数]</code>（例如 <code>/home 10</code>，范围 1~15）",
                    parse_mode=ParseMode.HTML,
                )
                return
            limit = max(1, min(15, limit))

        await self._deliver_home_timeline_page(
            account=account,
            chat_id=chat.id,
            limit=limit,
            max_id=None,
        )

    async def _deliver_home_timeline_page(
        self,
        *,
        account: AccountRecord,
        chat_id: int,
        limit: int = 5,
        max_id: Optional[str] = None,
    ) -> int:
        try:
            statuses = await self._client_for(account).get_home_timeline(
                account.instance_url,
                account.access_token,
                limit=limit,
                max_id=max_id,
            )
        except MastodonAPIError as exc:
            await self.bot.send_message(
                chat_id=chat_id,
                text=f"❌ 拉取首页时间线失败 ({exc.status})：{exc.message}",
            )
            return 0
        except Exception as exc:
            logger.exception("Failed to fetch home timeline for %s", account.full_handle)
            await self.bot.send_message(
                chat_id=chat_id,
                text=f"❌ 拉取首页时间线失败：{exc}",
            )
            return 0

        if not statuses:
            empty_msg = (
                "📭 没有更早的首页时间线嘟文了。"
                if max_id
                else f"📭 <b>{html.escape(account.full_handle)}</b> 的首页时间线暂时为空。"
            )
            await self.bot.send_message(
                chat_id=chat_id,
                text=empty_msg,
                parse_mode=ParseMode.HTML,
                reply_markup=build_timeline_nav_keyboard(
                    account.id, next_max_id=None, limit=limit
                ),
            )
            return 0

        user_accounts = await self.db.list_user_accounts(account.telegram_user_id)
        show_badge = len(user_accounts) > 1

        for raw_status in statuses:
            await self._deliver_timeline_status(
                account=account,
                chat_id=chat_id,
                raw_status=raw_status,
                show_badge=show_badge,
            )

        oldest_id = str(statuses[-1].get("id") or "") or None
        nav_markup = build_timeline_nav_keyboard(
            account.id, next_max_id=oldest_id, limit=limit
        )
        await self.bot.send_message(
            chat_id=chat_id,
            text=(
                f"📰 <b>首页时间线</b> · <i>{html.escape(account.full_handle)}</i>\n"
                f"本次已加载 {len(statuses)} 条嘟文（支持点击按钮互动或直接引用回复）"
            ),
            parse_mode=ParseMode.HTML,
            reply_markup=nav_markup,
        )
        return len(statuses)

    async def _deliver_timeline_status(
        self,
        *,
        account: AccountRecord,
        chat_id: int,
        raw_status: Dict[str, Any],
        show_badge: bool,
    ) -> None:
        reblog = raw_status.get("reblog")
        target = reblog if isinstance(reblog, dict) and reblog.get("id") else raw_status

        status_id = str(target.get("id") or "")
        if not status_id:
            return

        raw_url = str(target.get("url") or target.get("uri") or "").strip()
        status_url = raw_url if raw_url.startswith(("http://", "https://")) else None
        status_author = target.get("account") or {}
        author_acct = (
            str(status_author.get("acct") or status_author.get("username") or "") or None
        )
        is_own_status = str(status_author.get("id") or "") == account.mastodon_account_id

        link = await self.db.save_message_link(
            chat_id=chat_id,
            telegram_message_id=None,
            account_row_id=account.id,
            status_id=status_id,
            status_url=status_url,
            author_acct=author_acct,
            visibility=str(target.get("visibility") or "public"),
            favourited=bool(target.get("favourited", False)),
            reblogged=bool(target.get("reblogged", False)),
            bookmarked=bool(target.get("bookmarked", False)),
            is_own_status=is_own_status,
            notification_type=None,
            remote_account_id=str(status_author.get("id") or "") or None,
            remote_account_acct=author_acct,
        )

        keyboard = build_status_keyboard(link)
        attachments = target.get("media_attachments") or []
        image_urls = [
            str(item.get("preview_url") or item.get("url") or "")
            for item in attachments
            if item.get("type") == "image" and (item.get("preview_url") or item.get("url"))
        ]
        spoiler_present = bool((target.get("spoiler_text") or "").strip())
        sensitive_media = bool(target.get("sensitive", False))

        sent_message: Optional[Message] = None
        try:
            if len(image_urls) == 1 and not spoiler_present and not sensitive_media:
                caption = format_timeline_status_message(
                    account,
                    raw_status,
                    show_account_badge=show_badge,
                    include_media_links=False,
                    max_length=950,
                )
                if len(caption) <= 1024:
                    try:
                        sent_message = await self.bot.send_photo(
                            chat_id=chat_id,
                            photo=image_urls[0],
                            caption=caption,
                            parse_mode=ParseMode.HTML,
                            reply_markup=keyboard,
                        )
                    except TelegramError as exc:
                        logger.debug("timeline send_photo failed, falling back to text: %s", exc)

            if sent_message is None and len(image_urls) > 1 and not spoiler_present and not sensitive_media:
                try:
                    album = [InputMediaPhoto(media=u) for u in image_urls[:4]]
                    await self.bot.send_media_group(chat_id=chat_id, media=album)
                except TelegramError as exc:
                    logger.debug("timeline send_media_group failed, continuing with text card: %s", exc)

            if sent_message is None:
                text = format_timeline_status_message(
                    account,
                    raw_status,
                    show_account_badge=show_badge,
                    include_media_links=True,
                )
                sent_message = await self.bot.send_message(
                    chat_id=chat_id,
                    text=text,
                    parse_mode=ParseMode.HTML,
                    reply_markup=keyboard,
                    disable_web_page_preview=True,
                )

            await self.db.bind_message_link_telegram_id(link.id, sent_message.message_id)
        except Exception:
            await self.db.delete_message_link(link.id)
            raise

    # ---------- Text / Media Message Handling ----------

    async def on_message(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        user = update.effective_user
        chat = update.effective_chat
        msg = update.effective_message
        assert user is not None and chat is not None and msg is not None

        # 1. Pending OAuth login flow
        pending_login = self._pending_logins.get(user.id)
        if pending_login is not None and msg.text:
            text = msg.text.strip()
            if pending_login.awaiting_instance:
                self._pending_logins.pop(user.id, None)
                await self._start_oauth_for_instance(msg, user.id, text)
                return
            await self._complete_oauth_login(msg, user.id, chat.id, pending_login, text)
            return

        # 2. Album (media_group) debouncing
        if msg.media_group_id:
            group_key = (chat.id, str(msg.media_group_id))
            self._media_groups.setdefault(group_key, []).append(msg)
            prev_task = self._media_group_tasks.get(group_key)
            if prev_task and not prev_task.done():
                prev_task.cancel()
            self._media_group_tasks[group_key] = asyncio.create_task(
                self._flush_media_group(group_key, user.id, chat.id)
            )
            return

        await self._handle_single_or_group_messages(user.id, chat.id, [msg])

    async def _flush_media_group(
        self, group_key: Tuple[int, str], user_id: int, chat_id: int
    ) -> None:
        try:
            await asyncio.sleep(1.2)
            messages = self._media_groups.pop(group_key, [])
            self._media_group_tasks.pop(group_key, None)
            if messages:
                await self._handle_single_or_group_messages(user_id, chat_id, messages)
        except asyncio.CancelledError:
            pass

    async def _handle_single_or_group_messages(
        self, user_id: int, chat_id: int, messages: List[Message]
    ) -> None:
        first_msg = messages[0]

        # Resolve if this is a reply to a Mastodon notification/status message
        reply_link: Optional[MessageLinkRecord] = None
        if first_msg.reply_to_message is not None:
            reply_link = await self.db.get_message_link_by_telegram_msg(
                chat_id, first_msg.reply_to_message.message_id
            )
            # Clear pending reply state when the user replies via ForceReply / quote-reply
            if reply_link is not None:
                self._pending_replies.pop((chat_id, user_id), None)
        else:
            pending_entry = self._pending_replies.pop((chat_id, user_id), None)
            if pending_entry is not None:
                pending_link_id, expires_at = pending_entry
                if time.monotonic() <= expires_at:
                    reply_link = await self.db.get_message_link_by_id(pending_link_id)

        if reply_link is not None:
            if not reply_link.status_id:
                await first_msg.reply_text("⚠️ 该消息未关联可回复的嘟文。")
                return
            await self._publish_status_from_messages(
                user_id=user_id,
                chat_id=chat_id,
                messages=messages,
                reply_link=reply_link,
            )
            return

        # Support /post, /toot, /cw in media captions even when direct-post mode is off
        caption = (first_msg.caption or "").strip()
        if caption.startswith(("/post ", "/toot ", "/cw ")):
            if caption.startswith("/cw "):
                rest = caption[4:].strip()
                spoiler, body = "", ""
                if "|" in rest:
                    spoiler, body = [p.strip() for p in rest.split("|", 1)]
                elif "\n" in rest:
                    spoiler, body = [p.strip() for p in rest.split("\n", 1)]
                if spoiler:
                    await self._publish_status_from_messages(
                        user_id=user_id,
                        chat_id=chat_id,
                        messages=messages,
                        override_text=body,
                        override_spoiler=spoiler,
                        reply_link=None,
                    )
                    return
            else:
                parts = caption.split(maxsplit=1)
                body = parts[1].strip() if len(parts) > 1 else ""
                await self._publish_status_from_messages(
                    user_id=user_id,
                    chat_id=chat_id,
                    messages=messages,
                    override_text=body,
                    reply_link=None,
                )
                return

        # Otherwise check direct-post mode (only in private chats so group chats aren't spammed)
        if first_msg.chat.type != "private":
            return

        user_settings = await self.db.ensure_user(user_id, chat_id)
        if not user_settings.direct_post_enabled:
            await first_msg.reply_text(
                "当前已关闭私聊直发模式。请使用 <code>/post 内容</code> 发嘟，或引用回复通知消息进行回复。",
                parse_mode=ParseMode.HTML,
            )
            return

        await self._publish_status_from_messages(
            user_id=user_id,
            chat_id=chat_id,
            messages=messages,
            reply_link=None,
        )

    async def _complete_oauth_login(
        self,
        msg: Message,
        user_id: int,
        chat_id: int,
        pending: PendingOAuthLogin,
        code: str,
    ) -> None:
        self._pending_logins.pop(user_id, None)
        try:
            token_resp = await self.mastodon.exchange_code(
                pending.instance_url,
                client_id=pending.client_id,
                client_secret=pending.client_secret,
                code=code,
            )
            access_token = str(token_resp["access_token"])
            account = await self._bind_account_with_token(
                telegram_user_id=user_id,
                chat_id=chat_id,
                instance_url=pending.instance_url,
                access_token=access_token,
            )
        except Exception as exc:
            logger.exception("OAuth code exchange failed on %s", pending.instance_url)
            await msg.reply_text(
                f"❌ 授权失败：{exc}\n请重新运行 /login {pending.instance_url}"
            )
            return

        await msg.reply_text(
            f"✅ 授权并绑定成功：<b>{html.escape(account.full_handle)}</b>\n"
            f"实时通知推送已启动，并已切换为当前默认账号。",
            parse_mode=ParseMode.HTML,
        )

    # ---------- Posting & Replying ----------

    def _parse_text_modifiers(
        self, raw_text: str, default_visibility: str
    ) -> Tuple[str, str, Optional[str]]:
        text = raw_text.strip()
        visibility = default_visibility
        spoiler: Optional[str] = None

        vis_match = VISIBILITY_PREFIX_RE.match(text)
        if vis_match:
            visibility = vis_match.group(1).lower()
            text = text[vis_match.end() :].strip()

        cw_match = CW_PREFIX_RE.match(text)
        if cw_match:
            spoiler = cw_match.group(1).strip()
            text = cw_match.group(2).strip()

        return text, visibility, spoiler

    async def _extract_and_upload_media(
        self, account: AccountRecord, messages: List[Message]
    ) -> List[str]:
        media_ids: List[str] = []
        for msg in messages[:4]:
            file_id: Optional[str] = None
            filename = "upload.bin"
            content_type = "application/octet-stream"

            if msg.photo:
                photo = msg.photo[-1]
                file_id = photo.file_id
                filename = f"{photo.file_unique_id}.jpg"
                content_type = "image/jpeg"
            elif msg.video:
                file_id = msg.video.file_id
                filename = msg.video.file_name or f"{msg.video.file_unique_id}.mp4"
                content_type = msg.video.mime_type or "video/mp4"
            elif msg.animation:
                file_id = msg.animation.file_id
                filename = msg.animation.file_name or f"{msg.animation.file_unique_id}.mp4"
                content_type = msg.animation.mime_type or "video/mp4"
            elif msg.audio:
                file_id = msg.audio.file_id
                filename = msg.audio.file_name or f"{msg.audio.file_unique_id}.mp3"
                content_type = msg.audio.mime_type or "audio/mpeg"
            elif msg.document:
                file_id = msg.document.file_id
                filename = msg.document.file_name or f"{msg.document.file_unique_id}.bin"
                content_type = (
                    msg.document.mime_type
                    or mimetypes.guess_type(filename)[0]
                    or "application/octet-stream"
                )

            if not file_id:
                continue

            tg_file = await self.bot.get_file(file_id)
            raw_bytes = bytes(await tg_file.download_as_bytearray())
            uploaded = await self._client_for(account).upload_media(
                account.instance_url,
                account.access_token,
                data=raw_bytes,
                filename=filename,
                content_type=content_type,
            )
            media_id = str(uploaded.get("id") or "")
            if media_id:
                media_ids.append(media_id)

        return media_ids

    async def _publish_status_from_messages(
        self,
        *,
        user_id: int,
        chat_id: int,
        messages: List[Message],
        reply_link: Optional[MessageLinkRecord],
        override_text: Optional[str] = None,
        override_spoiler: Optional[str] = None,
    ) -> None:
        first_msg = messages[0]

        if reply_link is not None:
            account = await self.db.get_account_by_id(reply_link.account_row_id)
            if account is None or account.telegram_user_id != user_id:
                await first_msg.reply_text("❌ 对应的 Mastodon 账号不存在或无权限操作。")
                return
        else:
            account = await self.db.get_active_account(user_id)
            if account is None:
                await first_msg.reply_text(
                    "你尚未绑定 Mastodon 账号，请先使用 /login 绑定。"
                )
                return

        user_settings = await self.db.ensure_user(user_id, chat_id)
        raw_text = override_text
        if raw_text is None:
            for m in messages:
                candidate = (m.text or m.caption or "").strip()
                if candidate:
                    raw_text = candidate
                    break
            raw_text = raw_text or ""

        default_vis = user_settings.default_visibility
        if reply_link is not None:
            # Preserve direct/private visibility when replying to restricted statuses
            if reply_link.visibility == "direct":
                default_vis = "direct"
            elif reply_link.visibility == "private" and default_vis in ("public", "unlisted"):
                default_vis = "private"
            elif default_vis == "public":
                default_vis = "unlisted"

        body, visibility, parsed_spoiler = self._parse_text_modifiers(raw_text, default_vis)
        spoiler = override_spoiler if override_spoiler is not None else parsed_spoiler

        # Ensure replying mentions the target author (unless replying to self)
        in_reply_to_id: Optional[str] = None
        reply_to_acct: Optional[str] = None
        if reply_link is not None and reply_link.status_id:
            in_reply_to_id = reply_link.status_id
            reply_to_acct = reply_link.author_acct
            if reply_to_acct and reply_to_acct.lower() != account.acct.lower():
                mention_tag = f"@{reply_to_acct}"
                if mention_tag.lower() not in body.lower():
                    body = f"{mention_tag} {body}".strip()

        try:
            media_ids = await self._extract_and_upload_media(account, messages)
        except Exception as exc:
            logger.exception("Failed to upload media to Mastodon")
            await first_msg.reply_text(f"❌ 媒体上传失败：{exc}")
            return

        if not body and not media_ids:
            await first_msg.reply_text("⚠️ 嘟文内容和附件不能同时为空。")
            return

        try:
            posted = await self._client_for(account).create_status(
                account.instance_url,
                account.access_token,
                status=body,
                in_reply_to_id=in_reply_to_id,
                visibility=visibility,
                spoiler_text=spoiler,
                media_ids=media_ids or None,
            )
        except MastodonAPIError as exc:
            await first_msg.reply_text(f"❌ 发布失败 ({exc.status})：{exc.message}")
            return
        except Exception as exc:
            logger.exception("Failed to create Mastodon status")
            await first_msg.reply_text(f"❌ 发布失败：{exc}")
            return

        status_id = str(posted.get("id") or "")
        status_url = str(posted.get("url") or "") or None
        link = await self.db.save_message_link(
            chat_id=chat_id,
            telegram_message_id=None,
            account_row_id=account.id,
            status_id=status_id,
            status_url=status_url,
            author_acct=account.acct,
            visibility=str(posted.get("visibility") or visibility),
            favourited=bool(posted.get("favourited", False)),
            reblogged=bool(posted.get("reblogged", False)),
            bookmarked=bool(posted.get("bookmarked", False)),
            is_own_status=True,
            notification_type=None,
        )

        text = format_posted_status_message(
            account,
            posted,
            is_reply=reply_link is not None,
            reply_to_acct=reply_to_acct,
        )
        keyboard = build_status_keyboard(link)
        try:
            sent = await first_msg.reply_text(
                text,
                parse_mode=ParseMode.HTML,
                reply_markup=keyboard,
                disable_web_page_preview=True,
            )
            await self.db.bind_message_link_telegram_id(link.id, sent.message_id)
        except Exception:
            await self.db.delete_message_link(link.id)
            raise

    # ---------- Inline Callback Handlers ----------

    async def on_callback(self, update: Update, context: ContextTypes.DEFAULT_TYPE) -> None:
        if not await self._check_access(update):
            return
        query = update.callback_query
        user = update.effective_user
        assert query is not None and user is not None
        data = query.data or ""

        if data.startswith("act:"):
            await self._handle_action_callback(query, user.id, data)
        elif data.startswith("acc:"):
            await self._handle_account_callback(query, user.id, data)
        elif data.startswith("vis:"):
            await self._handle_visibility_callback(query, user.id, data)
        elif data.startswith("ntf:"):
            await self._handle_notify_callback(query, user.id, data)
        elif data.startswith("cfg:"):
            await self._handle_config_callback(query, user.id, data)
        elif data.startswith("tl:"):
            await self._handle_timeline_callback(query, user.id, data)
        elif data.startswith("miauth:"):
            await self._handle_miauth_callback(query, user.id, data)
        else:
            await query.answer("未知操作")

    async def _handle_action_callback(
        self, query: Any, user_id: int, data: str
    ) -> None:
        parts = data.split(":")
        if len(parts) != 3:
            await query.answer("无效操作参数", show_alert=True)
            return
        action = parts[1]
        try:
            link_id = int(parts[2])
        except ValueError:
            await query.answer("无效消息 ID", show_alert=True)
            return

        link = await self.db.get_message_link_by_id(link_id)
        if link is None:
            await query.answer("该消息记录已过期", show_alert=True)
            return

        account = await self.db.get_account_by_id(link.account_row_id)
        if account is None or account.telegram_user_id != user_id:
            await query.answer("无权限操作此账号", show_alert=True)
            return

        if action == "rep":
            if not link.status_id:
                await query.answer("该消息无法回复", show_alert=True)
                return
            chat_id = query.message.chat_id if query.message else link.chat_id
            self._pending_replies[(chat_id, user_id)] = (
                link.id,
                time.monotonic() + self.PENDING_REPLY_TTL_SECONDS,
            )
            await query.answer("请直接发送你的回复内容")
            target_label = f"@{link.author_acct}" if link.author_acct else "该嘟文"
            prompt_msg = await self.bot.send_message(
                chat_id=chat_id,
                text=(
                    f"💬 正在回复 <b>{html.escape(target_label)}</b>（账号：{html.escape(account.full_handle)}）\n"
                    f"请直接发送文字或图片完成回复，发送 /cancel 取消。"
                ),
                parse_mode=ParseMode.HTML,
                reply_to_message_id=query.message.message_id if query.message else None,
                reply_markup=ForceReply(
                    selective=True, input_field_placeholder=f"回复 {target_label}..."
                ),
            )
            # Also bind the prompt message itself so native quote-reply on it works seamlessly
            await self.db.save_message_link(
                chat_id=chat_id,
                telegram_message_id=prompt_msg.message_id,
                account_row_id=account.id,
                status_id=link.status_id,
                status_url=link.status_url,
                author_acct=link.author_acct,
                visibility=link.visibility,
                is_own_status=link.is_own_status,
            )
            return

        if action == "del":
            if not link.is_own_status or not link.status_id:
                await query.answer("仅可删除自己发布的嘟文", show_alert=True)
                return
            await query.answer("请确认是否删除")
            await query.edit_message_reply_markup(
                reply_markup=build_status_keyboard(link, confirm_delete=True)
            )
            return

        if action == "delno":
            await query.answer("已取消删除")
            await query.edit_message_reply_markup(reply_markup=build_status_keyboard(link))
            return

        if action == "delok":
            if not link.is_own_status or not link.status_id:
                await query.answer("仅可删除自己发布的嘟文", show_alert=True)
                return
            try:
                await self._client_for(account).delete_status(
                    account.instance_url, account.access_token, link.status_id
                )
            except MastodonAPIError as exc:
                await query.answer(f"删除失败: {exc.message}", show_alert=True)
                return
            await self.db.delete_message_link(link.id)
            await query.answer("已删除嘟文")
            try:
                await query.edit_message_reply_markup(reply_markup=None)
            except BadRequest:
                pass
            return

        client = self._client_for(account)
        try:
            if action == "fav" and link.status_id:
                if link.favourited:
                    res = await client.unfavourite(
                        account.instance_url, account.access_token, link.status_id
                    )
                    toast = "已取消点赞"
                else:
                    res = await client.favourite(
                        account.instance_url, account.access_token, link.status_id
                    )
                    toast = "❤️ 点赞成功"
                updated = await self.db.update_message_link_flags(
                    link.id,
                    favourited=bool(res.get("favourited", not link.favourited)),
                    reblogged=res.get("reblogged") if "reblogged" in res else None,
                    bookmarked=res.get("bookmarked") if "bookmarked" in res else None,
                )

            elif action == "reb" and link.status_id:
                if link.reblogged:
                    res = await client.unreblog(
                        account.instance_url, account.access_token, link.status_id
                    )
                    toast = "已取消转嘟"
                else:
                    res = await client.reblog(
                        account.instance_url, account.access_token, link.status_id
                    )
                    toast = "🔁 转嘟成功"
                inner = res.get("reblog") if isinstance(res.get("reblog"), dict) else res
                updated = await self.db.update_message_link_flags(
                    link.id,
                    reblogged=bool(inner.get("reblogged", not link.reblogged)),
                )

            elif action == "bmk" and link.status_id:
                if link.bookmarked:
                    res = await client.unbookmark(
                        account.instance_url, account.access_token, link.status_id
                    )
                    toast = "已取消收藏"
                else:
                    res = await client.bookmark(
                        account.instance_url, account.access_token, link.status_id
                    )
                    toast = "🔖 收藏成功"
                updated = await self.db.update_message_link_flags(
                    link.id,
                    bookmarked=bool(res.get("bookmarked", not link.bookmarked)),
                )

            elif action == "flw" and link.remote_account_id:
                if link.following:
                    res = await client.unfollow_account(
                        account.instance_url, account.access_token, link.remote_account_id
                    )
                    toast = "已取消关注"
                else:
                    res = await client.follow_account(
                        account.instance_url, account.access_token, link.remote_account_id
                    )
                    toast = "✅ 已发送关注"
                updated = await self.db.update_message_link_flags(
                    link.id,
                    following=bool(res.get("following", not link.following)),
                )

            elif action in ("facc", "frej") and link.remote_account_id:
                if action == "facc":
                    await client.accept_follow_request(
                        account.instance_url, account.access_token, link.remote_account_id
                    )
                    toast = "✅ 已同意关注请求"
                else:
                    await client.reject_follow_request(
                        account.instance_url, account.access_token, link.remote_account_id
                    )
                    toast = "已拒绝关注请求"
                await query.answer(toast)
                done_markup = (
                    InlineKeyboardMarkup(
                        [[InlineKeyboardButton("🔗 查看主页", url=link.status_url)]]
                    )
                    if link.status_url
                    else None
                )
                try:
                    await query.edit_message_reply_markup(reply_markup=done_markup)
                except BadRequest:
                    pass
                return

            else:
                await query.answer("不支持此操作", show_alert=True)
                return

        except MastodonAPIError as exc:
            await query.answer(f"操作失败 ({exc.status}): {exc.message[:120]}", show_alert=True)
            return
        except Exception as exc:
            logger.exception("Action callback %s failed", action)
            await query.answer(f"操作失败: {str(exc)[:120]}", show_alert=True)
            return

        await query.answer(toast)
        if updated is not None:
            try:
                await query.edit_message_reply_markup(
                    reply_markup=build_status_keyboard(updated)
                )
            except BadRequest:
                pass

    async def _handle_account_callback(
        self, query: Any, user_id: int, data: str
    ) -> None:
        parts = data.split(":")
        if len(parts) != 3:
            await query.answer("无效参数")
            return
        sub, acc_id_str = parts[1], parts[2]
        try:
            acc_id = int(acc_id_str)
        except ValueError:
            await query.answer("无效账号 ID")
            return

        acc = await self.db.get_account_by_id(acc_id)
        if acc is None or acc.telegram_user_id != user_id:
            await query.answer("账号不存在或无权限", show_alert=True)
            return

        if sub == "switch":
            await self.db.set_active_account(user_id, acc.id)
            await query.answer(f"已切换到 {acc.full_handle}")
        elif sub == "toggle":
            new_enabled = not acc.streaming_enabled
            await self.db.set_account_streaming(acc.id, new_enabled)
            if self.stream_manager:
                if new_enabled:
                    refreshed = await self.db.get_account_by_id(acc.id)
                    if refreshed:
                        self.stream_manager.start_account(refreshed)
                else:
                    await self.stream_manager.stop_account(acc.id)
            await query.answer("已恢复实时推送" if new_enabled else "已暂停实时推送")
        elif sub == "remove":
            if self.stream_manager:
                await self.stream_manager.stop_account(acc.id)
            await self.db.delete_account(user_id, acc.id)
            await query.answer(f"已解绑 {acc.full_handle}")
        else:
            await query.answer("未知操作")
            return

        accounts = await self.db.list_user_accounts(user_id)
        if not accounts:
            await query.edit_message_text("所有账号已解绑。可使用 /login 重新绑定。")
            return
        user_settings = await self.db.get_user(user_id)
        active_id = user_settings.active_account_id if user_settings else None
        statuses = {
            a.id: (self.stream_manager.get_status(a.id) if self.stream_manager else "n/a")
            for a in accounts
        }
        try:
            await query.edit_message_reply_markup(
                reply_markup=build_accounts_keyboard(accounts, active_id, statuses)
            )
        except BadRequest:
            pass

    async def _handle_visibility_callback(
        self, query: Any, user_id: int, data: str
    ) -> None:
        vis = data.split(":", 1)[1]
        if vis not in VALID_VISIBILITIES:
            await query.answer("无效可见性")
            return
        await self.db.set_user_visibility(user_id, vis)
        await query.answer(f"已设置为 {VISIBILITY_LABELS[vis]}")
        try:
            await query.edit_message_text(
                f"当前默认发嘟可见性：<b>{VISIBILITY_LABELS[vis]}</b>\n请选择新的默认可见性：",
                parse_mode=ParseMode.HTML,
                reply_markup=build_visibility_keyboard(vis),
            )
        except BadRequest:
            pass

    async def _handle_notify_callback(
        self, query: Any, user_id: int, data: str
    ) -> None:
        ntype = data.split(":", 1)[1]
        user_settings = await self.db.get_user(user_id)
        if user_settings is None:
            await query.answer("请先发送 /start 初始化")
            return
        current = set(user_settings.notify_types)
        if ntype in current:
            current.remove(ntype)
            toast = f"已关闭 {ntype} 通知"
        else:
            current.add(ntype)
            toast = f"已开启 {ntype} 通知"
        updated_list = await self.db.set_user_notify_types(user_id, current)
        await query.answer(toast)
        try:
            await query.edit_message_reply_markup(
                reply_markup=build_notify_settings_keyboard(updated_list)
            )
        except BadRequest:
            pass

    async def _handle_config_callback(
        self, query: Any, user_id: int, data: str
    ) -> None:
        action = data.split(":", 1)[1]
        user_settings = await self.db.get_user(user_id)
        if user_settings is None:
            await query.answer("请先发送 /start")
            return

        if action == "toggle_direct":
            new_val = not user_settings.direct_post_enabled
            await self.db.set_user_direct_post(user_id, new_val)
            await query.answer("已开启私聊直发" if new_val else "已关闭私聊直发")
            try:
                await query.edit_message_text(
                    self._render_settings_text(user_settings.default_visibility, new_val),
                    parse_mode=ParseMode.HTML,
                    reply_markup=self._build_settings_keyboard(new_val),
                )
            except BadRequest:
                pass
        elif action == "open_vis":
            await query.answer()
            await query.edit_message_text(
                f"当前默认发嘟可见性：<b>{VISIBILITY_LABELS[user_settings.default_visibility]}</b>\n请选择新的默认可见性：",
                parse_mode=ParseMode.HTML,
                reply_markup=build_visibility_keyboard(user_settings.default_visibility),
            )
        elif action == "open_ntf":
            await query.answer()
            await query.edit_message_text(
                "🔔 <b>实时通知过滤设置</b>\n点击下方按钮开启或关闭对应类型的通知推送：",
                parse_mode=ParseMode.HTML,
                reply_markup=build_notify_settings_keyboard(user_settings.notify_types),
            )

    async def _handle_timeline_callback(
        self, query: Any, user_id: int, data: str
    ) -> None:
        parts = data.split(":")
        if len(parts) < 4:
            await query.answer("无效分页参数", show_alert=True)
            return

        action = parts[1]
        try:
            account_id = int(parts[2])
        except ValueError:
            await query.answer("无效账号 ID", show_alert=True)
            return

        account = await self.db.get_account_by_id(account_id)
        if account is None or account.telegram_user_id != user_id:
            await query.answer("账号不存在或无权限", show_alert=True)
            return

        chat_id = query.message.chat_id if query.message else account.chat_id

        if action == "more" and len(parts) == 5:
            max_id = parts[3]
            try:
                limit = max(1, min(15, int(parts[4])))
            except ValueError:
                limit = 5
            await query.answer("正在加载更早的嘟文...")
            try:
                await query.edit_message_reply_markup(reply_markup=None)
            except BadRequest:
                pass
            await self._deliver_home_timeline_page(
                account=account,
                chat_id=chat_id,
                limit=limit,
                max_id=max_id,
            )
            return

        if action == "refresh" and len(parts) == 4:
            try:
                limit = max(1, min(15, int(parts[3])))
            except ValueError:
                limit = 5
            await query.answer("正在刷新首页时间线...")
            try:
                await query.edit_message_reply_markup(reply_markup=None)
            except BadRequest:
                pass
            await self._deliver_home_timeline_page(
                account=account,
                chat_id=chat_id,
                limit=limit,
                max_id=None,
            )
            return

        await query.answer("未知时间线操作", show_alert=True)

    async def _handle_miauth_callback(
        self, query: Any, user_id: int, data: str
    ) -> None:
        session_id = data.split(":", 1)[1].strip()
        pending = self._pending_miauth.get(session_id)
        if pending is None:
            await query.answer("该授权会话已过期，请重新运行 /login", show_alert=True)
            return
        if pending.user_id != user_id:
            await query.answer("仅发起授权的用户可确认绑定", show_alert=True)
            return

        try:
            checked = await self.misskey.check_miauth(pending.instance_url, session_id)
            account = await self._bind_account_with_token(
                telegram_user_id=user_id,
                chat_id=pending.chat_id,
                instance_url=pending.instance_url,
                access_token=str(checked["token"]),
                platform="misskey",
            )
        except MastodonAPIError as exc:
            await query.answer(exc.message[:180], show_alert=True)
            return
        except Exception as exc:
            logger.exception("MiAuth check failed on %s", pending.instance_url)
            await query.answer(f"验证失败: {str(exc)[:140]}", show_alert=True)
            return

        self._pending_miauth.pop(session_id, None)
        await query.answer("✅ 授权并绑定成功！")
        try:
            await query.edit_message_text(
                f"✅ <b>{html.escape(pending.software)}</b> 账号绑定成功：<b>{html.escape(account.full_handle)}</b>\n"
                f"实时通知流已自动启动，已设为当前默认账号。",
                parse_mode=ParseMode.HTML,
            )
        except BadRequest:
            pass

    # ---------- Real-Time Notification Delivery ----------

    async def deliver_notification(
        self, account: AccountRecord, notification: Dict[str, Any]
    ) -> None:
        user_accounts = await self.db.list_user_accounts(account.telegram_user_id)
        show_badge = len(user_accounts) > 1

        notif_type = str(notification.get("type") or "")
        actor = notification.get("account") or {}
        status = notification.get("status")
        has_status = isinstance(status, dict) and bool(status.get("id"))

        status_id = str(status["id"]) if has_status else None
        raw_status_url = (
            str(status.get("url") or status.get("uri") or "")
            if has_status
            else str(actor.get("url") or "")
        ).strip()
        status_url = (
            raw_status_url if raw_status_url.startswith(("http://", "https://")) else None
        )
        status_author = (status.get("account") or {}) if has_status else actor
        author_acct = str(status_author.get("acct") or status_author.get("username") or "") or None
        is_own_status = (
            has_status
            and str(status_author.get("id") or "") == account.mastodon_account_id
        )

        # Reserve link record first so keyboard has final link.id in a single Telegram API call
        link = await self.db.save_message_link(
            chat_id=account.chat_id,
            telegram_message_id=None,
            account_row_id=account.id,
            status_id=status_id,
            status_url=status_url,
            author_acct=author_acct,
            visibility=str(status.get("visibility") or "public") if has_status else "public",
            favourited=bool(status.get("favourited", False)) if has_status else False,
            reblogged=bool(status.get("reblogged", False)) if has_status else False,
            bookmarked=bool(status.get("bookmarked", False)) if has_status else False,
            is_own_status=is_own_status,
            notification_type=notif_type,
            remote_account_id=str(actor.get("id") or "") or None,
            remote_account_acct=str(actor.get("acct") or "") or None,
            following=False,
        )

        keyboard = build_status_keyboard(link)
        attachments = (status.get("media_attachments") or []) if has_status else []
        image_urls = [
            str(item.get("preview_url") or item.get("url") or "")
            for item in attachments
            if item.get("type") == "image" and (item.get("preview_url") or item.get("url"))
        ]
        spoiler_present = bool((status.get("spoiler_text") or "").strip()) if has_status else False
        sensitive_media = bool(status.get("sensitive", False)) if has_status else False

        sent_message: Optional[Message] = None
        try:
            # Single non-sensitive image with short caption -> sendPhoto with inline keyboard directly
            if len(image_urls) == 1 and not spoiler_present and not sensitive_media:
                caption = format_notification_message(
                    account,
                    notification,
                    show_account_badge=show_badge,
                    include_media_links=False,
                    max_length=950,
                )
                if len(caption) <= 1024:
                    try:
                        sent_message = await self.bot.send_photo(
                            chat_id=account.chat_id,
                            photo=image_urls[0],
                            caption=caption,
                            parse_mode=ParseMode.HTML,
                            reply_markup=keyboard,
                        )
                    except TelegramError as exc:
                        logger.debug("send_photo failed, falling back to text: %s", exc)

            # Multiple non-sensitive images -> best-effort album followed by interactive notification card
            if sent_message is None and len(image_urls) > 1 and not spoiler_present and not sensitive_media:
                try:
                    album = [InputMediaPhoto(media=u) for u in image_urls[:4]]
                    await self.bot.send_media_group(chat_id=account.chat_id, media=album)
                except TelegramError as exc:
                    logger.debug("send_media_group failed, continuing with text card: %s", exc)

            if sent_message is None:
                text = format_notification_message(
                    account,
                    notification,
                    show_account_badge=show_badge,
                    include_media_links=True,
                )
                sent_message = await self.bot.send_message(
                    chat_id=account.chat_id,
                    text=text,
                    parse_mode=ParseMode.HTML,
                    reply_markup=keyboard,
                    disable_web_page_preview=True,
                )

            await self.db.bind_message_link_telegram_id(link.id, sent_message.message_id)
        except Exception:
            await self.db.delete_message_link(link.id)
            raise

    async def deliver_auth_error(self, account: AccountRecord, reason: str) -> None:
        await self.bot.send_message(
            chat_id=account.chat_id,
            text=(
                f"⚠️ <b>Mastodon 账号鉴权已失效</b>\n\n"
                f"账号：<b>{html.escape(account.full_handle)}</b>\n"
                f"原因：<code>{html.escape(reason)}</code>\n\n"
                f"已自动暂停该账号的实时通知流，请使用 /login 重新授权绑定。"
            ),
            parse_mode=ParseMode.HTML,
        )

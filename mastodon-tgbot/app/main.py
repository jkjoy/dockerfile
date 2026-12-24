from __future__ import annotations

import logging
import sys
from typing import List

from telegram import BotCommand, Update
from telegram.ext import Application, ApplicationBuilder

from app.bot_handlers import BotController
from app.config import Settings
from app.db import Database
from app.mastodon_client import MastodonClient
from app.misskey_client import MisskeyClient
from app.stream_manager import StreamManager

logger = logging.getLogger(__name__)

BOT_COMMANDS: List[BotCommand] = [
    BotCommand("start", "查看帮助与功能介绍"),
    BotCommand("login", "OAuth 授权绑定 Mastodon 账号"),
    BotCommand("login_token", "使用 Access Token 快速绑定"),
    BotCommand("accounts", "管理与切换已绑定的账号"),
    BotCommand("home", "查看/拉取首页时间线"),
    BotCommand("post", "发布新嘟文"),
    BotCommand("cw", "发布带内容警告 (CW) 的嘟文"),
    BotCommand("visibility", "设置默认发嘟可见性"),
    BotCommand("notify", "配置实时通知推送类型"),
    BotCommand("settings", "偏好设置与私聊直发开关"),
    BotCommand("status", "查看实时通知流连接状态"),
    BotCommand("cancel", "取消当前输入操作"),
]


def configure_logging(level_name: str) -> None:
    level = getattr(logging, level_name.upper(), logging.INFO)
    logging.basicConfig(
        level=level,
        format="%(asctime)s [%(levelname)s] %(name)s: %(message)s",
        stream=sys.stdout,
    )
    # Reduce noisy third-party INFO logs
    logging.getLogger("httpx").setLevel(logging.WARNING)
    logging.getLogger("httpcore").setLevel(logging.WARNING)


def build_application(settings: Settings) -> Application:
    db = Database(
        settings.database_path,
        encryption_key=settings.encryption_key,
        default_visibility=settings.default_visibility,
    )
    mastodon = MastodonClient(
        proxy_url=settings.mastodon_proxy_url,
        timeout_seconds=settings.http_timeout_seconds,
    )

    builder = (
        ApplicationBuilder()
        .token(settings.telegram_bot_token)
        .connect_timeout(float(settings.http_timeout_seconds))
        .read_timeout(float(settings.http_timeout_seconds))
        .write_timeout(float(settings.http_timeout_seconds))
    )
    if settings.telegram_proxy_url:
        builder = builder.proxy(settings.telegram_proxy_url).get_updates_proxy(
            settings.telegram_proxy_url
        )
        logger.info("Telegram bot configured with proxy")

    state: dict[str, object] = {}

    async def post_init(app: Application) -> None:
        await db.init()
        await mastodon.start()

        misskey = MisskeyClient(mastodon)

        controller = BotController(
            settings=settings,
            db=db,
            mastodon=mastodon,
            misskey=misskey,
            bot=app.bot,
        )
        stream_manager = StreamManager(
            db=db,
            mastodon=mastodon,
            misskey=misskey,
            on_notification=controller.deliver_notification,
            on_auth_error=controller.deliver_auth_error,
            poll_interval_seconds=settings.poll_interval_seconds,
            heartbeat_seconds=settings.stream_heartbeat_seconds,
        )
        controller.attach_stream_manager(stream_manager)
        controller.register_handlers(app)

        state["controller"] = controller
        state["stream_manager"] = stream_manager

        try:
            await app.bot.set_my_commands(BOT_COMMANDS)
        except Exception as exc:
            logger.warning("Failed to set Telegram bot commands menu: %s", exc)

        await stream_manager.start_all()
        logger.info("Mastodon Telegram Bot started successfully")

    async def post_shutdown(app: Application) -> None:
        logger.info("Shutting down Mastodon Telegram Bot...")
        stream_manager = state.get("stream_manager")
        if isinstance(stream_manager, StreamManager):
            await stream_manager.stop_all()
        await mastodon.close()
        await db.close()
        logger.info("Shutdown complete")

    return builder.post_init(post_init).post_shutdown(post_shutdown).build()


def main() -> None:
    settings = Settings.from_env()
    configure_logging(settings.log_level)
    app = build_application(settings)
    app.run_polling(allowed_updates=Update.ALL_TYPES, drop_pending_updates=False)


if __name__ == "__main__":
    main()

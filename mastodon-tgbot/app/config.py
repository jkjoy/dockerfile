from __future__ import annotations

import os
from dataclasses import dataclass, field
from pathlib import Path
from typing import Set

from dotenv import load_dotenv

VALID_VISIBILITIES = ("public", "unlisted", "private", "direct")
DEFAULT_NOTIFY_TYPES = (
    "mention",
    "reblog",
    "favourite",
    "follow",
    "follow_request",
    "poll",
    "status",
    "update",
    "quote",
    "pleroma:emoji_reaction",
)


def _parse_int_set(raw: str) -> Set[int]:
    result: Set[int] = set()
    for part in raw.split(","):
        item = part.strip()
        if not item:
            continue
        try:
            result.add(int(item))
        except ValueError as exc:
            raise ValueError(f"Invalid Telegram user ID in ALLOWED_TELEGRAM_USERS: {item!r}") from exc
    return result


def _clean_optional(raw: str | None) -> str | None:
    if raw is None:
        return None
    val = raw.strip()
    return val if val else None


@dataclass(frozen=True)
class Settings:
    telegram_bot_token: str
    allowed_telegram_users: Set[int] = field(default_factory=set)
    database_path: Path = Path("data/bot.db")
    encryption_key: str | None = None
    app_name: str = "Mastodon Telegram Bot"
    app_website: str = "https://github.com/example/mastodon-tgbot"
    telegram_proxy_url: str | None = None
    mastodon_proxy_url: str | None = None
    poll_interval_seconds: int = 30
    stream_heartbeat_seconds: int = 30
    http_timeout_seconds: int = 30
    default_visibility: str = "public"
    log_level: str = "INFO"

    def is_user_allowed(self, telegram_user_id: int) -> bool:
        if not self.allowed_telegram_users:
            return True
        return telegram_user_id in self.allowed_telegram_users

    @classmethod
    def from_env(cls, env_file: str | Path | None = None) -> "Settings":
        if env_file is not None:
            load_dotenv(env_file, override=False)
        else:
            load_dotenv(override=False)

        token = os.getenv("TELEGRAM_BOT_TOKEN", "").strip()
        if not token:
            raise ValueError("TELEGRAM_BOT_TOKEN is required")

        global_proxy = _clean_optional(os.getenv("PROXY_URL"))
        tg_proxy = _clean_optional(os.getenv("TELEGRAM_PROXY_URL")) or global_proxy
        masto_proxy = _clean_optional(os.getenv("MASTODON_PROXY_URL")) or global_proxy

        default_vis = os.getenv("DEFAULT_VISIBILITY", "public").strip().lower()
        if default_vis not in VALID_VISIBILITIES:
            default_vis = "public"

        return cls(
            telegram_bot_token=token,
            allowed_telegram_users=_parse_int_set(os.getenv("ALLOWED_TELEGRAM_USERS", "")),
            database_path=Path(os.getenv("DATABASE_PATH", "data/bot.db").strip() or "data/bot.db"),
            encryption_key=_clean_optional(os.getenv("ENCRYPTION_KEY")),
            app_name=os.getenv("APP_NAME", "Mastodon Telegram Bot").strip() or "Mastodon Telegram Bot",
            app_website=os.getenv("APP_WEBSITE", "https://github.com/example/mastodon-tgbot").strip()
            or "https://github.com/example/mastodon-tgbot",
            telegram_proxy_url=tg_proxy,
            mastodon_proxy_url=masto_proxy,
            poll_interval_seconds=max(5, int(os.getenv("POLL_INTERVAL_SECONDS", "30"))),
            stream_heartbeat_seconds=max(10, int(os.getenv("STREAM_HEARTBEAT_SECONDS", "30"))),
            http_timeout_seconds=max(5, int(os.getenv("HTTP_TIMEOUT_SECONDS", "30"))),
            default_visibility=default_vis,
            log_level=os.getenv("LOG_LEVEL", "INFO").strip().upper() or "INFO",
        )

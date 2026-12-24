from __future__ import annotations

import asyncio
import json
import logging
import time
from typing import Any, Awaitable, Callable, Dict, Optional

import aiohttp

from app.db import AccountRecord, Database
from app.mastodon_client import MastodonAPIError, MastodonClient
from app.misskey_client import MisskeyClient, normalize_misskey_notification

logger = logging.getLogger(__name__)

NotificationCallback = Callable[[AccountRecord, Dict[str, Any]], Awaitable[None]]
AuthErrorCallback = Callable[[AccountRecord, str], Awaitable[None]]


class StreamManager:
    """Manages real-time WebSocket notification streams for all bound Mastodon accounts."""

    BACKOFF_STEPS = (2, 5, 10, 20, 30, 60)

    def __init__(
        self,
        *,
        db: Database,
        mastodon: MastodonClient,
        on_notification: NotificationCallback,
        on_auth_error: Optional[AuthErrorCallback] = None,
        misskey: Optional[MisskeyClient] = None,
        poll_interval_seconds: int = 30,
        heartbeat_seconds: int = 30,
    ) -> None:
        self.db = db
        self.mastodon = mastodon
        self.misskey = misskey or MisskeyClient(mastodon)
        self.on_notification = on_notification
        self.on_auth_error = on_auth_error
        self.poll_interval_seconds = poll_interval_seconds
        self.heartbeat_seconds = heartbeat_seconds
        self._tasks: Dict[int, asyncio.Task[None]] = {}
        self._stream_status: Dict[int, str] = {}
        self._server_software: Dict[int, str] = {}

    def get_status(self, account_row_id: int) -> str:
        task = self._tasks.get(account_row_id)
        if task is None or task.done():
            return self._stream_status.get(account_row_id, "stopped")
        return self._stream_status.get(account_row_id, "running")

    def get_software(self, account_row_id: int) -> str:
        return self._server_software.get(account_row_id, "unknown")

    async def start_all(self) -> None:
        accounts = await self.db.list_all_streaming_accounts()
        for account in accounts:
            self.start_account(account)
        logger.info("Started notification streams for %d account(s)", len(accounts))

    def start_account(self, account: AccountRecord) -> None:
        existing = self._tasks.get(account.id)
        if existing and not existing.done():
            existing.cancel()
        self._stream_status[account.id] = "connecting"
        task = asyncio.create_task(
            self._run_account_loop(account.id),
            name=f"masto-stream-{account.id}",
        )
        self._tasks[account.id] = task

    async def stop_account(self, account_row_id: int) -> None:
        task = self._tasks.pop(account_row_id, None)
        self._stream_status[account_row_id] = "stopped"
        if task and not task.done():
            task.cancel()
            try:
                await task
            except asyncio.CancelledError:
                pass

    async def stop_all(self) -> None:
        ids = list(self._tasks.keys())
        for account_id in ids:
            await self.stop_account(account_id)

    async def _dispatch_notification(
        self, account: AccountRecord, notification: Dict[str, Any]
    ) -> None:
        notif_id = str(notification.get("id", "")).strip()
        if not notif_id:
            return

        is_new = await self.db.mark_notification_delivered(account.id, notif_id)
        if not is_new:
            return

        await self.db.update_last_notification_id(account.id, notif_id)
        account.last_notification_id = notif_id

        user = await self.db.get_user(account.telegram_user_id)
        notif_type = str(notification.get("type", ""))
        if user and notif_type and notif_type not in user.notify_types:
            logger.debug(
                "Filtered notification %s (%s) for account %s",
                notif_id,
                notif_type,
                account.full_handle,
            )
            return

        try:
            await self.on_notification(account, notification)
        except Exception:
            logger.exception(
                "Failed to deliver notification %s for %s to Telegram",
                notif_id,
                account.full_handle,
            )

    async def catch_up_notifications(self, account: AccountRecord) -> None:
        """Fetch missed notifications since last_notification_id via REST API."""
        client = self.misskey if account.platform == "misskey" else self.mastodon
        notifications = await client.get_notifications(
            account.instance_url,
            account.access_token,
            since_id=account.last_notification_id,
            limit=30,
        )
        if not notifications:
            return

        # If this is the very first sync without a baseline ID, record the newest ID
        # without flooding the user with historical notifications.
        if account.last_notification_id is None:
            newest_id = str(notifications[0].get("id", "")).strip()
            if newest_id:
                await self.db.mark_notification_delivered(account.id, newest_id)
                await self.db.update_last_notification_id(account.id, newest_id)
                account.last_notification_id = newest_id
            return

        # Mastodon returns newest-first; dispatch oldest-first so timeline order is preserved.
        for notif in reversed(notifications):
            await self._dispatch_notification(account, notif)

    async def _run_account_loop(self, account_row_id: int) -> None:
        attempt = 0
        initialized_profile = False
        preferred_stream = "user:notification"
        use_query_token = False
        polling_only = False
        streaming_base: Optional[str] = None

        while True:
            account = await self.db.get_account_by_id(account_row_id)
            if account is None or not account.streaming_enabled:
                self._stream_status[account_row_id] = "stopped"
                return

            if account.platform == "misskey":
                await self._run_misskey_loop(account_row_id)
                return

            try:
                # Catch up any missed notifications on start, reconnect, or polling tick
                await self.catch_up_notifications(account)

                if polling_only:
                    self._stream_status[account_row_id] = f"polling ({self.poll_interval_seconds}s)"
                    attempt = 0
                    await asyncio.sleep(self.poll_interval_seconds)
                    continue

                if not initialized_profile or streaming_base is None:
                    info = await self.mastodon.get_instance_info(
                        account.instance_url, account.access_token
                    )
                    software = str(info.get("software") or "unknown")
                    streaming_base = str(info.get("streaming_url") or "")
                    self._server_software[account_row_id] = software

                    if software in ("hollo", "snac"):
                        # Hollo / snac expose Mastodon REST API without full WS streaming
                        polling_only = True
                        initialized_profile = True
                        self._stream_status[account_row_id] = f"polling ({self.poll_interval_seconds}s)"
                        logger.info(
                            "Detected '%s' for %s; using REST polling mode (%ds)",
                            software,
                            account.full_handle,
                            self.poll_interval_seconds,
                        )
                        await asyncio.sleep(self.poll_interval_seconds)
                        continue
                    elif software == "gotosocial":
                        preferred_stream = "user"
                        use_query_token = True
                    elif software in ("pleroma", "akkoma"):
                        preferred_stream = "user:notification"
                        use_query_token = True
                    initialized_profile = True
                    logger.info(
                        "Detected server software '%s' for %s (stream=%s, query_token=%s)",
                        software,
                        account.full_handle,
                        preferred_stream,
                        use_query_token,
                    )

                self._stream_status[account_row_id] = "connecting"
                connected_at = time.monotonic()

                async with self.mastodon.open_stream(
                    streaming_base,
                    account.access_token,
                    stream=preferred_stream,
                    heartbeat=float(self.heartbeat_seconds),
                    use_query_token=use_query_token,
                ) as ws:
                    self._stream_status[account_row_id] = f"connected ({preferred_stream})"
                    logger.info(
                        "Connected stream (%s) for %s",
                        preferred_stream,
                        account.full_handle,
                    )
                    attempt = 0

                    async for msg in ws:
                        if msg.type == aiohttp.WSMsgType.TEXT:
                            await self._handle_ws_frame(account, msg.data)
                        elif msg.type in (
                            aiohttp.WSMsgType.CLOSED,
                            aiohttp.WSMsgType.CLOSE,
                            aiohttp.WSMsgType.ERROR,
                        ):
                            logger.warning(
                                "WebSocket closed/errored for %s: type=%s",
                                account.full_handle,
                                msg.type,
                            )
                            break

                # If connection stayed open briefly before closing, reset backoff
                if time.monotonic() - connected_at > 30:
                    attempt = 0

            except asyncio.CancelledError:
                self._stream_status[account_row_id] = "stopped"
                raise

            except MastodonAPIError as exc:
                if exc.status in (401, 403):
                    logger.error(
                        "Authorization failed for %s (HTTP %d): %s",
                        account.full_handle,
                        exc.status,
                        exc.message,
                    )
                    self._stream_status[account_row_id] = "auth_error"
                    await self.db.set_account_streaming(account_row_id, False)
                    if self.on_auth_error:
                        try:
                            await self.on_auth_error(account, exc.message)
                        except Exception:
                            logger.exception("Failed to send auth error notice")
                    return
                logger.warning(
                    "API error on %s: %s", account.full_handle, exc
                )

            except aiohttp.WSServerHandshakeError as exc:
                if exc.status in (401, 403):
                    # Pleroma/GoToSocial may reject header-only WS auth even with a valid token.
                    # Verify token via REST before treating as an auth error.
                    token_valid = False
                    try:
                        await self.mastodon.verify_credentials(
                            account.instance_url, account.access_token
                        )
                        token_valid = True
                    except MastodonAPIError as verify_exc:
                        if verify_exc.status not in (401, 403):
                            token_valid = True
                    except Exception:
                        token_valid = True

                    if token_valid and not use_query_token:
                        logger.info(
                            "WS header auth rejected on %s (HTTP %d) but REST token is valid; retrying with query access_token",
                            account.full_handle,
                            exc.status,
                        )
                        use_query_token = True
                        continue

                    if token_valid and use_query_token:
                        logger.warning(
                            "WS rejected on %s (HTTP %d) despite valid REST token; switching to REST polling mode",
                            account.full_handle,
                            exc.status,
                        )
                        polling_only = True
                        continue

                    logger.error(
                        "WebSocket auth rejected for %s (HTTP %d)",
                        account.full_handle,
                        exc.status,
                    )
                    self._stream_status[account_row_id] = "auth_error"
                    await self.db.set_account_streaming(account_row_id, False)
                    if self.on_auth_error:
                        try:
                            await self.on_auth_error(account, f"WebSocket 鉴权失败 (HTTP {exc.status})")
                        except Exception:
                            logger.exception("Failed to send auth error notice")
                    return

                if exc.status in (400, 404, 405, 422, 501):
                    if preferred_stream == "user:notification":
                        logger.info(
                            "Stream 'user:notification' rejected on %s (HTTP %d), falling back to 'user'",
                            account.full_handle,
                            exc.status,
                        )
                        preferred_stream = "user"
                        continue
                    logger.info(
                        "WebSocket streaming unavailable on %s (HTTP %d); switching to REST polling mode",
                        account.full_handle,
                        exc.status,
                    )
                    polling_only = True
                    continue

                logger.warning(
                    "WebSocket handshake failed for %s (HTTP %d): %s",
                    account.full_handle,
                    exc.status,
                    exc.message,
                )

            except Exception as exc:
                logger.warning(
                    "Stream error for %s: %s", account.full_handle, exc
                )

            # Reconnect backoff (plus polling fallback when WS is unstable)
            delay = self.BACKOFF_STEPS[min(attempt, len(self.BACKOFF_STEPS) - 1)]
            attempt += 1
            if attempt >= 3:
                delay = max(delay, self.poll_interval_seconds)
                self._stream_status[account_row_id] = f"polling_fallback ({delay}s)"
            else:
                self._stream_status[account_row_id] = f"reconnecting ({delay}s)"
            await asyncio.sleep(delay)

    async def _handle_ws_frame(self, account: AccountRecord, raw_data: str) -> None:
        if not raw_data or not raw_data.strip():
            return
        try:
            frame = json.loads(raw_data)
        except json.JSONDecodeError:
            return

        if not isinstance(frame, dict):
            return

        event = frame.get("event")
        if event != "notification":
            return

        payload_raw = frame.get("payload")
        if isinstance(payload_raw, str):
            try:
                payload = json.loads(payload_raw)
            except json.JSONDecodeError:
                return
        elif isinstance(payload_raw, dict):
            payload = payload_raw
        else:
            return

        if isinstance(payload, dict):
            await self._dispatch_notification(account, payload)

    async def _run_misskey_loop(self, account_row_id: int) -> None:
        attempt = 0
        polling_only = False
        detected_done = False

        while True:
            account = await self.db.get_account_by_id(account_row_id)
            if account is None or not account.streaming_enabled:
                self._stream_status[account_row_id] = "stopped"
                return

            try:
                if not detected_done:
                    sw = await self.misskey.detect_software(account.instance_url)
                    self._server_software[account_row_id] = sw or "misskey"
                    detected_done = True

                await self.catch_up_notifications(account)

                if polling_only:
                    self._stream_status[account_row_id] = f"polling ({self.poll_interval_seconds}s)"
                    attempt = 0
                    await asyncio.sleep(self.poll_interval_seconds)
                    continue

                self._stream_status[account_row_id] = "connecting"
                connected_at = time.monotonic()

                async with self.misskey.open_stream(
                    account.instance_url,
                    account.access_token,
                    heartbeat=float(self.heartbeat_seconds),
                ) as ws:
                    await ws.send_json(
                        {
                            "type": "connect",
                            "body": {"channel": "main", "id": "main-notif"},
                        }
                    )
                    self._stream_status[account_row_id] = "connected (main)"
                    logger.info("Connected Misskey stream (main) for %s", account.full_handle)
                    attempt = 0

                    async for msg in ws:
                        if msg.type == aiohttp.WSMsgType.TEXT:
                            await self._handle_misskey_ws_frame(account, msg.data)
                        elif msg.type in (
                            aiohttp.WSMsgType.CLOSED,
                            aiohttp.WSMsgType.CLOSE,
                            aiohttp.WSMsgType.ERROR,
                        ):
                            logger.warning(
                                "Misskey WebSocket closed/errored for %s: type=%s",
                                account.full_handle,
                                msg.type,
                            )
                            break

                if time.monotonic() - connected_at > 30:
                    attempt = 0

            except asyncio.CancelledError:
                self._stream_status[account_row_id] = "stopped"
                raise

            except MastodonAPIError as exc:
                if exc.status in (401, 403):
                    self._stream_status[account_row_id] = "auth_error"
                    await self.db.set_account_streaming(account_row_id, False)
                    if self.on_auth_error:
                        try:
                            await self.on_auth_error(account, exc.message)
                        except Exception:
                            logger.exception("Failed to send Misskey auth error notice")
                    return
                logger.warning("Misskey API error on %s: %s", account.full_handle, exc)

            except aiohttp.WSServerHandshakeError as exc:
                if exc.status in (401, 403):
                    token_valid = False
                    try:
                        await self.misskey.verify_credentials(
                            account.instance_url, account.access_token
                        )
                        token_valid = True
                    except MastodonAPIError as verify_exc:
                        if verify_exc.status not in (401, 403):
                            token_valid = True
                    except Exception:
                        token_valid = True

                    if token_valid:
                        polling_only = True
                        continue

                    self._stream_status[account_row_id] = "auth_error"
                    await self.db.set_account_streaming(account_row_id, False)
                    if self.on_auth_error:
                        try:
                            await self.on_auth_error(account, f"Misskey WebSocket 鉴权失败 (HTTP {exc.status})")
                        except Exception:
                            logger.exception("Failed to send Misskey auth error notice")
                    return

                if exc.status in (400, 404, 405, 501):
                    logger.info(
                        "Misskey WebSocket unavailable on %s (HTTP %d); switching to REST polling",
                        account.full_handle,
                        exc.status,
                    )
                    polling_only = True
                    continue

                logger.warning(
                    "Misskey WS handshake failed for %s (HTTP %d): %s",
                    account.full_handle,
                    exc.status,
                    exc.message,
                )

            except Exception as exc:
                logger.warning("Misskey stream error for %s: %s", account.full_handle, exc)

            delay = self.BACKOFF_STEPS[min(attempt, len(self.BACKOFF_STEPS) - 1)]
            attempt += 1
            if attempt >= 3:
                delay = max(delay, self.poll_interval_seconds)
                self._stream_status[account_row_id] = f"polling_fallback ({delay}s)"
            else:
                self._stream_status[account_row_id] = f"reconnecting ({delay}s)"
            await asyncio.sleep(delay)

    async def _handle_misskey_ws_frame(self, account: AccountRecord, raw_data: str) -> None:
        if not raw_data or not raw_data.strip():
            return
        try:
            frame = json.loads(raw_data)
        except json.JSONDecodeError:
            return

        if not isinstance(frame, dict) or frame.get("type") != "channel":
            return

        body = frame.get("body")
        if not isinstance(body, dict) or body.get("type") != "notification":
            return

        notif_payload = body.get("body")
        if not isinstance(notif_payload, dict):
            return

        normalized = normalize_misskey_notification(notif_payload, account.instance_url)
        await self._dispatch_notification(account, normalized)

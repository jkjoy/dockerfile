from __future__ import annotations

import json
from unittest.mock import AsyncMock

import pytest

from app.db import Database
from app.stream_manager import StreamManager


@pytest.mark.asyncio
async def test_catch_up_baseline_order_dedup_and_filter(tmp_path):
    db = Database(tmp_path / "stream.db")
    await db.init()
    try:
        acc = await db.upsert_account(
            telegram_user_id=10,
            chat_id=10,
            instance_url="https://mastodon.social",
            mastodon_account_id="1",
            acct="u1",
            username="u1",
            display_name="U1",
            access_token="tok",
            last_notification_id=None,
        )
        # Filter out 'favourite', keep 'mention' and 'reblog'
        await db.set_user_notify_types(10, ["mention", "reblog"])

        delivered = []

        async def on_notif(account, notif):
            delivered.append(notif["id"])

        mastodon = AsyncMock()
        # First catch-up with no baseline should only record newest ID without pushing old ones
        mastodon.get_notifications.return_value = [
            {"id": "100", "type": "mention"},
            {"id": "99", "type": "mention"},
        ]

        manager = StreamManager(
            db=db,
            mastodon=mastodon,
            on_notification=on_notif,
        )
        await manager.catch_up_notifications(acc)
        assert delivered == []
        assert acc.last_notification_id == "100"

        # Second catch-up returns newest-first [103 (fav - filtered), 102 (reblog), 101 (mention)]
        mastodon.get_notifications.return_value = [
            {"id": "103", "type": "favourite"},
            {"id": "102", "type": "reblog"},
            {"id": "101", "type": "mention"},
        ]
        await manager.catch_up_notifications(acc)
        assert delivered == ["101", "102"]

        # Duplicate WS frame for 102 is ignored, new 104 is delivered
        await manager._handle_ws_frame(
            acc,
            json.dumps({"event": "notification", "payload": json.dumps({"id": "102", "type": "reblog"})}),
        )
        await manager._handle_ws_frame(
            acc,
            json.dumps({"event": "notification", "payload": json.dumps({"id": "104", "type": "mention"})}),
        )
        assert delivered == ["101", "102", "104"]
    finally:
        await db.close()


@pytest.mark.asyncio
async def test_stream_manager_gotosocial_ws_404_falls_back_to_polling(tmp_path):
    import asyncio
    from unittest.mock import MagicMock
    import aiohttp

    db = Database(tmp_path / "gts_stream.db")
    await db.init()
    try:
        acc = await db.upsert_account(
            telegram_user_id=20,
            chat_id=20,
            instance_url="https://gts.example",
            mastodon_account_id="01JHACC0000000000000000001",
            acct="gtsuser",
            username="gtsuser",
            display_name="GTS User",
            access_token="gts-tok",
            last_notification_id="01JHNOTIF00000000000000001",
        )

        mastodon = AsyncMock()
        mastodon.get_notifications = AsyncMock(return_value=[])
        mastodon.get_instance_info = AsyncMock(
            return_value={"software": "gotosocial", "streaming_url": "wss://gts.example"}
        )

        # Simulate GoToSocial instance with streaming disabled (HTTP 404)
        class _FailWS:
            async def __aenter__(self):
                raise aiohttp.WSServerHandshakeError(
                    request_info=MagicMock(),
                    history=(),
                    status=404,
                    message="Not Found",
                )

            async def __aexit__(self, *args):
                return None

        mastodon.open_stream = MagicMock(return_value=_FailWS())

        manager = StreamManager(
            db=db,
            mastodon=mastodon,
            on_notification=AsyncMock(),
            poll_interval_seconds=60,
        )
        manager.start_account(acc)
        await asyncio.sleep(0.05)

        assert manager.get_software(acc.id) == "gotosocial"
        # GoToSocial should connect with stream='user' and use_query_token=True
        mastodon.open_stream.assert_called_once()
        ws_kwargs = mastodon.open_stream.call_args.kwargs
        assert ws_kwargs["stream"] == "user"
        assert ws_kwargs["use_query_token"] is True
        # After 404 on 'user', cleanly switches to REST polling mode
        assert manager.get_status(acc.id).startswith("polling")

        await manager.stop_all()
    finally:
        await db.close()


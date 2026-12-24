from __future__ import annotations

from unittest.mock import AsyncMock, MagicMock

import pytest

from app.mastodon_client import (
    MastodonAPIError,
    MastodonClient,
    derive_default_streaming_url,
    detect_software_from_instance_payload,
    normalize_instance_url,
)


def test_normalize_instance_url():
    assert normalize_instance_url("mastodon.social") == "https://mastodon.social"
    assert normalize_instance_url("https://m.cmx.im/") == "https://m.cmx.im"
    assert normalize_instance_url("http://localhost:3000/") == "http://localhost:3000"
    with pytest.raises(ValueError):
        normalize_instance_url("")
    with pytest.raises(ValueError):
        normalize_instance_url("not a domain")


def test_derive_streaming_url():
    assert derive_default_streaming_url("https://mastodon.social") == "wss://mastodon.social"
    assert derive_default_streaming_url("http://localhost:3000") == "ws://localhost:3000"


def test_build_authorize_url():
    client = MastodonClient()
    url = client.build_authorize_url("https://mastodon.social", "cid123")
    assert url.startswith("https://mastodon.social/oauth/authorize?")
    assert "client_id=cid123" in url
    assert "response_type=code" in url
    assert "urn%3Aietf%3Awg%3Aoauth%3A2.0%3Aoob" in url


@pytest.mark.asyncio
async def test_client_request_success_and_error():
    class _FakeResp:
        def __init__(self, status: int, body: dict):
            self.status = status
            self.reason = "OK" if status < 400 else "Unauthorized"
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
    fake_session.request = MagicMock(
        side_effect=[
            _FakeResp(200, {"id": "123", "favourited": True}),
            _FakeResp(401, {"error": "The access token is invalid"}),
        ]
    )

    client = MastodonClient(session=fake_session)
    res = await client.favourite("https://mastodon.social", "tok", "123")
    assert res["favourited"] is True

    with pytest.raises(MastodonAPIError) as exc_info:
        await client.verify_credentials("https://mastodon.social", "bad-tok")
    assert exc_info.value.status == 401
    assert "invalid" in exc_info.value.message


@pytest.mark.asyncio
async def test_get_home_timeline_params():
    class _FakeResp:
        status = 200
        reason = "OK"
        headers = {"Content-Type": "application/json"}

        async def json(self, content_type=None):
            return [{"id": "500", "content": "<p>hi</p>"}]

        async def text(self):
            return "[]"

        async def __aenter__(self):
            return self

        async def __aexit__(self, *args):
            return None

    fake_session = MagicMock()
    fake_session.closed = False
    fake_session.request = MagicMock(return_value=_FakeResp())

    client = MastodonClient(session=fake_session)
    items = await client.get_home_timeline(
        "https://mastodon.social", "tok", limit=10, max_id="501"
    )
    assert len(items) == 1
    assert items[0]["id"] == "500"
    fake_session.request.assert_called_once()
    args, kwargs = fake_session.request.call_args
    assert args[0] == "GET"
    assert args[1] == "https://mastodon.social/api/v1/timelines/home"
    assert kwargs["params"] == {"limit": 10, "max_id": "501"}


def test_detect_software_from_instance_payload():
    assert detect_software_from_instance_payload({"version": "4.3.0"}) == "mastodon"
    assert (
        detect_software_from_instance_payload(
            {"version": "2.7.2 (compatible; Pleroma 2.6.0)", "pleroma": {}}
        )
        == "pleroma"
    )
    assert (
        detect_software_from_instance_payload({"version": "2.7.2 (compatible; Akkoma 3.13.0)"})
        == "akkoma"
    )
    assert (
        detect_software_from_instance_payload(
            {"version": "0.17.1+git-abc123", "source_url": "https://github.com/superseriousbusiness/gotosocial"}
        )
        == "gotosocial"
    )
    assert (
        detect_software_from_instance_payload(
            {"version": "0.5.0 (compatible; Hollo 0.5.0)", "source_url": "https://github.com/fedify-dev/hollo"}
        )
        == "hollo"
    )


@pytest.mark.asyncio
async def test_oauth_form_encoding_and_media_v1_fallback():
    class _FakeResp:
        def __init__(self, status: int, body: dict):
            self.status = status
            self.reason = "OK" if status < 400 else "Not Found"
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
    fake_session.request = MagicMock(
        side_effect=[
            # exchange_code -> 200
            _FakeResp(200, {"access_token": "gts-token"}),
            # upload_media v2 -> 404 on older Pleroma
            _FakeResp(404, {"error": "Not found"}),
            # upload_media v1 fallback -> 200
            _FakeResp(200, {"id": "ApxMedia123", "url": "https://pleroma.tld/media/1.jpg"}),
        ]
    )

    client = MastodonClient(session=fake_session)
    tok = await client.exchange_code(
        "https://gts.example",
        client_id="cid",
        client_secret="csec",
        code="auth-code",
    )
    assert tok["access_token"] == "gts-token"
    # Must send form-encoded data (not JSON) for GoToSocial OAuth compatibility
    oauth_call = fake_session.request.call_args_list[0]
    assert oauth_call.kwargs["json"] is None
    assert oauth_call.kwargs["data"]["grant_type"] == "authorization_code"

    media = await client.upload_media(
        "https://pleroma.tld",
        "tok",
        data=b"img-bytes",
        filename="pic.jpg",
        content_type="image/jpeg",
    )
    assert media["id"] == "ApxMedia123"
    assert fake_session.request.call_args_list[1].args[1].endswith("/api/v2/media")
    assert fake_session.request.call_args_list[2].args[1].endswith("/api/v1/media")


def test_open_stream_query_token_option():
    fake_session = MagicMock()
    fake_session.closed = False
    client = MastodonClient(session=fake_session)

    client.open_stream("https://gts.example", "secret-tok", stream="user", use_query_token=True)
    ws_url = fake_session.ws_connect.call_args.args[0]
    assert ws_url.startswith("wss://gts.example/api/v1/streaming?")
    assert "stream=user" in ws_url
    assert "access_token=secret-tok" in ws_url



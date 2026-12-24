from __future__ import annotations

import asyncio
import logging
from typing import Any, Dict, List, Optional
from urllib.parse import urlencode, urlparse

import aiohttp
from aiohttp_socks import ProxyConnector

logger = logging.getLogger(__name__)


class MastodonAPIError(Exception):
    """Raised when Mastodon API returns a non-success response."""

    def __init__(self, status: int, message: str, payload: Any = None) -> None:
        self.status = status
        self.message = message
        self.payload = payload
        super().__init__(f"Mastodon API error ({status}): {message}")


def normalize_instance_url(raw: str) -> str:
    """Normalize user-provided Mastodon domain/URL to https://host."""
    text = raw.strip()
    if not text:
        raise ValueError("实例地址不能为空")
    if "://" not in text:
        text = f"https://{text}"
    parsed = urlparse(text)
    if parsed.scheme not in ("http", "https") or not parsed.netloc:
        raise ValueError(f"无效的 Mastodon 实例地址: {raw!r}")
    if " " in parsed.netloc or "." not in parsed.netloc and parsed.hostname != "localhost":
        raise ValueError(f"无效的 Mastodon 域名: {parsed.netloc!r}")
    return f"{parsed.scheme}://{parsed.netloc}".rstrip("/")


def derive_default_streaming_url(instance_url: str) -> str:
    parsed = urlparse(instance_url)
    ws_scheme = "wss" if parsed.scheme == "https" else "ws"
    return f"{ws_scheme}://{parsed.netloc}"


def detect_software_from_instance_payload(data: Dict[str, Any]) -> str:
    """Detect Fediverse server software from /api/v1/instance or /api/v2/instance payload."""
    if not isinstance(data, dict):
        return "unknown"
    version = str(data.get("version") or "").lower()
    source_url = str(data.get("source_url") or "").lower()
    if "hollo" in version or "hollo" in source_url:
        return "hollo"
    if "gotosocial" in version or "gotosocial" in source_url:
        return "gotosocial"
    if "akkoma" in version or "akkoma" in source_url:
        return "akkoma"
    if "pleroma" in version or "pleroma" in source_url or isinstance(data.get("pleroma"), dict):
        return "pleroma"
    if version:
        return "mastodon"
    return "unknown"


class MastodonClient:
    """Async Fediverse (Mastodon / Pleroma / Akkoma / GoToSocial) REST + Streaming client."""

    OAUTH_SCOPES = "read write follow"
    OOB_REDIRECT_URI = "urn:ietf:wg:oauth:2.0:oob"

    def __init__(
        self,
        *,
        proxy_url: Optional[str] = None,
        timeout_seconds: int = 30,
        session: Optional[aiohttp.ClientSession] = None,
    ) -> None:
        self.proxy_url = proxy_url
        self.timeout_seconds = timeout_seconds
        self._session: Optional[aiohttp.ClientSession] = session
        self._owns_session = session is None

    async def start(self) -> None:
        if self._session is not None and not self._session.closed:
            return
        connector: aiohttp.BaseConnector
        if self.proxy_url:
            connector = ProxyConnector.from_url(self.proxy_url, rdns=True)
            logger.info("MastodonClient configured with proxy")
        else:
            connector = aiohttp.TCPConnector(limit=100)
        timeout = aiohttp.ClientTimeout(total=self.timeout_seconds)
        self._session = aiohttp.ClientSession(
            connector=connector,
            timeout=timeout,
            headers={"User-Agent": "mastodon-tgbot/0.1.0"},
        )
        self._owns_session = True

    async def close(self) -> None:
        if self._owns_session and self._session is not None and not self._session.closed:
            await self._session.close()
            self._session = None

    @property
    def session(self) -> aiohttp.ClientSession:
        if self._session is None or self._session.closed:
            raise RuntimeError("MastodonClient session is not started. Call start() first.")
        return self._session

    async def _request(
        self,
        method: str,
        instance_url: str,
        path: str,
        *,
        access_token: Optional[str] = None,
        params: Optional[Dict[str, Any]] = None,
        json_body: Optional[Dict[str, Any]] = None,
        data: Any = None,
    ) -> tuple[int, Any]:
        url = f"{instance_url.rstrip('/')}{path}"
        headers: Dict[str, str] = {}
        if access_token:
            headers["Authorization"] = f"Bearer {access_token}"

        async with self.session.request(
            method,
            url,
            headers=headers,
            params=params,
            json=json_body,
            data=data,
        ) as resp:
            content_type = resp.headers.get("Content-Type", "")
            if "application/json" in content_type:
                payload = await resp.json(content_type=None)
            else:
                text = await resp.text()
                try:
                    payload = await resp.json(content_type=None) if text.strip().startswith(("{", "[")) else text
                except Exception:
                    payload = text

            if resp.status >= 400:
                err_msg = (
                    payload.get("error_description") or payload.get("error")
                    if isinstance(payload, dict)
                    else str(payload)[:300]
                )
                raise MastodonAPIError(resp.status, err_msg or resp.reason or "Unknown error", payload)
            return resp.status, payload

    # ---------- OAuth ----------

    async def register_app(
        self,
        instance_url: str,
        *,
        app_name: str,
        website: str,
    ) -> Dict[str, Any]:
        # Form-encoded body is universally accepted by Mastodon, Pleroma/Akkoma, and GoToSocial
        form_data: Dict[str, str] = {
            "client_name": app_name,
            "redirect_uris": self.OOB_REDIRECT_URI,
            "scopes": self.OAUTH_SCOPES,
        }
        if website and website.startswith(("http://", "https://")):
            form_data["website"] = website
        _, payload = await self._request(
            "POST",
            instance_url,
            "/api/v1/apps",
            data=form_data,
        )
        return payload

    def build_authorize_url(self, instance_url: str, client_id: str) -> str:
        query = urlencode(
            {
                "client_id": client_id,
                "scope": self.OAUTH_SCOPES,
                "redirect_uri": self.OOB_REDIRECT_URI,
                "response_type": "code",
            }
        )
        return f"{instance_url.rstrip('/')}/oauth/authorize?{query}"

    async def exchange_code(
        self,
        instance_url: str,
        *,
        client_id: str,
        client_secret: str,
        code: str,
    ) -> Dict[str, Any]:
        # RFC 6749 form-encoded body is required by GoToSocial and supported by Mastodon & Pleroma
        _, payload = await self._request(
            "POST",
            instance_url,
            "/oauth/token",
            data={
                "client_id": client_id,
                "client_secret": client_secret,
                "redirect_uri": self.OOB_REDIRECT_URI,
                "grant_type": "authorization_code",
                "code": code.strip(),
                "scope": self.OAUTH_SCOPES,
            },
        )
        return payload

    async def verify_credentials(self, instance_url: str, access_token: str) -> Dict[str, Any]:
        _, payload = await self._request(
            "GET",
            instance_url,
            "/api/v1/accounts/verify_credentials",
            access_token=access_token,
        )
        return payload

    # ---------- Instance & Streaming ----------

    async def get_instance_info(
        self, instance_url: str, access_token: Optional[str] = None
    ) -> Dict[str, Any]:
        """Return normalized instance metadata: software name and streaming_url."""
        software = "unknown"
        streaming_url: Optional[str] = None
        for path in ("/api/v2/instance", "/api/v1/instance"):
            try:
                _, data = await self._request(
                    "GET", instance_url, path, access_token=access_token
                )
                if isinstance(data, dict):
                    detected = detect_software_from_instance_payload(data)
                    if detected != "unknown" and software == "unknown":
                        software = detected
                    streaming = (
                        data.get("configuration", {}).get("urls", {}).get("streaming")
                        or data.get("urls", {}).get("streaming_api")
                    )
                    if isinstance(streaming, str) and streaming.strip():
                        streaming_url = streaming.strip().rstrip("/")
                    if software != "unknown" and streaming_url:
                        break
            except Exception as exc:
                logger.debug("Failed to query %s on %s: %s", path, instance_url, exc)

        # Fallback: NodeInfo 2.0 for reliable Pleroma / Akkoma / GoToSocial / Hollo detection
        if software == "unknown":
            try:
                _, ni = await self._request("GET", instance_url, "/nodeinfo/2.0")
                if isinstance(ni, dict):
                    sw_name = str((ni.get("software") or {}).get("name") or "").lower()
                    if sw_name in (
                        "mastodon",
                        "pleroma",
                        "akkoma",
                        "gotosocial",
                        "hollo",
                        "takahe",
                        "snac",
                    ):
                        software = sw_name
            except Exception:
                pass

        return {
            "software": software,
            "streaming_url": streaming_url or derive_default_streaming_url(instance_url),
        }

    async def get_streaming_url(
        self, instance_url: str, access_token: Optional[str] = None
    ) -> str:
        info = await self.get_instance_info(instance_url, access_token=access_token)
        return str(info["streaming_url"])

    def open_stream(
        self,
        streaming_base_url: str,
        access_token: str,
        *,
        stream: str = "user:notification",
        heartbeat: float = 30.0,
        use_query_token: bool = False,
    ) -> aiohttp.client._WSRequestContextManager:
        base = streaming_base_url.rstrip("/")
        if base.startswith("https://"):
            base = "wss://" + base[len("https://") :]
        elif base.startswith("http://"):
            base = "ws://" + base[len("http://") :]
        params: Dict[str, str] = {"stream": stream}
        if use_query_token:
            # Pleroma/Akkoma and GoToSocial commonly expect access_token in WS query params
            params["access_token"] = access_token
        ws_url = f"{base}/api/v1/streaming?{urlencode(params)}"
        headers = {"Authorization": f"Bearer {access_token}"}
        return self.session.ws_connect(
            ws_url,
            headers=headers,
            heartbeat=heartbeat,
            autoping=True,
            timeout=aiohttp.ClientWSTimeout(ws_close=10.0),
        )

    # ---------- Notifications & Timelines ----------

    async def get_notifications(
        self,
        instance_url: str,
        access_token: str,
        *,
        since_id: Optional[str] = None,
        limit: int = 20,
    ) -> List[Dict[str, Any]]:
        params: Dict[str, Any] = {"limit": limit}
        if since_id:
            params["since_id"] = since_id
        _, payload = await self._request(
            "GET",
            instance_url,
            "/api/v1/notifications",
            access_token=access_token,
            params=params,
        )
        return payload if isinstance(payload, list) else []

    async def get_home_timeline(
        self,
        instance_url: str,
        access_token: str,
        *,
        limit: int = 5,
        max_id: Optional[str] = None,
        since_id: Optional[str] = None,
    ) -> List[Dict[str, Any]]:
        clamped_limit = max(1, min(40, int(limit)))
        params: Dict[str, Any] = {"limit": clamped_limit}
        if max_id:
            params["max_id"] = max_id
        if since_id:
            params["since_id"] = since_id
        _, payload = await self._request(
            "GET",
            instance_url,
            "/api/v1/timelines/home",
            access_token=access_token,
            params=params,
        )
        return payload if isinstance(payload, list) else []

    # ---------- Statuses & Actions ----------

    async def get_status(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "GET",
            instance_url,
            f"/api/v1/statuses/{status_id}",
            access_token=access_token,
        )
        return payload

    async def create_status(
        self,
        instance_url: str,
        access_token: str,
        *,
        status: str,
        in_reply_to_id: Optional[str] = None,
        visibility: str = "public",
        spoiler_text: Optional[str] = None,
        media_ids: Optional[List[str]] = None,
        sensitive: bool = False,
    ) -> Dict[str, Any]:
        body: Dict[str, Any] = {
            "status": status,
            "visibility": visibility,
        }
        if in_reply_to_id:
            body["in_reply_to_id"] = in_reply_to_id
        if spoiler_text:
            body["spoiler_text"] = spoiler_text
        if media_ids:
            body["media_ids"] = media_ids
        if sensitive:
            body["sensitive"] = True

        _, payload = await self._request(
            "POST",
            instance_url,
            "/api/v1/statuses",
            access_token=access_token,
            json_body=body,
        )
        return payload

    async def delete_status(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "DELETE",
            instance_url,
            f"/api/v1/statuses/{status_id}",
            access_token=access_token,
        )
        return payload

    async def favourite(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "POST",
            instance_url,
            f"/api/v1/statuses/{status_id}/favourite",
            access_token=access_token,
        )
        return payload

    async def unfavourite(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "POST",
            instance_url,
            f"/api/v1/statuses/{status_id}/unfavourite",
            access_token=access_token,
        )
        return payload

    async def reblog(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "POST",
            instance_url,
            f"/api/v1/statuses/{status_id}/reblog",
            access_token=access_token,
        )
        return payload

    async def unreblog(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "POST",
            instance_url,
            f"/api/v1/statuses/{status_id}/unreblog",
            access_token=access_token,
        )
        return payload

    async def bookmark(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "POST",
            instance_url,
            f"/api/v1/statuses/{status_id}/bookmark",
            access_token=access_token,
        )
        return payload

    async def unbookmark(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "POST",
            instance_url,
            f"/api/v1/statuses/{status_id}/unbookmark",
            access_token=access_token,
        )
        return payload

    # ---------- Accounts / Follow ----------

    async def follow_account(
        self, instance_url: str, access_token: str, account_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "POST",
            instance_url,
            f"/api/v1/accounts/{account_id}/follow",
            access_token=access_token,
        )
        return payload

    async def unfollow_account(
        self, instance_url: str, access_token: str, account_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "POST",
            instance_url,
            f"/api/v1/accounts/{account_id}/unfollow",
            access_token=access_token,
        )
        return payload

    async def accept_follow_request(
        self, instance_url: str, access_token: str, account_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "POST",
            instance_url,
            f"/api/v1/follow_requests/{account_id}/authorize",
            access_token=access_token,
        )
        return payload

    async def reject_follow_request(
        self, instance_url: str, access_token: str, account_id: str
    ) -> Dict[str, Any]:
        _, payload = await self._request(
            "POST",
            instance_url,
            f"/api/v1/follow_requests/{account_id}/reject",
            access_token=access_token,
        )
        return payload

    # ---------- Media Upload ----------

    async def upload_media(
        self,
        instance_url: str,
        access_token: str,
        *,
        data: bytes,
        filename: str,
        content_type: str = "application/octet-stream",
        description: Optional[str] = None,
        max_wait_seconds: int = 30,
    ) -> Dict[str, Any]:
        def _build_form() -> aiohttp.FormData:
            form = aiohttp.FormData()
            form.add_field("file", data, filename=filename, content_type=content_type)
            if description:
                form.add_field("description", description)
            return form

        try:
            status_code, payload = await self._request(
                "POST",
                instance_url,
                "/api/v2/media",
                access_token=access_token,
                data=_build_form(),
            )
        except MastodonAPIError as exc:
            # Older Pleroma/Akkoma instances only expose /api/v1/media
            if exc.status in (404, 405, 501):
                logger.info(
                    "/api/v2/media returned HTTP %d on %s, falling back to /api/v1/media",
                    exc.status,
                    instance_url,
                )
                status_code, payload = await self._request(
                    "POST",
                    instance_url,
                    "/api/v1/media",
                    access_token=access_token,
                    data=_build_form(),
                )
            else:
                raise

        # Mastodon / GoToSocial return 202 when async processing is required (e.g. video/large images)
        media_id = payload.get("id") if isinstance(payload, dict) else None
        if status_code == 202 and media_id:
            deadline = asyncio.get_running_loop().time() + max_wait_seconds
            while asyncio.get_running_loop().time() < deadline:
                await asyncio.sleep(1.0)
                check_code, check_payload = await self._request(
                    "GET",
                    instance_url,
                    f"/api/v1/media/{media_id}",
                    access_token=access_token,
                )
                if check_code == 200 and isinstance(check_payload, dict) and (
                    check_payload.get("url") or check_payload.get("preview_url")
                ):
                    return check_payload
        return payload

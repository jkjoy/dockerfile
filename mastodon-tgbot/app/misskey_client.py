from __future__ import annotations

import html
import logging
import re
from typing import Any, Dict, List, Optional
from urllib.parse import urlencode

import aiohttp

from app.mastodon_client import (
    MastodonAPIError,
    MastodonClient,
    derive_default_streaming_url,
)

logger = logging.getLogger(__name__)

MISSKEY_SOFTWARE_NAMES = {
    "misskey",
    "sharkey",
    "firefish",
    "calckey",
    "iceshrimp",
    "cherrypick",
    "foundkey",
}

MIAUTH_PERMISSIONS = ",".join(
    [
        "read:account",
        "write:account",
        "read:notifications",
        "write:notifications",
        "write:notes",
        "write:reactions",
        "write:favorites",
        "write:following",
        "write:drive",
    ]
)

MISSKEY_TO_UNIFIED_VIS = {
    "public": "public",
    "home": "unlisted",
    "followers": "private",
    "specified": "direct",
}

UNIFIED_TO_MISSKEY_VIS = {
    "public": "public",
    "unlisted": "home",
    "private": "followers",
    "direct": "specified",
}

MISSKEY_NOTIF_TYPE_MAP = {
    "mention": "mention",
    "reply": "mention",
    "renote": "reblog",
    "quote": "quote",
    "reaction": "pleroma:emoji_reaction",
    "follow": "follow",
    "receiveFollowRequest": "follow_request",
    "followRequestAccepted": "follow",
    "pollEnded": "poll",
    "pollVote": "poll",
    "note": "status",
}

_MD_LINK_RE = re.compile(r"\[([^\]]+)\]\((https?://[^\s)]+)\)")
_BARE_URL_RE = re.compile(r"(?<![\"'>])(https?://[^\s<]+)")
_INLINE_CODE_RE = re.compile(r"`([^`\n]+)`")
_BOLD_RE = re.compile(r"\*\*([^*\n]+)\*\*")


def mfm_to_html(text: Optional[str]) -> str:
    """Convert basic Misskey Flavored Markdown (MFM) text to safe HTML for Telegram."""
    if not text:
        return ""
    escaped = html.escape(text, quote=False)

    # Replace Markdown links [label](url) first with placeholders so bare URL regex won't touch them
    placeholders: List[str] = []

    def _stash_md_link(match: re.Match[str]) -> str:
        label = match.group(1)
        url = html.escape(match.group(2), quote=True)
        idx = len(placeholders)
        placeholders.append(f'<a href="{url}">{label}</a>')
        return f"\x00LINK{idx}\x00"

    escaped = _MD_LINK_RE.sub(_stash_md_link, escaped)

    def _stash_code(match: re.Match[str]) -> str:
        idx = len(placeholders)
        placeholders.append(f"<code>{match.group(1)}</code>")
        return f"\x00LINK{idx}\x00"

    escaped = _INLINE_CODE_RE.sub(_stash_code, escaped)

    def _linkify_bare(match: re.Match[str]) -> str:
        raw_url = match.group(1)
        safe_url = html.escape(raw_url, quote=True)
        return f'<a href="{safe_url}">{raw_url}</a>'

    escaped = _BARE_URL_RE.sub(_linkify_bare, escaped)
    escaped = _BOLD_RE.sub(r"<b>\1</b>", escaped)

    for idx, snippet in enumerate(placeholders):
        escaped = escaped.replace(f"\x00LINK{idx}\x00", snippet)

    paragraphs = [p.replace("\n", "<br>") for p in escaped.split("\n\n")]
    return "".join(f"<p>{p}</p>" for p in paragraphs if p)


def normalize_misskey_user(user: Dict[str, Any], instance_url: str) -> Dict[str, Any]:
    username = str(user.get("username") or "")
    host = user.get("host")
    acct = f"{username}@{host}" if host else username
    display_name = str(user.get("name") or username)
    base = instance_url.rstrip("/")
    profile_url = str(user.get("url") or "").strip()
    if not profile_url and username:
        profile_url = f"{base}/@{acct}"
    return {
        "id": str(user.get("id") or ""),
        "username": username,
        "acct": acct,
        "display_name": display_name,
        "url": profile_url,
        "note": mfm_to_html(user.get("description")),
    }


def _normalize_misskey_file(file_obj: Dict[str, Any]) -> Dict[str, Any]:
    mime = str(file_obj.get("type") or "").lower()
    if mime.startswith("image/"):
        mtype = "image"
    elif mime.startswith("video/"):
        mtype = "video"
    elif mime.startswith("audio/"):
        mtype = "audio"
    else:
        mtype = "unknown"
    url = str(file_obj.get("url") or "")
    preview_url = str(file_obj.get("thumbnailUrl") or url)
    return {
        "id": str(file_obj.get("id") or ""),
        "type": mtype,
        "url": url,
        "preview_url": preview_url,
        "description": str(file_obj.get("comment") or ""),
    }


def _normalize_misskey_poll(poll: Dict[str, Any]) -> Dict[str, Any]:
    choices = poll.get("choices") or []
    options = []
    total_votes = 0
    for ch in choices:
        votes = int(ch.get("votes") or 0)
        total_votes += votes
        options.append({"title": str(ch.get("text") or ""), "votes_count": votes})
    return {
        "expired": bool(poll.get("expired", False)),
        "votes_count": total_votes,
        "options": options,
    }


def normalize_misskey_note(note: Dict[str, Any], instance_url: str) -> Dict[str, Any]:
    note_id = str(note.get("id") or "")
    base = instance_url.rstrip("/")
    raw_url = str(note.get("url") or note.get("uri") or "").strip()
    url = raw_url if raw_url.startswith(("http://", "https://")) else (
        f"{base}/notes/{note_id}" if note_id else ""
    )

    files = note.get("files") or []
    attachments = [_normalize_misskey_file(f) for f in files if isinstance(f, dict)]
    sensitive = any(bool(f.get("isSensitive")) for f in files if isinstance(f, dict))

    raw_text = str(note.get("text") or "")
    renote = note.get("renote")
    is_pure_renote = (
        isinstance(renote, dict)
        and bool(renote.get("id"))
        and not raw_text.strip()
        and not attachments
        and not note.get("cw")
    )

    content_html = mfm_to_html(raw_text)
    if isinstance(renote, dict) and bool(renote.get("id")) and not is_pure_renote:
        quoted_user = normalize_misskey_user(renote.get("user") or {}, instance_url)
        quoted_text = str(renote.get("text") or "").strip()
        if quoted_text:
            quote_html = mfm_to_html(f"@{quoted_user['acct']}: {quoted_text}")
            content_html = f"{content_html}<blockquote>{quote_html}</blockquote>"

    reactions_map = note.get("reactions") or {}
    reactions_total = (
        sum(int(v) for v in reactions_map.values() if isinstance(v, (int, float)))
        if isinstance(reactions_map, dict)
        else 0
    )

    vis = MISSKEY_TO_UNIFIED_VIS.get(str(note.get("visibility") or "public"), "public")
    poll = note.get("poll")

    status: Dict[str, Any] = {
        "id": note_id,
        "url": url,
        "created_at": note.get("createdAt"),
        "visibility": vis,
        "spoiler_text": str(note.get("cw") or ""),
        "content": content_html,
        "account": normalize_misskey_user(note.get("user") or {}, instance_url),
        "favourited": bool(note.get("myReaction")),
        "reblogged": False,
        "bookmarked": False,
        "sensitive": sensitive,
        "media_attachments": attachments,
        "replies_count": int(note.get("repliesCount") or 0),
        "reblogs_count": int(note.get("renoteCount") or 0),
        "favourites_count": reactions_total,
    }
    if isinstance(poll, dict):
        status["poll"] = _normalize_misskey_poll(poll)
    if is_pure_renote:
        status["reblog"] = normalize_misskey_note(renote, instance_url)
    return status


def normalize_misskey_notification(
    notif: Dict[str, Any], instance_url: str
) -> Dict[str, Any]:
    raw_type = str(notif.get("type") or "unknown")
    mapped_type = MISSKEY_NOTIF_TYPE_MAP.get(raw_type, raw_type)
    user = notif.get("user") or {}
    note = notif.get("note")

    result: Dict[str, Any] = {
        "id": str(notif.get("id") or ""),
        "type": mapped_type,
        "created_at": notif.get("createdAt"),
        "account": normalize_misskey_user(user, instance_url) if isinstance(user, dict) and user else {},
    }
    if mapped_type == "pleroma:emoji_reaction":
        result["emoji"] = str(notif.get("reaction") or "❤️")
    if isinstance(note, dict) and note.get("id"):
        result["status"] = normalize_misskey_note(note, instance_url)
    return result


class MisskeyClient:
    """Async Misskey / Sharkey / Firefish / Iceshrimp adapter sharing MastodonClient's session."""

    def __init__(self, transport: MastodonClient) -> None:
        self._transport = transport

    @property
    def session(self) -> aiohttp.ClientSession:
        return self._transport.session

    async def _post(
        self,
        instance_url: str,
        path: str,
        *,
        access_token: Optional[str] = None,
        json_body: Optional[Dict[str, Any]] = None,
        data: Any = None,
    ) -> Any:
        url = f"{instance_url.rstrip('/')}{path}"
        body = dict(json_body) if json_body is not None else None
        if body is not None and access_token:
            body["i"] = access_token

        async with self.session.post(url, json=body, data=data) as resp:
            if resp.status == 204:
                return {}
            content_type = resp.headers.get("Content-Type", "")
            if "application/json" in content_type:
                payload = await resp.json(content_type=None)
            else:
                text = await resp.text()
                try:
                    payload = (
                        await resp.json(content_type=None)
                        if text.strip().startswith(("{", "["))
                        else text
                    )
                except Exception:
                    payload = text

            if resp.status >= 400:
                err_msg = resp.reason or "Unknown error"
                if isinstance(payload, dict):
                    err_obj = payload.get("error")
                    if isinstance(err_obj, dict):
                        err_msg = str(err_obj.get("message") or err_obj.get("code") or err_msg)
                    elif isinstance(err_obj, str):
                        err_msg = err_obj
                elif payload:
                    err_msg = str(payload)[:300]
                raise MastodonAPIError(resp.status, err_msg, payload)
            return payload

    # ---------- Detection & MiAuth ----------

    async def detect_software(self, instance_url: str) -> Optional[str]:
        """Return software name if instance is Misskey-family, otherwise None."""
        # 1. Check /nodeinfo/2.0 first
        try:
            async with self.session.get(f"{instance_url.rstrip('/')}/nodeinfo/2.0") as resp:
                if resp.status == 200:
                    ni = await resp.json(content_type=None)
                    if isinstance(ni, dict):
                        sw_name = str((ni.get("software") or {}).get("name") or "").lower()
                        if sw_name in MISSKEY_SOFTWARE_NAMES:
                            return sw_name
                        if sw_name in (
                            "mastodon",
                            "pleroma",
                            "akkoma",
                            "gotosocial",
                            "hollo",
                            "takahe",
                            "snac",
                        ):
                            return None
        except Exception as exc:
            logger.debug("NodeInfo probe failed on %s: %s", instance_url, exc)

        # 2. Probe POST /api/meta (unique to Misskey-family)
        try:
            meta = await self._post(instance_url, "/api/meta", json_body={"detail": False})
            if isinstance(meta, dict) and (
                "maxNoteTextLength" in meta
                or "features" in meta
                or "maintainerName" in meta
            ):
                ver = str(meta.get("version") or "").lower()
                for sw in ("sharkey", "firefish", "iceshrimp", "calckey", "cherrypick"):
                    if sw in ver:
                        return sw
                return "misskey"
        except Exception:
            pass
        return None

    def build_miauth_url(
        self,
        instance_url: str,
        session_id: str,
        *,
        app_name: str,
    ) -> str:
        query = urlencode({"name": app_name, "permission": MIAUTH_PERMISSIONS})
        return f"{instance_url.rstrip('/')}/miauth/{session_id}?{query}"

    async def check_miauth(self, instance_url: str, session_id: str) -> Dict[str, Any]:
        payload = await self._post(
            instance_url,
            f"/api/miauth/{session_id}/check",
            json_body={},
        )
        if not isinstance(payload, dict) or not payload.get("ok") or not payload.get("token"):
            raise MastodonAPIError(401, "尚未在浏览器完成授权，请先点击授权并同意后再试", payload)
        user = payload.get("user") or {}
        return {
            "token": str(payload["token"]),
            "user": normalize_misskey_user(user, instance_url),
        }

    # ---------- Account / Notifications / Timeline ----------

    async def verify_credentials(self, instance_url: str, access_token: str) -> Dict[str, Any]:
        payload = await self._post(
            instance_url, "/api/i", access_token=access_token, json_body={}
        )
        return normalize_misskey_user(payload if isinstance(payload, dict) else {}, instance_url)

    async def get_notifications(
        self,
        instance_url: str,
        access_token: str,
        *,
        since_id: Optional[str] = None,
        limit: int = 20,
    ) -> List[Dict[str, Any]]:
        body: Dict[str, Any] = {"limit": max(1, min(100, int(limit)))}
        if since_id:
            body["sinceId"] = since_id
        payload = await self._post(
            instance_url,
            "/api/i/notifications",
            access_token=access_token,
            json_body=body,
        )
        if not isinstance(payload, list):
            return []
        return [
            normalize_misskey_notification(item, instance_url)
            for item in payload
            if isinstance(item, dict)
        ]

    async def get_home_timeline(
        self,
        instance_url: str,
        access_token: str,
        *,
        limit: int = 5,
        max_id: Optional[str] = None,
        since_id: Optional[str] = None,
    ) -> List[Dict[str, Any]]:
        body: Dict[str, Any] = {"limit": max(1, min(40, int(limit)))}
        if max_id:
            body["untilId"] = max_id
        if since_id:
            body["sinceId"] = since_id
        payload = await self._post(
            instance_url,
            "/api/notes/timeline",
            access_token=access_token,
            json_body=body,
        )
        if not isinstance(payload, list):
            return []
        return [
            normalize_misskey_note(item, instance_url)
            for item in payload
            if isinstance(item, dict)
        ]

    # ---------- Notes & Actions ----------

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
            "visibility": UNIFIED_TO_MISSKEY_VIS.get(visibility, "public"),
        }
        if status:
            body["text"] = status
        if in_reply_to_id:
            body["replyId"] = in_reply_to_id
        if spoiler_text:
            body["cw"] = spoiler_text
        if media_ids:
            body["fileIds"] = media_ids

        payload = await self._post(
            instance_url,
            "/api/notes/create",
            access_token=access_token,
            json_body=body,
        )
        created = payload.get("createdNote") if isinstance(payload, dict) else None
        note_obj = created if isinstance(created, dict) else (payload if isinstance(payload, dict) else {})
        return normalize_misskey_note(note_obj, instance_url)

    async def delete_status(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/notes/delete",
            access_token=access_token,
            json_body={"noteId": status_id},
        )
        return {"id": status_id}

    async def favourite(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/notes/reactions/create",
            access_token=access_token,
            json_body={"noteId": status_id, "reaction": "❤️"},
        )
        return {"id": status_id, "favourited": True}

    async def unfavourite(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/notes/reactions/delete",
            access_token=access_token,
            json_body={"noteId": status_id},
        )
        return {"id": status_id, "favourited": False}

    async def reblog(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/notes/create",
            access_token=access_token,
            json_body={"renoteId": status_id},
        )
        return {"id": status_id, "reblogged": True}

    async def unreblog(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/notes/unrenote",
            access_token=access_token,
            json_body={"noteId": status_id},
        )
        return {"id": status_id, "reblogged": False}

    async def bookmark(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/notes/favorites/create",
            access_token=access_token,
            json_body={"noteId": status_id},
        )
        return {"id": status_id, "bookmarked": True}

    async def unbookmark(
        self, instance_url: str, access_token: str, status_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/notes/favorites/delete",
            access_token=access_token,
            json_body={"noteId": status_id},
        )
        return {"id": status_id, "bookmarked": False}

    # ---------- Following & Requests ----------

    async def follow_account(
        self, instance_url: str, access_token: str, account_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/following/create",
            access_token=access_token,
            json_body={"userId": account_id},
        )
        return {"following": True}

    async def unfollow_account(
        self, instance_url: str, access_token: str, account_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/following/delete",
            access_token=access_token,
            json_body={"userId": account_id},
        )
        return {"following": False}

    async def accept_follow_request(
        self, instance_url: str, access_token: str, account_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/following/requests/accept",
            access_token=access_token,
            json_body={"userId": account_id},
        )
        return {}

    async def reject_follow_request(
        self, instance_url: str, access_token: str, account_id: str
    ) -> Dict[str, Any]:
        await self._post(
            instance_url,
            "/api/following/requests/reject",
            access_token=access_token,
            json_body={"userId": account_id},
        )
        return {}

    # ---------- Drive Upload ----------

    async def upload_media(
        self,
        instance_url: str,
        access_token: str,
        *,
        data: bytes,
        filename: str,
        content_type: str = "application/octet-stream",
        description: Optional[str] = None,
    ) -> Dict[str, Any]:
        form = aiohttp.FormData()
        form.add_field("i", access_token)
        form.add_field("file", data, filename=filename, content_type=content_type)
        form.add_field("name", filename)
        if description:
            form.add_field("comment", description)

        payload = await self._post(
            instance_url,
            "/api/drive/files/create",
            data=form,
        )
        return payload if isinstance(payload, dict) else {}

    # ---------- WebSocket Streaming ----------

    def open_stream(
        self,
        instance_url: str,
        access_token: str,
        *,
        heartbeat: float = 30.0,
    ) -> aiohttp.client._WSRequestContextManager:
        ws_base = derive_default_streaming_url(instance_url).rstrip("/")
        ws_url = f"{ws_base}/streaming?{urlencode({'i': access_token})}"
        return self.session.ws_connect(
            ws_url,
            heartbeat=heartbeat,
            autoping=True,
            timeout=aiohttp.ClientWSTimeout(ws_close=10.0),
        )

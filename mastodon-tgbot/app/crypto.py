from __future__ import annotations

import base64
import hashlib

from cryptography.fernet import Fernet, InvalidToken

ENC_PREFIX = "enc:v1:"


class TokenCipher:
    """Optional Fernet cipher for Mastodon tokens stored in SQLite."""

    def __init__(self, secret: str | None = None) -> None:
        self._fernet: Fernet | None = None
        if secret:
            digest = hashlib.sha256(secret.encode("utf-8")).digest()
            fernet_key = base64.urlsafe_b64encode(digest)
            self._fernet = Fernet(fernet_key)

    @property
    def enabled(self) -> bool:
        return self._fernet is not None

    def encrypt(self, plaintext: str) -> str:
        if not self._fernet:
            return plaintext
        if plaintext.startswith(ENC_PREFIX):
            return plaintext
        token = self._fernet.encrypt(plaintext.encode("utf-8")).decode("ascii")
        return f"{ENC_PREFIX}{token}"

    def decrypt(self, stored: str) -> str:
        if not stored.startswith(ENC_PREFIX):
            return stored
        if not self._fernet:
            raise ValueError("Token is encrypted in database, but ENCRYPTION_KEY is not configured")
        raw = stored[len(ENC_PREFIX) :]
        try:
            return self._fernet.decrypt(raw.encode("ascii")).decode("utf-8")
        except InvalidToken as exc:
            raise ValueError("Failed to decrypt Mastodon token: invalid ENCRYPTION_KEY") from exc

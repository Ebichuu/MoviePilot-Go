#!/usr/bin/env python3
"""
MoviePilot V2 Identity & Auth HTTP API Differential Parity Probe
(tools/v2-parity/probe_api_users.py)

Mounts REAL MoviePilot V2 FastAPI routers (login, auth, user, mfa) over an
isolated temporary CONFIG_DIR and SQLite database, seeds identical initial
users, replays the HTTP request sequence provided on stdin via Starlette/FastAPI
`TestClient`, and emits structured JSON responses plus a post-run SQLite DB
state snapshot on stdout so Go can diff V2 vs `httpapi.NewRouter` side-by-side.
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import hmac
import importlib.abc
import importlib.machinery
import io
import json
import os
import re
import shutil
import socket
import struct
import sys
import tempfile
import time
import traceback
import types
from pathlib import Path
from typing import Any, Dict, List, Optional


class _OptionalDummy:
    def __init__(self, *_args: Any, **_kwargs: Any) -> None:
        pass

    def __call__(self, *_args: Any, **_kwargs: Any) -> Any:
        return None

    def __getattr__(self, _item: str) -> "_OptionalDummy":
        return self


class _OptionalStubModule(types.ModuleType):
    def __init__(self, name: str) -> None:
        super().__init__(name)
        self.__path__ = []

    def __getattr__(self, item: str) -> Any:
        if item.startswith("__") and item.endswith("__"):
            raise AttributeError(item)
        return _OptionalDummy


class _OptionalPrefixFinder(importlib.abc.MetaPathFinder, importlib.abc.Loader):
    def __init__(self, prefixes: List[str]) -> None:
        self.prefixes = list(prefixes)

    def find_spec(self, fullname: str, path: Any = None, target: Any = None):
        if any(fullname == p or fullname.startswith(p + ".") for p in self.prefixes):
            return importlib.machinery.ModuleSpec(fullname, self, is_package=True)
        return None

    def create_module(self, spec: importlib.machinery.ModuleSpec) -> types.ModuleType:
        return _OptionalStubModule(spec.name)

    def exec_module(self, module: types.ModuleType) -> None:
        pass


def _install_offline_network_guard() -> None:
    for key in (
        "HTTP_PROXY",
        "HTTPS_PROXY",
        "ALL_PROXY",
        "http_proxy",
        "https_proxy",
        "all_proxy",
        "PROXY_HOST",
    ):
        os.environ.pop(key, None)

    allowed = {"127.0.0.1", "::1", "localhost", "0.0.0.0", "::", ""}
    real_getaddrinfo = socket.getaddrinfo

    def _guarded_getaddrinfo(host: Any, *args: Any, **kwargs: Any):
        host_str = (
            host.decode("utf-8", errors="ignore")
            if isinstance(host, (bytes, bytearray))
            else str(host or "")
        )
        if host_str not in allowed:
            raise OSError(f"offline parity probe blocked outbound DNS lookup: {host_str}")
        return real_getaddrinfo(host, *args, **kwargs)

    socket.getaddrinfo = _guarded_getaddrinfo


def _install_missing_optional_stubs() -> None:
    missing_prefixes: List[str] = []
    optional_checks = [
        ("pillow_avif", "pillow_avif"),
        ("PIL", "PIL"),
        ("pyvirtualdisplay", "pyvirtualdisplay"),
        ("langchain", "app.agent"),
    ]
    for pkg_name, stub_prefix in optional_checks:
        try:
            __import__(pkg_name)
        except ImportError:
            missing_prefixes.append(stub_prefix)

    if missing_prefixes:
        sys.meta_path.insert(0, _OptionalPrefixFinder(missing_prefixes))


def _totp_at(secret: str, counter: int) -> str:
    padded = secret.strip().upper()
    rem = len(padded) % 8
    if rem:
        padded += "=" * (8 - rem)
    key = base64.b32decode(padded, casefold=True)
    msg = struct.pack(">Q", counter)
    digest = hmac.new(key, msg, hashlib.sha1).digest()
    offset = digest[-1] & 0x0F
    code = (
        ((digest[offset] & 0x7F) << 24)
        | (digest[offset + 1] << 16)
        | (digest[offset + 2] << 8)
        | digest[offset + 3]
    ) % 1_000_000
    return f"{code:06d}"


def _b64url(data: bytes) -> str:
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode("ascii")


class _SyntheticAuthenticator:
    """Pure-Python ECDSA P-256 WebAuthn software authenticator for live PassKey parity."""

    def __init__(self, rp_id: str, origin: str) -> None:
        from cryptography.hazmat.primitives.asymmetric import ec

        self.rp_id = rp_id
        self.origin = origin
        self.private_key = ec.generate_private_key(ec.SECP256R1())
        self.cred_id = os.urandom(16)
        self.sign_count = 0

    def build_registration_credential(self, challenge: str) -> Dict[str, Any]:
        import cbor2

        client_data = json.dumps(
            {
                "type": "webauthn.create",
                "challenge": challenge,
                "origin": self.origin,
            },
            separators=(",", ":"),
        ).encode("utf-8")

        pub_nums = self.private_key.public_key().public_numbers()
        x_bytes = pub_nums.x.to_bytes(32, "big")
        y_bytes = pub_nums.y.to_bytes(32, "big")
        cose_key = cbor2.dumps({1: 2, 3: -7, -1: 1, -2: x_bytes, -3: y_bytes})

        rp_hash = hashlib.sha256(self.rp_id.encode("utf-8")).digest()
        # Flags: UP (0x01) | UV (0x04) | AT (0x40) = 0x45
        auth_data = (
            rp_hash
            + bytes([0x45])
            + struct.pack(">I", self.sign_count)
            + (b"\x00" * 16)
            + struct.pack(">H", len(self.cred_id))
            + self.cred_id
            + cose_key
        )
        att_obj = cbor2.dumps(
            {
                "fmt": "none",
                "attStmt": {},
                "authData": auth_data,
            }
        )
        cred_id_b64 = _b64url(self.cred_id)
        return {
            "id": cred_id_b64,
            "rawId": cred_id_b64,
            "type": "public-key",
            "response": {
                "clientDataJSON": _b64url(client_data),
                "attestationObject": _b64url(att_obj),
                "transports": ["internal"],
            },
        }

    def build_assertion_credential(
        self, challenge: str, user_handle: bytes
    ) -> Dict[str, Any]:
        from cryptography.hazmat.primitives import hashes
        from cryptography.hazmat.primitives.asymmetric import ec

        self.sign_count += 1
        client_data = json.dumps(
            {
                "type": "webauthn.get",
                "challenge": challenge,
                "origin": self.origin,
            },
            separators=(",", ":"),
        ).encode("utf-8")
        client_data_hash = hashlib.sha256(client_data).digest()
        rp_hash = hashlib.sha256(self.rp_id.encode("utf-8")).digest()
        # Flags: UP (0x01) | UV (0x04) = 0x05
        auth_data = rp_hash + bytes([0x05]) + struct.pack(">I", self.sign_count)
        sig = self.private_key.sign(
            auth_data + client_data_hash, ec.ECDSA(hashes.SHA256())
        )
        cred_id_b64 = _b64url(self.cred_id)
        return {
            "id": cred_id_b64,
            "rawId": cred_id_b64,
            "type": "public-key",
            "response": {
                "authenticatorData": _b64url(auth_data),
                "clientDataJSON": _b64url(client_data),
                "signature": _b64url(sig),
                "userHandle": _b64url(user_handle),
            },
        }


def _bootstrap_v2_env(
    v2_root: Path, api_token: str, app_domain: str, seed_users: List[Dict[str, Any]]
) -> tuple[str, str]:
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-users-probe-cfg-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["API_TOKEN"] = api_token
    os.environ["APP_DOMAIN"] = app_domain
    os.environ["WALLPAPER"] = ""

    _install_offline_network_guard()
    _install_missing_optional_stubs()

    # Always provide a deterministic offline SitesHelper stub (closed-source module in V2).
    if "app.helper.sites" not in sys.modules:
        stub = types.ModuleType("app.helper.sites")

        class _SitesHelperStub:
            auth_level = 1
            auth_version = ""
            indexer_version = ""

            def get_indexers(self):
                return []

            def get_indexer(self, *_args, **_kwargs):
                return None

            def get_authsites(self):
                return []

            def get_indexsites(self):
                return []

            def check(self, *_args, **_kwargs):
                return False, "stub"

            def check_user(self, *_args, **_kwargs):
                return False, "stub"

        stub.SitesHelper = _SitesHelperStub
        sys.modules["app.helper.sites"] = stub

    from app.db.init import init_db

    init_db()

    from app.core.config import settings
    from app.core.module import ModuleManager
    from app.core.plugin import PluginManager
    from app.core.security import get_password_hash
    from app.db import SessionFactory
    from app.db.models.user import User

    settings.API_TOKEN = api_token
    settings.APP_DOMAIN = app_domain
    settings.WALLPAPER = ""
    settings.AUXILIARY_AUTH_ENABLE = False

    mm = ModuleManager()
    mm._modules = {}
    mm._running_modules = {}

    # Keep PluginManager offline & empty for deterministic auth/providers parity.
    PluginManager.get_plugin_auth_providers = lambda self: []

    with SessionFactory() as db:
        db.query(User).delete()
        db.commit()
        for item in seed_users:
            user = User(
                name=str(item["name"]),
                email=item.get("email"),
                hashed_password=get_password_hash(str(item["password"])),
                is_active=bool(item.get("is_active", True)),
                is_superuser=bool(item.get("is_superuser", False)),
                is_otp=bool(item.get("is_otp", False)),
                otp_secret=item.get("otp_secret"),
                permissions=dict(item.get("permissions") or {}),
                settings=dict(item.get("settings") or {}),
            )
            db.add(user)
        db.commit()

    version = ""
    version_py = v2_root / "version.py"
    if version_py.exists():
        ns: Dict[str, Any] = {}
        try:
            exec(version_py.read_text(encoding="utf-8"), ns)
            version = str(ns.get("APP_VERSION", ""))
        except Exception:
            version = ""

    return version, tmp_cfg


def _build_v2_users_app() -> Any:
    from fastapi import APIRouter

    from app.api.apiv2_utils import API_V2_STR
    from app.api.endpoints import auth, login, mfa, system, user
    from app.core.config import settings
    from app.factory import create_app

    target_app = create_app()
    subset_v1 = APIRouter()
    subset_v1.include_router(login.router, prefix="/login", tags=["login"])
    subset_v1.include_router(auth.router, prefix="/auth", tags=["auth"])
    subset_v1.include_router(user.router, prefix="/user", tags=["user"])
    subset_v1.include_router(mfa.router, prefix="/mfa", tags=["user"])
    subset_v1.include_router(system.router, prefix="/system", tags=["system"])

    target_app.include_router(subset_v1, prefix=settings.API_V1_STR)
    target_app.include_router(subset_v1, prefix=API_V2_STR)
    return target_app


def _shutdown_v2(tmp_cfg: Optional[str]) -> None:
    try:
        from app.helper.thread import ThreadHelper

        helper = ThreadHelper.get_existing_instance()
        if helper is not None:
            helper.shutdown()
    except Exception:
        pass
    try:
        from app.helper.message import stop_message

        stop_message()
    except Exception:
        pass
    try:
        from app.log import LoggerManager

        LoggerManager.shutdown()
    except Exception:
        pass
    try:
        import app.db as db_mod

        if hasattr(db_mod, "Engine"):
            db_mod.Engine.dispose()
        if hasattr(db_mod, "AsyncEngine"):
            import asyncio

            try:
                asyncio.run(db_mod.AsyncEngine.dispose())
            except Exception:
                pass
    except Exception:
        pass
    if tmp_cfg:
        shutil.rmtree(tmp_cfg, ignore_errors=True)


def _lookup_json_path(obj: Any, path: str) -> Any:
    cur = obj
    for part in path.split("."):
        if isinstance(cur, dict):
            cur = cur.get(part)
        elif isinstance(cur, list):
            try:
                cur = cur[int(part)]
            except Exception:
                return None
        else:
            return None
    return cur


_VAR_RE = re.compile(r"\{\{([a-zA-Z0-9_]+)\}\}")


def _safe_totp_slot() -> int:
    # V2's pyotp.TOTP.verify() uses valid_window=0 (exact 30s slot).
    # Avoid generating a code in the final 3s of a slot so request handling cannot straddle a tick.
    now = time.time()
    rem = 30.0 - (now % 30.0)
    if rem <= 3.0:
        time.sleep(rem + 0.15)
        now = time.time()
    return int(now) // 30


def _resolve_template(text: str, variables: Dict[str, Any]) -> str:
    def _sub(match: re.Match[str]) -> str:
        name = match.group(1)
        if name == "totp_prev":
            secret = str(variables.get("otp_secret") or "")
            return _totp_at(secret, _safe_totp_slot() - 1) if secret else ""
        if name == "totp_now":
            secret = str(variables.get("otp_secret") or "")
            return _totp_at(secret, _safe_totp_slot()) if secret else ""
        if name == "otp_user_totp_now":
            secret = str(variables.get("seed_otp_secret") or "")
            return _totp_at(secret, _safe_totp_slot()) if secret else ""
        val = variables.get(name)
        return "" if val is None else str(val)

    return _VAR_RE.sub(_sub, text)


def _snapshot_db_state() -> Dict[str, Any]:
    from app.db import SessionFactory
    from app.db.models.passkey import PassKey
    from app.db.models.user import User
    from app.db.models.userconfig import UserConfig

    users_out: List[Dict[str, Any]] = []
    configs_out: Dict[str, Dict[str, Any]] = {}
    passkeys_by_user: Dict[str, int] = {}

    with SessionFactory() as db:
        id_to_name: Dict[int, str] = {}
        for u in db.query(User).order_by(User.id.asc()).all():
            id_to_name[u.id] = u.name
            users_out.append(
                {
                    "name": u.name,
                    "is_active": bool(u.is_active),
                    "is_superuser": bool(u.is_superuser),
                    "is_otp": bool(u.is_otp),
                    "has_avatar": bool(u.avatar),
                    "permissions": dict(u.permissions or {}),
                }
            )
        for pk in db.query(PassKey).all():
            uname = id_to_name.get(pk.user_id, str(pk.user_id))
            passkeys_by_user[uname] = passkeys_by_user.get(uname, 0) + 1
        for cfg in db.query(UserConfig).all():
            bucket = configs_out.setdefault(cfg.username, {})
            bucket[cfg.key] = cfg.value

    return {
        "users": users_out,
        "passkey_counts": passkeys_by_user,
        "user_configs": configs_out,
    }


def _execute_requests(
    fastapi_app: Any, requests: List[Dict[str, Any]]
) -> tuple[Dict[str, Any], Dict[str, Any]]:
    from fastapi.testclient import TestClient

    from app.core.auth import create_plugin_auth_ticket
    from app.core.config import settings
    from app.db import SessionFactory
    from app.db.models.user import User
    from app.helper.image import WallpaperHelper

    client = TestClient(fastapi_app, raise_server_exceptions=False)
    results: Dict[str, Any] = {}
    variables: Dict[str, Any] = {}
    authenticator = _SyntheticAuthenticator(rp_id="localhost", origin="http://localhost")

    # Populate initial seeded user IDs and OTP secrets into variables
    def _refresh_user_ids() -> None:
        with SessionFactory() as db:
            for u in db.query(User).all():
                variables[f"id_{u.name}"] = u.id
                if u.is_otp and u.otp_secret:
                    variables["seed_otp_secret"] = u.otp_secret

    _refresh_user_ids()

    for req in requests:
        req_id = req["id"]
        method = str(req.get("method") or "GET").upper()
        # Keep each request stateless (like Go httptest.NewRequest) so Set-Cookie
        # issuance on login/passkey-auth is not suppressed by a cached client cookie jar.
        client.cookies.clear()

        # Optional wallpaper configuration toggle
        if "wallpaper_mode" in req and req["wallpaper_mode"] is not None:
            settings.WALLPAPER = str(req["wallpaper_mode"])
            if "customize_wallpaper_url" in req and req["customize_wallpaper_url"] is not None:
                settings.CUSTOMIZE_WALLPAPER_API_URL = str(req["customize_wallpaper_url"])
            wp = WallpaperHelper()
            for fn_name in (
                "get_tmdb_wallpaper",
                "get_tmdb_wallpapers",
                "get_bing_wallpaper",
                "get_bing_wallpapers",
                "get_mediaserver_wallpaper",
                "get_mediaserver_wallpapers",
                "get_customize_wallpaper",
                "get_customize_wallpapers",
            ):
                fn = getattr(wp, fn_name, None)
                if fn is not None and hasattr(fn, "cache_clear"):
                    fn.cache_clear()

        # Optional pre-hook: issue plugin auth ticket for a user
        ticket_user = req.get("issue_ticket_for_user")
        if ticket_user:
            with SessionFactory() as db:
                u = db.query(User).filter(User.name == str(ticket_user)).first()
                if u is not None:
                    var_name = str(req.get("ticket_var") or "issued_ticket")
                    variables[var_name] = create_plugin_auth_ticket(
                        user_id=u.id, provider_id="parity-sso"
                    )

        # Optional pre-hook: build synthetic WebAuthn registration/assertion credential
        passkey_action = req.get("passkey_build")
        if passkey_action == "register":
            raw_opts = str(variables.get("pk_reg_options") or "{}")
            challenge = json.loads(raw_opts).get("challenge", "")
            cred = authenticator.build_registration_credential(challenge)
            variables["pk_reg_credential_json"] = json.dumps(cred, separators=(",", ":"))
        elif passkey_action == "authenticate":
            raw_opts = str(variables.get("pk_auth_options") or "{}")
            challenge = json.loads(raw_opts).get("challenge", "")
            uid_str = str(variables.get("id_alice") or "2").encode("utf-8")
            cred = authenticator.build_assertion_credential(challenge, uid_str)
            variables["pk_auth_credential_json"] = json.dumps(cred, separators=(",", ":"))

        path = _resolve_template(str(req.get("path") or "/"), variables)
        headers = {
            k: _resolve_template(str(v), variables)
            for k, v in (req.get("headers") or {}).items()
        }

        multipart_spec = req.get("multipart_file")
        if multipart_spec:
            field_name = str(multipart_spec.get("field") or "file")
            file_name = str(multipart_spec.get("filename") or "avatar.png")
            content_type = str(multipart_spec.get("content_type") or "image/png")
            content_bytes = base64.b64decode(str(multipart_spec.get("content_base64") or ""))
            resp = client.request(
                method,
                path,
                headers=headers,
                files={field_name: (file_name, content_bytes, content_type)},
            )
        else:
            body_text = req.get("body")
            body_b64 = req.get("body_base64") or ""
            body_bytes: Optional[bytes] = None
            if body_text is not None:
                body_bytes = _resolve_template(str(body_text), variables).encode("utf-8")
            elif body_b64:
                body_bytes = base64.b64decode(body_b64)
            resp = client.request(method, path, headers=headers, content=body_bytes)

        content_type = resp.headers.get("content-type", "")
        resp_body_text = resp.text
        parsed_json: Any = None
        is_json = False
        if resp_body_text.strip():
            try:
                parsed_json = resp.json()
                is_json = True
            except Exception:
                is_json = False

        # Capture response fields into variables
        captures = req.get("capture") or {}
        if is_json and captures:
            for var_name, json_path in captures.items():
                val = _lookup_json_path(parsed_json, str(json_path))
                if val is not None:
                    variables[str(var_name)] = val

        # Refresh user IDs after user creation/mutation
        if path.startswith("/api/v1/user") and method in ("POST", "PUT", "DELETE"):
            _refresh_user_ids()

        set_cookies = resp.headers.get_list("set-cookie")
        has_resource_cookie = any(c.startswith("MoviePilot=") for c in set_cookies)

        results[req_id] = {
            "status_code": int(resp.status_code),
            "content_type": content_type,
            "body_text": resp_body_text,
            "is_json": is_json,
            "json": parsed_json,
            "headers": {
                "x-mfa-required": resp.headers.get("x-mfa-required", ""),
                "has_resource_cookie": has_resource_cookie,
            },
        }

    return results, _snapshot_db_state()


def main() -> int:
    parser = argparse.ArgumentParser(
        description="MoviePilot V2 Users/MFA/Login/Auth HTTP API differential parity probe"
    )
    parser.add_argument("--v2-root", required=True, help="Path to local moviepilot_v2 checkout")
    args = parser.parse_args()

    raw_stdin = sys.stdin.read()
    payload = json.loads(raw_stdin) if raw_stdin.strip() else {}

    real_stdout = sys.stdout
    captured_out = io.StringIO()
    sys.stdout = captured_out
    tmp_cfg: Optional[str] = None
    try:
        v2_root = Path(args.v2_root)
        if not v2_root.is_dir():
            raise FileNotFoundError(f"v2 root directory not found: {v2_root}")

        api_token = str(payload.get("api_token") or "parity-api-token")
        app_domain = str(payload.get("app_domain") or "http://localhost")
        seed_users = list(payload.get("seed_users") or [])
        v2_version, tmp_cfg = _bootstrap_v2_env(v2_root, api_token, app_domain, seed_users)
        fastapi_app = _build_v2_users_app()
        results, db_snapshot = _execute_requests(fastapi_app, payload.get("requests") or [])
        response = {
            "ok": True,
            "v2_version": v2_version,
            "python_version": sys.version.split()[0],
            "results": results,
            "db_snapshot": db_snapshot,
        }
    except Exception as exc:
        response = {
            "ok": False,
            "error": f"{type(exc).__name__}: {exc}",
            "traceback": traceback.format_exc(),
            "captured_stdout": captured_out.getvalue(),
        }
    finally:
        _shutdown_v2(tmp_cfg)
        sys.stdout = real_stdout

    real_stdout.write(json.dumps(response, ensure_ascii=False))
    real_stdout.flush()
    return 0 if response.get("ok") else 1


if __name__ == "__main__":
    raise SystemExit(main())

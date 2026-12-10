#!/usr/bin/env python3
"""
MoviePilot V2 Message / Notification / Webhook & MediaServer API Differential Parity Probe
(tools/v2-parity/probe_api_msg_ms.py)

Mounts REAL MoviePilot V2 FastAPI routers (message, webhook, system, mediaserver)
over an isolated temporary CONFIG_DIR and SQLite database, connects to shared local
fake HTTP servers (Emby, WebPush push-service, Telegram Bot API) on 127.0.0.1,
executes the HTTP requests provided on stdin via FastAPI TestClient, and emits
structured JSON responses + post-run DB/subscription/event state on stdout for Go
differential checks.
"""

from __future__ import annotations

import argparse
import base64
import importlib.abc
import importlib.machinery
import io
import json
import os
import shutil
import socket
import sys
import tempfile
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

    def __or__(self, _other: Any) -> "_OptionalDummy":
        return self

    def __ror__(self, _other: Any) -> "_OptionalDummy":
        return self

    def __getitem__(self, _item: Any) -> "_OptionalDummy":
        return self


class _OptionalStubModule(types.ModuleType):
    def __init__(self, name: str) -> None:
        super().__init__(name)
        self.__path__ = []

    def __getattr__(self, item: str) -> Any:
        if item.startswith("__") and item.endswith("__"):
            raise AttributeError(item)
        return _OptionalDummy()


class _OptionalPrefixFinder(importlib.abc.MetaPathFinder, importlib.abc.Loader):
    """Provides no-op stubs ONLY for optional third-party/agent modules that are
    absent in lightweight parity venvs and unrelated to the tested HTTP routes."""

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
    """Block outbound DNS lookups outside loopback while allowing local fake HTTP servers."""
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


def _install_pywebpush_shim_if_missing() -> None:
    """If pywebpush is not installed in the lightweight parity venv, provide a minimal
    HTTP-backed shim that still POSTs to the local fake WebPush push-service server and
    raises WebPushException(response=resp) on HTTP >= 400 so real V2
    is_webpush_subscription_gone() and global_vars.remove_subscription() execute."""
    try:
        __import__("pywebpush")
        return
    except ImportError:
        pass

    import requests

    mod = types.ModuleType("pywebpush")

    class WebPushException(Exception):
        def __init__(self, message: str = "", response: Any = None) -> None:
            super().__init__(message)
            self.response = response

    def webpush(
        subscription_info: Dict[str, Any],
        data: Optional[str] = None,
        vapid_private_key: Optional[str] = None,
        vapid_claims: Optional[Dict[str, Any]] = None,
        ttl: int = 0,
        headers: Optional[Dict[str, str]] = None,
        **_kwargs: Any,
    ) -> Any:
        endpoint = str((subscription_info or {}).get("endpoint") or "").strip()
        if not endpoint:
            raise WebPushException("missing webpush endpoint")
        req_headers: Dict[str, str] = {
            "TTL": str(ttl),
            "Content-Type": "application/octet-stream",
            "Content-Encoding": "aes128gcm",
        }
        if vapid_private_key:
            req_headers["Authorization"] = "vapid t=parity-shim, k=parity-shim"
        if headers:
            req_headers.update(headers)
        body = data.encode("utf-8") if isinstance(data, str) else (data or b"")
        resp = requests.post(endpoint, data=body, headers=req_headers, timeout=5)
        if resp.status_code >= 400:
            raise WebPushException(f"Push failed: {resp.status_code}", response=resp)
        return resp

    mod.WebPushException = WebPushException
    mod.webpush = webpush
    sys.modules["pywebpush"] = mod


def _install_missing_optional_stubs() -> None:
    _install_pywebpush_shim_if_missing()

    missing_prefixes: List[str] = []
    optional_checks = [
        ("pillow_avif", "pillow_avif"),
        ("PIL", "PIL"),
        ("pyvirtualdisplay", "pyvirtualdisplay"),
        ("langchain", "app.agent"),
        ("docker", "docker"),
        ("telebot", "telebot"),
        ("telegramify_markdown", "telegramify_markdown"),
        ("plexapi", "plexapi"),
    ]
    for pkg_name, stub_prefix in optional_checks:
        try:
            __import__(pkg_name)
        except ImportError:
            missing_prefixes.append(stub_prefix)

    if missing_prefixes:
        sys.meta_path.insert(0, _OptionalPrefixFinder(missing_prefixes))


def _install_sites_helper_stub() -> None:
    if "app.helper.sites" in sys.modules:
        return

    stub = types.ModuleType("app.helper.sites")

    class _SitesHelperStub:
        def __init__(self) -> None:
            self.auth_level = 2
            self.auth_version = ""
            self.indexer_version = ""

        def get_indexers(self) -> List[Dict[str, Any]]:
            return []

        def get_indexer(self, _domain: Optional[str] = None, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            return None

        async def async_get_indexer(self, _domain: Optional[str] = None, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            return None

        def get_authsites(self) -> Dict[str, Any]:
            return {}

        def get_indexsites(self) -> Dict[str, Any]:
            return {}

    stub.SitesHelper = _SitesHelperStub
    sys.modules["app.helper.sites"] = stub


def _bootstrap_v2_env(
    v2_root: Path, payload: Dict[str, Any]
) -> tuple[str, str, List[Dict[str, Any]], List[Dict[str, Any]]]:
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    api_token = str(payload.get("api_token") or "parity-api-token")
    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-api-msg-ms-probe-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["API_TOKEN"] = api_token
    os.environ["COOKIECLOUD_ENABLE_LOCAL"] = "false"

    _install_offline_network_guard()
    _install_missing_optional_stubs()
    _install_sites_helper_stub()

    from app.db.init import init_db

    init_db()

    from app.core.config import settings, global_vars
    from app.core.event import eventmanager
    from app.core.module import ModuleManager
    from app.db import SessionFactory
    from app.db.models.mediaserver import MediaServerItem
    from app.db.models.message import Message
    from app.db.models.user import User
    from app.db.systemconfig_oper import SystemConfigOper
    from app.helper.server import MoviePilotServerHelper
    from app.schemas.types import EventType
    from app.utils.system import SystemUtils

    SystemUtils.is_docker = staticmethod(lambda: False)
    settings.API_TOKEN = api_token
    if payload.get("resource_secret"):
        settings.RESOURCE_SECRET_KEY = str(payload["resource_secret"])
    settings.COOKIECLOUD_ENABLE_LOCAL = False
    if payload.get("webpush_vapid_private_key"):
        settings.VAPID["privateKey"] = str(payload["webpush_vapid_private_key"])
    if payload.get("webpush_vapid_subject"):
        settings.VAPID["subject"] = str(payload["webpush_vapid_subject"])

    # Seed superuser for API_TOKEN / X-API-KEY / JWT auth.
    with SessionFactory() as db:
        existing = db.query(User).filter(User.name == settings.SUPERUSER).first()
        if existing is None:
            db.add(
                User(
                    name=settings.SUPERUSER,
                    email="admin@moviepilot.local",
                    hashed_password="not-used-in-api-token-probe",
                    is_active=True,
                    is_superuser=True,
                )
            )
            db.commit()

    # Clear modules by default so offline runs never hit internet services.
    mm = ModuleManager()
    mm._modules = {}
    mm._running_modules = {}

    async def _no_recognize_share(*_args: Any, **_kwargs: Any) -> None:
        return None

    MoviePilotServerHelper.async_query_recognize_share = staticmethod(_no_recognize_share)

    # Seed SystemConfig entries if provided.
    sys_cfg = SystemConfigOper()
    for key, val in (payload.get("seed_settings") or {}).items():
        sys_cfg.set(key, val)

    # Seed Message rows if provided.
    seed_messages = payload.get("seed_messages") or []
    if seed_messages:
        with SessionFactory() as db:
            for item in seed_messages:
                msg = Message(
                    channel=item.get("channel", ""),
                    source=item.get("source"),
                    mtype=item.get("mtype"),
                    title=item.get("title"),
                    text=item.get("text"),
                    image=item.get("image"),
                    link=item.get("link"),
                    userid=item.get("userid"),
                    reg_time=item.get("reg_time"),
                    action=int(item.get("action", 1)),
                    note=item.get("note") if item.get("note") is not None else {},
                )
                db.add(msg)
            db.commit()

    # Seed MediaServerItem rows if provided.
    seed_ms_items = payload.get("seed_mediaserver_items") or []
    if seed_ms_items:
        with SessionFactory() as db:
            for item in seed_ms_items:
                ms_item = MediaServerItem(
                    server=item.get("server", "emby"),
                    library=item.get("library"),
                    item_id=str(item.get("item_id", "")),
                    item_type=item.get("item_type"),
                    title=item.get("title"),
                    original_title=item.get("original_title"),
                    year=str(item.get("year")) if item.get("year") is not None else None,
                    tmdbid=item.get("tmdbid"),
                    imdbid=item.get("imdbid"),
                    tvdbid=item.get("tvdbid"),
                    path=item.get("path"),
                    seasoninfo=item.get("seasoninfo") or {},
                    note=item.get("note") or {},
                    lst_mod_date=item.get("lst_mod_date"),
                )
                db.add(ms_item)
            db.commit()

    module_kind = str(payload.get("module") or "")
    webhook_events: List[Dict[str, Any]] = []
    incoming_messages: List[Dict[str, Any]] = []

    # Wire REAL EmbyModule pointed at the shared local fake Emby server.
    if payload.get("emby_host"):
        from app.modules.emby import EmbyModule

        emby_mod = EmbyModule()
        emby_mod.init_module()
        mm._modules["EmbyModule"] = emby_mod
        mm._running_modules["EmbyModule"] = emby_mod

    if module_kind == "message_webhook":
        # Clear any pre-existing global_vars webpush subscriptions.
        for sub in list(global_vars.get_subscriptions() or []):
            global_vars.remove_subscription(sub)

        # Wire REAL JellyfinModule if configured in MediaServers.
        if payload.get("jellyfin_host"):
            from app.modules.jellyfin import JellyfinModule

            jf_mod = JellyfinModule()
            jf_mod.init_module()
            mm._modules["JellyfinModule"] = jf_mod
            mm._running_modules["JellyfinModule"] = jf_mod

        # Wire REAL Plex webhook parser if Plex config is present (plexapi may be stubbed
        # in minimal venvs, so PlexModule.webhook_parser still runs real Plex.get_webhook_message).
        if payload.get("plex_host"):
            from app.modules.plex import PlexModule
            from app.modules.plex.plex import Plex
            from app.schemas import MediaServerConf

            plex_mod = PlexModule()
            plex_inst = Plex.__new__(Plex)
            plex_inst._host = str(payload["plex_host"]).rstrip("/") + "/"
            plex_inst._playhost = plex_inst._host
            plex_inst._token = "plex-parity-token"
            plex_inst._plex = None
            plex_conf = MediaServerConf(
                name="HomePlex",
                type="plex",
                enabled=True,
                config={"host": plex_inst._host, "token": "plex-parity-token"},
            )
            plex_mod._service_name = "plex"
            plex_mod._configs = {"HomePlex": plex_conf}
            plex_mod._instances = {"HomePlex": plex_inst}
            mm._modules["PlexModule"] = plex_mod
            mm._running_modules["PlexModule"] = plex_mod

        # Wire REAL TelegramModule.message_parser (bypassing TeleBot polling threads).
        if payload.get("telegram_source"):
            from app.modules.telegram import TelegramModule
            from app.schemas import NotificationConf

            tg_source = str(payload["telegram_source"])
            tg_mod = TelegramModule()
            tg_conf = NotificationConf(
                name=tg_source,
                type="telegram",
                enabled=True,
                config={"TELEGRAM_TOKEN": "123456:PARITY-TG-TOKEN", "TELEGRAM_CHAT_ID": "987654321"},
            )
            tg_mod._service_name = "telegram"
            tg_mod._configs = {tg_source: tg_conf}
            tg_mod._instances = {tg_source: None}
            mm._modules["TelegramModule"] = tg_mod
            mm._running_modules["TelegramModule"] = tg_mod

        # Observe WebhookMessage events emitted by WebhookChain().message(...).
        real_send_event = eventmanager.send_event

        def _observed_send_event(etype: Any, data: Any = None, *args: Any, **kwargs: Any):
            if etype == EventType.WebhookMessage and data is not None:
                d = data.model_dump() if hasattr(data, "model_dump") else (data if isinstance(data, dict) else {})
                webhook_events.append(
                    {
                        "channel": str(d.get("channel") or ""),
                        "event": str(d.get("event") or ""),
                        "item_name": str(d.get("item_name") or ""),
                        "item_type": str(d.get("item_type") or ""),
                        "user_name": str(d.get("user_name") or ""),
                        "server_name": str(d.get("server_name") or ""),
                    }
                )
            return real_send_event(etype, data, *args, **kwargs)

        eventmanager.send_event = _observed_send_event

        # Observe MessageChain.handle_message to avoid triggering outbound search/AI/TMDB
        # while still recording user messages via real MessageChain._record_user_message.
        from app.chain.message import MessageChain

        def _offline_handle_message(
            self_chain,
            channel,
            source,
            userid,
            username,
            text,
            original_message_id=None,
            original_chat_id=None,
            images=None,
            audio_refs=None,
            files=None,
            reply_to_message_id=None,
        ) -> None:
            incoming_messages.append(
                {
                    "channel": channel.value if hasattr(channel, "value") else str(channel or ""),
                    "source": str(source or ""),
                    "userid": str(userid or ""),
                    "username": str(username or ""),
                    "text": str(text or ""),
                }
            )
            if text and not str(text).startswith("CALLBACK:"):
                self_chain._record_user_message(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    text=text,
                )

        MessageChain.handle_message = _offline_handle_message

    version = ""
    version_py = v2_root / "version.py"
    if version_py.exists():
        ns: Dict[str, Any] = {}
        try:
            exec(version_py.read_text(encoding="utf-8"), ns)
            version = str(ns.get("APP_VERSION", ""))
        except Exception:
            version = ""

    return version, tmp_cfg, webhook_events, incoming_messages


def _build_v2_fastapi_app(module_kind: str) -> tuple[Any, str]:
    from fastapi import APIRouter
    from app.core.config import settings
    from app.factory import create_app
    from app.api.apiv2_utils import API_V2_STR

    target_app = create_app()
    subset_v1 = APIRouter()

    if module_kind == "mediaserver":
        from app.api.endpoints import mediaserver

        subset_v1.include_router(mediaserver.router, prefix="/mediaserver", tags=["mediaserver"])
        router_mode = "mediaserver_router"
    else:
        from app.api.endpoints import message, system, webhook

        subset_v1.include_router(message.router, prefix="/message", tags=["message"])
        subset_v1.include_router(webhook.router, prefix="/webhook", tags=["webhook"])
        subset_v1.include_router(system.router, prefix="/system", tags=["system"])
        router_mode = "message_webhook_routers"

    target_app.include_router(subset_v1, prefix=settings.API_V1_STR)
    target_app.include_router(subset_v1, prefix=API_V2_STR)
    return target_app, router_mode


def _execute_requests(fastapi_app: Any, requests: List[Dict[str, Any]]) -> Dict[str, Any]:
    from fastapi.testclient import TestClient

    client = TestClient(fastapi_app, raise_server_exceptions=False)
    results: Dict[str, Any] = {}

    for req in requests:
        req_id = req["id"]
        method = str(req.get("method") or "GET").upper()
        path = str(req.get("path") or "/")
        headers = dict(req.get("headers") or {})
        body_b64 = req.get("body_base64") or ""
        body_bytes = base64.b64decode(body_b64) if body_b64 else None

        resp = client.request(method, path, headers=headers, content=body_bytes)
        content_type = resp.headers.get("content-type", "")
        body_text = resp.text
        parsed_json: Any = None
        is_json = False
        if body_text.strip():
            try:
                parsed_json = resp.json()
                is_json = True
            except Exception:
                is_json = False

        results[req_id] = {
            "status_code": int(resp.status_code),
            "content_type": content_type,
            "body_text": body_text,
            "is_json": is_json,
            "json": parsed_json,
        }

    return results


def _collect_state(
    payload: Dict[str, Any],
    webhook_events: List[Dict[str, Any]],
    incoming_messages: List[Dict[str, Any]],
) -> Dict[str, Any]:
    from app.core.config import global_vars
    from app.db import SessionFactory
    from app.db.models.message import Message
    from app.db.systemconfig_oper import SystemConfigOper

    sys_cfg = SystemConfigOper()
    settings_out: Dict[str, Any] = {}
    for key in payload.get("inspect_settings") or []:
        settings_out[key] = sys_cfg.get(key)

    subs_out = [
        str(sub.get("endpoint") or "")
        for sub in (global_vars.get_subscriptions() or [])
        if isinstance(sub, dict)
    ]

    messages_out: List[Dict[str, Any]] = []
    with SessionFactory() as db:
        rows = db.query(Message).order_by(Message.reg_time.desc(), Message.id.desc()).all()
        for row in rows:
            messages_out.append(row.to_dict())

    return {
        "settings": settings_out,
        "webpush_endpoints": subs_out,
        "messages": messages_out,
        "webhook_events": list(webhook_events),
        "incoming_messages": list(incoming_messages),
    }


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
    except Exception:
        pass
    if tmp_cfg:
        shutil.rmtree(tmp_cfg, ignore_errors=True)


def main() -> int:
    parser = argparse.ArgumentParser(
        description="MoviePilot V2 Message/Webhook & MediaServer API differential parity probe"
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

        v2_version, tmp_cfg, webhook_events, incoming_messages = _bootstrap_v2_env(v2_root, payload)
        fastapi_app, router_mode = _build_v2_fastapi_app(str(payload.get("module") or ""))
        results = _execute_requests(fastapi_app, payload.get("requests") or [])
        state = _collect_state(payload, webhook_events, incoming_messages)
        response = {
            "ok": True,
            "v2_version": v2_version,
            "python_version": sys.version.split()[0],
            "router_mode": router_mode,
            "results": results,
            "state": state,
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

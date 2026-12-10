#!/usr/bin/env python3
"""
MoviePilot V2 HTTP API Differential Parity Probe (tools/v2-parity/probe_api.py)

Mounts REAL MoviePilot V2 FastAPI routers (`app.factory.create_app` / `app.factory.app`
+ `app.startup.routers_initializer.init_routers`, falling back cleanly to mounting the
exact target V2 routers when unrelated optional dependencies such as `python-multipart`
or `langchain` are absent in a lightweight parity venv) over an isolated temporary
CONFIG_DIR and SQLite database, executes the HTTP requests provided on stdin via
Starlette/FastAPI `TestClient`, and emits structured JSON responses on stdout so Go
can compare V2 and Go `httpapi.NewRouter` side-by-side.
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


class _OptionalStubModule(types.ModuleType):
    def __init__(self, name: str) -> None:
        super().__init__(name)
        self.__path__ = []

    def __getattr__(self, item: str) -> Any:
        if item.startswith("__") and item.endswith("__"):
            raise AttributeError(item)
        return _OptionalDummy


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
    """Prevent accidental outbound network calls (TMDB/share servers) during parity probes."""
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
        host_str = host.decode("utf-8", errors="ignore") if isinstance(host, (bytes, bytearray)) else str(host or "")
        if host_str not in allowed:
            raise OSError(f"offline parity probe blocked outbound DNS lookup: {host_str}")
        return real_getaddrinfo(host, *args, **kwargs)

    socket.getaddrinfo = _guarded_getaddrinfo


def _install_missing_optional_stubs() -> None:
    """Stub optional unrelated dependencies only when they are not installed."""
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


def _bootstrap_v2_env(v2_root: Path, api_token: str, cc_auth_header: str) -> tuple[str, str]:
    """Configure isolated CONFIG_DIR + env vars and initialize V2 DB + superuser."""
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-api-probe-cfg-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["API_TOKEN"] = api_token
    os.environ["COOKIECLOUD_AUTH_HEADER"] = cc_auth_header
    os.environ["COOKIECLOUD_ENABLE_LOCAL"] = "false"

    _install_offline_network_guard()
    _install_missing_optional_stubs()

    try:
        from app.testing.bootstrap import prepare_backend

        prepare_backend()
    except ModuleNotFoundError:
        if "app.helper.sites" not in sys.modules:
            stub = types.ModuleType("app.helper.sites")

            class _SitesHelperStub:
                auth_level = 0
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
    from app.db import SessionFactory
    from app.db.models.user import User

    settings.API_TOKEN = api_token
    settings.COOKIECLOUD_AUTH_HEADER = cc_auth_header
    settings.COOKIECLOUD_ENABLE_LOCAL = False
    Path(settings.COOKIE_PATH).mkdir(parents=True, exist_ok=True)

    # Seed the default superuser so API_TOKEN / X-API-KEY auth resolves TokenPayload cleanly.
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

    # Keep external metadata/recognition modules offline so media recognition matches
    # Go's offline Dependencies{Metadata: nil} deterministically with zero internet I/O.
    from app.core.module import ModuleManager
    from app.helper.server import MoviePilotServerHelper

    mm = ModuleManager()
    mm._modules = {}
    mm._running_modules = {}

    async def _no_recognize_share(*_args: Any, **_kwargs: Any) -> None:
        return None

    MoviePilotServerHelper.async_query_recognize_share = staticmethod(_no_recognize_share)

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


def _build_v2_fastapi_app() -> tuple[Any, str]:
    """Mount V2 routers on a real FastAPI app created by `app.factory`."""
    from app.core.config import settings
    from app.factory import app as factory_app
    from app.factory import create_app

    try:
        from app.startup.routers_initializer import init_routers

        init_routers(factory_app)
        return factory_app, "init_routers"
    except Exception:
        # Lightweight parity venvs may omit optional deps required only by unrelated
        # routers (e.g. python-multipart for /login, pyotp for /mfa). Fall back cleanly
        # to a fresh create_app() with the exact same V2 middlewares and target routers.
        target_app = create_app()
        from fastapi import APIRouter

        from app.api.apiv2_utils import API_V2_STR
        from app.api.endpoints import dashboard, media, system, workflow
        from app.api.servarr import arr_router
        from app.api.servcookie import cookie_router

        subset_v1 = APIRouter()
        subset_v1.include_router(system.router, prefix="/system", tags=["system"])
        subset_v1.include_router(workflow.router, prefix="/workflow", tags=["workflow"])
        subset_v1.include_router(media.router, prefix="/media", tags=["media"])
        subset_v1.include_router(dashboard.router, prefix="/dashboard", tags=["dashboard"])

        target_app.include_router(subset_v1, prefix=settings.API_V1_STR)
        target_app.include_router(subset_v1, prefix=API_V2_STR)
        target_app.include_router(arr_router, prefix="/api/v3")
        target_app.include_router(cookie_router, prefix="/cookiecloud")
        return target_app, "target_routers"


def _shutdown_v2(tmp_cfg: Optional[str]) -> None:
    """Release V2 background executors/loggers/DB handles and clean temp CONFIG_DIR."""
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


def _execute_requests(fastapi_app: Any, requests: List[Dict[str, Any]]) -> Dict[str, Any]:
    from fastapi.testclient import TestClient

    from app.core.config import settings

    # raise_server_exceptions=False mirrors a real HTTP server so unhandled server
    # exceptions (such as upstream V2 bugs) are returned as HTTP 500 rather than
    # aborting the entire probe run.
    client = TestClient(fastapi_app, raise_server_exceptions=False)
    results: Dict[str, Any] = {}

    for req in requests:
        req_id = req["id"]
        method = str(req.get("method") or "GET").upper()
        path = str(req.get("path") or "/")
        headers = dict(req.get("headers") or {})
        body_b64 = req.get("body_base64") or ""
        body_bytes = base64.b64decode(body_b64) if body_b64 else None

        cc_toggle = req.get("cookiecloud_local_enabled")
        if cc_toggle is not None:
            settings.COOKIECLOUD_ENABLE_LOCAL = bool(cc_toggle)
            if settings.COOKIECLOUD_ENABLE_LOCAL:
                Path(settings.COOKIE_PATH).mkdir(parents=True, exist_ok=True)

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


def main() -> int:
    parser = argparse.ArgumentParser(description="MoviePilot V2 HTTP API differential parity probe")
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
        cc_auth = str(payload.get("cookiecloud_auth_header") or "cc-parity-secret")
        v2_version, tmp_cfg = _bootstrap_v2_env(v2_root, api_token, cc_auth)
        fastapi_app, router_mode = _build_v2_fastapi_app()
        results = _execute_requests(fastapi_app, payload.get("requests") or [])
        response = {
            "ok": True,
            "v2_version": v2_version,
            "python_version": sys.version.split()[0],
            "router_mode": router_mode,
            "results": results,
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

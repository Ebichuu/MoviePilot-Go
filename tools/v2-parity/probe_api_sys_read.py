#!/usr/bin/env python3
"""
MoviePilot V2 System Remaining Read / Diagnostic / Proxy / SSE API Differential Parity Probe
(tools/v2-parity/probe_api_sys_read.py)

Mounts the REAL MoviePilot V2 FastAPI `system` router over an isolated temporary
CONFIG_DIR and SQLite database, connects to shared local fake HTTP servers on
127.0.0.1 (PNG image server, nettest target server, GitHub releases server),
executes standard and SSE HTTP requests provided on stdin via httpx ASGITransport,
and emits structured JSON responses (including headers and base64 bodies for binary
PNG/ZIP verification) on stdout for Go differential checks.
"""

from __future__ import annotations

import argparse
import asyncio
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
from urllib.parse import quote, urlparse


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


def _install_minimal_pil_fallback() -> None:
    """If Pillow is absent in a lightweight local venv, provide a minimal PIL.Image
    fallback that validates real PNG/JPEG/GIF/WEBP magic bytes (and rejects text/SVG)
    so ImageHelper.get_image_mime_type behaves identically to real Pillow on CI."""
    pil_pkg = types.ModuleType("PIL")
    pil_pkg.__path__ = []
    image_mod = types.ModuleType("PIL.Image")

    class _MinimalImage:
        def __init__(self, fmt: str) -> None:
            self.format = fmt

        def verify(self) -> None:
            return None

        def __enter__(self) -> "_MinimalImage":
            return self

        def __exit__(self, *_exc: Any) -> bool:
            return False

    def _detect_format(raw: bytes) -> Optional[str]:
        if len(raw) >= 8 and raw.startswith(b"\x89PNG\r\n\x1a\n"):
            return "PNG"
        if len(raw) >= 3 and raw.startswith(b"\xff\xd8\xff"):
            return "JPEG"
        if len(raw) >= 6 and (raw.startswith(b"GIF87a") or raw.startswith(b"GIF89a")):
            return "GIF"
        if len(raw) >= 12 and raw[:4] == b"RIFF" and raw[8:12] == b"WEBP":
            return "WEBP"
        return None

    def _open(fp: Any) -> _MinimalImage:
        raw = fp.read() if hasattr(fp, "read") else bytes(fp)
        fmt = _detect_format(raw)
        if not fmt:
            raise ValueError("cannot identify image file")
        return _MinimalImage(fmt)

    image_mod.MIME = {
        "PNG": "image/png",
        "JPEG": "image/jpeg",
        "GIF": "image/gif",
        "WEBP": "image/webp",
    }
    image_mod.open = _open
    pil_pkg.Image = image_mod
    sys.modules["PIL"] = pil_pkg
    sys.modules["PIL.Image"] = image_mod


def _install_missing_optional_stubs() -> None:
    try:
        import PIL  # noqa: F401
    except ImportError:
        _install_minimal_pil_fallback()

    missing_prefixes: List[str] = []
    optional_checks = [
        ("pillow_avif", "pillow_avif"),
        ("pyvirtualdisplay", "pyvirtualdisplay"),
        ("langchain", "app.agent"),
        ("docker", "docker"),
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

        def get_indexer(self, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            return None

    stub.SitesHelper = _SitesHelperStub
    sys.modules["app.helper.sites"] = stub


def _seed_log_files(log_root: Path, log_files: Dict[str, str]) -> None:
    log_root.mkdir(parents=True, exist_ok=True)
    for rel_path, content in (log_files or {}).items():
        target = log_root / rel_path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content, encoding="utf-8")


def _bootstrap_v2_env(v2_root: Path, payload: Dict[str, Any]) -> tuple[str, str, Dict[str, str]]:
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    api_token = str(payload.get("api_token") or "parity-sys-read-api-token")
    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-api-sys-read-probe-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["API_TOKEN"] = api_token
    os.environ["COOKIECLOUD_ENABLE_LOCAL"] = "false"
    os.environ.setdefault("TZ", "Asia/Shanghai")
    if hasattr(os, "environ") and hasattr(sys.modules.get("time", None), "tzset"):
        pass
    import time as _time_mod

    if hasattr(_time_mod, "tzset"):
        _time_mod.tzset()

    _install_offline_network_guard()
    _install_missing_optional_stubs()
    _install_sites_helper_stub()

    from app.db.init import init_db

    init_db()

    from app.chain.media import MediaChain
    from app.core.config import settings
    from app.core.context import MediaInfo
    from app.core.module import ModuleManager
    from app.core.security import create_access_token
    from app.db import SessionFactory
    from app.db.models.user import User
    from app.db.systemconfig_oper import SystemConfigOper
    from app.helper.message import MessageHelper
    from app.helper.progress import ProgressHelper
    from app.helper.server import MoviePilotServerHelper
    from app.schemas.types import MediaType
    from app.utils.http import AsyncRequestUtils

    settings.API_TOKEN = api_token
    settings.COOKIECLOUD_ENABLE_LOCAL = False
    settings.USAGE_STATISTIC_SHARE = False
    settings.GLOBAL_IMAGE_CACHE = True
    settings.ADVANCED_MODE = True
    settings.PLUGIN_MARKET = str(payload.get("plugin_market") or "https://example.invalid/plugins")

    allowed_domains = list(payload.get("image_allowed_domains") or [])
    allowed_private_ranges = list(payload.get("image_allowed_private_ranges") or [])
    if allowed_domains:
        settings.SECURITY_IMAGE_DOMAINS = allowed_domains
    if allowed_private_ranges:
        settings.IMAGE_PROXY_ALLOWED_PRIVATE_RANGES = allowed_private_ranges

    # Seed log files in isolated CONFIG_DIR/logs
    _seed_log_files(Path(settings.LOG_PATH), payload.get("log_files") or {})

    # Seed admin (superuser) and member (non-superuser) users
    with SessionFactory() as db:
        admin = db.query(User).filter(User.name == settings.SUPERUSER).first()
        if admin is None:
            admin = User(
                name=settings.SUPERUSER,
                email="admin@moviepilot.local",
                hashed_password="not-used-in-sys-read-probe",
                is_active=True,
                is_superuser=True,
            )
            db.add(admin)
            db.commit()
            db.refresh(admin)

        member = db.query(User).filter(User.name == "member").first()
        if member is None:
            member = User(
                name="member",
                email="member@moviepilot.local",
                hashed_password="not-used-in-sys-read-probe",
                is_active=True,
                is_superuser=False,
            )
            db.add(member)
            db.commit()
            db.refresh(member)

        admin_id, admin_name = admin.id, admin.name
        member_id, member_name = member.id, member.name

    tokens = {
        "api_token": api_token,
        "admin_bearer": create_access_token(
            userid=admin_id, username=admin_name, super_user=True, level=2, purpose="authentication"
        ),
        "member_bearer": create_access_token(
            userid=member_id, username=member_name, super_user=False, level=1, purpose="authentication"
        ),
        "admin_resource_cookie": create_access_token(
            userid=admin_id, username=admin_name, super_user=True, level=2, purpose="resource"
        ),
        "member_resource_cookie": create_access_token(
            userid=member_id, username=member_name, super_user=False, level=1, purpose="resource"
        ),
        "resource_cookie_name": settings.PROJECT_NAME,
    }

    # Seed SystemConfig settings (public settings + ruletest filter rule groups)
    sys_cfg = SystemConfigOper()
    for key, val in (payload.get("seed_settings") or {}).items():
        sys_cfg.set(key, val)

    # Disable outbound MoviePilotServerHelper checks
    async def _offline_is_admin(*_args: Any, **_kwargs: Any) -> bool:
        return False

    async def _offline_usage_stat(*_args: Any, **_kwargs: Any) -> Dict[str, Any]:
        return {}

    MoviePilotServerHelper.async_is_admin_user = classmethod(lambda cls: _offline_is_admin())
    MoviePilotServerHelper.async_get_usage_statistic = classmethod(lambda cls: _offline_usage_stat())

    # Seed deterministic ModuleManager with real FilterModule (for ruletest) + healthy QbittorrentModule
    from app.modules.filter import FilterModule

    class _HealthyParityModule:
        @staticmethod
        def get_name() -> str:
            return "Qbittorrent"

        @staticmethod
        def test() -> tuple[bool, str]:
            return True, ""

    filter_mod = FilterModule()
    filter_mod.init_module()
    mm = ModuleManager()
    mm._modules = {
        "FilterModule": FilterModule,
        "QbittorrentModule": _HealthyParityModule,
    }
    mm._running_modules = {
        "FilterModule": filter_mod,
        "QbittorrentModule": _HealthyParityModule(),
    }

    # Seed ProgressHelper active state for `filetransfer`
    active_prog = payload.get("active_progress") or {}
    if active_prog.get("process_type"):
        ph = ProgressHelper(str(active_prog["process_type"]))
        ph.start()
        ph.update(
            value=float(active_prog.get("value", 42)),
            text=str(active_prog.get("text", "正在整理测试文件")),
        )

    # Seed MessageHelper system message
    seed_msg = payload.get("seed_message") or {}
    if seed_msg.get("text"):
        MessageHelper().put(
            message=str(seed_msg["text"]),
            role=str(seed_msg.get("role") or "system"),
            title=str(seed_msg.get("title") or "Parity Notice"),
        )

    # Deterministic local MediaChain.recognize_by_meta for ruletest (offline, zero internet)
    def _local_recognize_by_meta(_self: Any, metainfo: Any, **_kwargs: Any) -> Optional[MediaInfo]:
        raw_name = str(getattr(metainfo, "en_name", None) or getattr(metainfo, "name", None) or "").strip().lower()
        if "dune" in raw_name:
            info = MediaInfo()
            info.type = MediaType.MOVIE
            info.title = "沙丘"
            info.en_title = "Dune"
            info.year = "2021"
            info.tmdb_id = 438631
            info.original_language = "en"
            info.category = "欧美电影"
            return info
        return None

    MediaChain.recognize_by_meta = _local_recognize_by_meta

    # Redirect ONLY nettest & GitHub releases requests in AsyncRequestUtils.get_res to
    # the shared local fake HTTP servers on 127.0.0.1 (leaving image proxy 127.0.0.1
    # requests completely untouched!).
    fake_nettest_url = str(payload.get("fake_nettest_url") or "").rstrip("/")
    fake_versions_url = str(payload.get("fake_versions_url") or "").rstrip("/")
    if fake_nettest_url or fake_versions_url:
        orig_get_res = AsyncRequestUtils.get_res

        async def _routed_get_res(self: Any, url: str, *args: Any, **kwargs: Any):
            parsed = urlparse(url)
            host = (parsed.hostname or "").lower()
            if fake_versions_url and host == "api.github.com" and parsed.path.endswith("/releases"):
                return await orig_get_res(self, fake_versions_url + "/releases", *args, **kwargs)
            if fake_nettest_url and host not in {"127.0.0.1", "localhost", "::1"}:
                proxied = f"{fake_nettest_url}/nettest?orig={quote(url, safe='')}"
                return await orig_get_res(self, proxied, *args, **kwargs)
            return await orig_get_res(self, url, *args, **kwargs)

        AsyncRequestUtils.get_res = _routed_get_res

    version = ""
    version_py = v2_root / "version.py"
    if version_py.exists():
        ns: Dict[str, Any] = {}
        try:
            exec(version_py.read_text(encoding="utf-8"), ns)
            version = str(ns.get("APP_VERSION", ""))
        except Exception:
            version = ""

    return version, tmp_cfg, tokens


def _build_v2_fastapi_app() -> tuple[Any, str]:
    from fastapi import APIRouter
    from app.api.apiv2_utils import API_V2_STR
    from app.api.endpoints import system
    from app.core.config import settings
    from app.factory import create_app

    target_app = create_app()
    subset_v1 = APIRouter()
    subset_v1.include_router(system.router, prefix="/system", tags=["system"])
    target_app.include_router(subset_v1, prefix=settings.API_V1_STR)
    target_app.include_router(subset_v1, prefix=API_V2_STR)
    return target_app, "sys_read_router"


def _apply_auth(headers: Dict[str, str], auth_mode: str, tokens: Dict[str, str]) -> None:
    if auth_mode == "api_key":
        headers["X-API-KEY"] = tokens["api_token"]
    elif auth_mode == "admin_bearer":
        headers["Authorization"] = f"Bearer {tokens['admin_bearer']}"
    elif auth_mode == "member_bearer":
        headers["Authorization"] = f"Bearer {tokens['member_bearer']}"
    elif auth_mode == "admin_resource_cookie":
        headers["Cookie"] = f"{tokens['resource_cookie_name']}={tokens['admin_resource_cookie']}"
    elif auth_mode == "member_resource_cookie":
        headers["Cookie"] = f"{tokens['resource_cookie_name']}={tokens['member_resource_cookie']}"


async def _call_asgi_sse(
    fastapi_app: Any,
    method: str,
    path: str,
    headers: Dict[str, str],
    sse_max_frames: int,
) -> tuple[int, Dict[str, str], List[str], bytes]:
    """Call FastAPI ASGI app directly for SSE endpoints so we stop reading as soon as
    `sse_max_frames` frames are emitted (avoiding httpx.ASGITransport buffering hang)."""
    parsed = urlparse(path)
    raw_headers = [
        (k.lower().encode("latin-1"), v.encode("latin-1"))
        for k, v in headers.items()
    ]
    scope = {
        "type": "http",
        "asgi": {"version": "3.0"},
        "http_version": "1.1",
        "method": method,
        "scheme": "http",
        "path": parsed.path,
        "raw_path": parsed.path.encode("ascii", errors="ignore"),
        "query_string": parsed.query.encode("ascii", errors="ignore"),
        "headers": raw_headers,
        "client": ("127.0.0.1", 50000),
        "server": ("testserver", 80),
    }

    disconnect_event = asyncio.Event()
    sent_initial = False
    status_code = 0
    resp_headers: Dict[str, str] = {}
    frames: List[str] = []
    raw_chunks: List[bytes] = []
    text_buf = ""

    async def receive() -> Dict[str, Any]:
        nonlocal sent_initial
        if not sent_initial:
            sent_initial = True
            return {"type": "http.request", "body": b"", "more_body": False}
        await disconnect_event.wait()
        return {"type": "http.disconnect"}

    done_event = asyncio.Event()

    async def send(message: Dict[str, Any]) -> None:
        nonlocal status_code, resp_headers, text_buf
        msg_type = message.get("type")
        if msg_type == "http.response.start":
            status_code = int(message.get("status", 0))
            resp_headers = {
                k.decode("latin-1").lower(): v.decode("latin-1")
                for k, v in (message.get("headers") or [])
            }
        elif msg_type == "http.response.body":
            chunk = bytes(message.get("body") or b"")
            if chunk:
                raw_chunks.append(chunk)
                ct = resp_headers.get("content-type", "").lower()
                if "text/event-stream" in ct:
                    text_buf += chunk.decode("utf-8", errors="replace").replace("\r\n", "\n")
                    while "\n\n" in text_buf:
                        frame, text_buf = text_buf.split("\n\n", 1)
                        frames.append(frame)
                        if len(frames) >= sse_max_frames:
                            disconnect_event.set()
                            done_event.set()
                            return
            if not message.get("more_body", False):
                done_event.set()

    app_task = asyncio.create_task(fastapi_app(scope, receive, send))
    wait_task = asyncio.create_task(done_event.wait())
    try:
        await asyncio.wait_for(
            asyncio.wait([app_task, wait_task], return_when=asyncio.FIRST_COMPLETED),
            timeout=5.0,
        )
    except asyncio.TimeoutError:
        pass
    finally:
        disconnect_event.set()
        wait_task.cancel()
        if not app_task.done():
            app_task.cancel()
            try:
                await asyncio.wait_for(app_task, timeout=1.0)
            except (asyncio.CancelledError, asyncio.TimeoutError, Exception):
                pass

    ct = resp_headers.get("content-type", "").lower()
    if status_code == 200 and "text/event-stream" in ct:
        raw_bytes = ("\n\n".join(frames[:sse_max_frames]) + ("\n\n" if frames else "")).encode("utf-8")
        return status_code, resp_headers, frames[:sse_max_frames], raw_bytes
    return status_code, resp_headers, frames, b"".join(raw_chunks)


async def _execute_requests_async(
    fastapi_app: Any,
    requests: List[Dict[str, Any]],
    tokens: Dict[str, str],
) -> Dict[str, Any]:
    import httpx

    transport = httpx.ASGITransport(app=fastapi_app, raise_app_exceptions=False)
    results: Dict[str, Any] = {}

    async with httpx.AsyncClient(transport=transport, base_url="http://testserver") as client:
        for req in requests:
            client.cookies.clear()
            req_id = req["id"]
            method = str(req.get("method") or "GET").upper()
            path = str(req.get("path") or "/")
            headers = dict(req.get("headers") or {})
            auth_mode = str(req.get("auth") or "none")
            _apply_auth(headers, auth_mode, tokens)

            etag_src = str(req.get("if_none_match_from") or "")
            if etag_src and etag_src in results:
                prev_etag = (results[etag_src].get("headers") or {}).get("etag")
                if prev_etag:
                    headers["If-None-Match"] = prev_etag

            body_b64 = req.get("body_base64") or ""
            body_bytes = base64.b64decode(body_b64) if body_b64 else None
            sse_max_frames = int(req.get("sse_max_frames") or 0)

            if sse_max_frames > 0:
                status_code, resp_headers, frames, raw_bytes = await _call_asgi_sse(
                    fastapi_app, method, path, headers, sse_max_frames
                )
                content_type = resp_headers.get("content-type", "")
                body_text = raw_bytes.decode("utf-8", errors="replace")
                parsed_json: Any = None
                is_json = False
                if body_text.strip() and "text/event-stream" not in content_type.lower():
                    try:
                        parsed_json = json.loads(body_text)
                        is_json = True
                    except Exception:
                        is_json = False

                results[req_id] = {
                    "status_code": status_code,
                    "content_type": content_type,
                    "headers": resp_headers,
                    "body_text": body_text,
                    "body_base64": base64.b64encode(raw_bytes).decode("ascii"),
                    "is_json": is_json,
                    "json": parsed_json,
                    "sse_frames": frames,
                }
                continue

            resp = await client.request(method, path, headers=headers, content=body_bytes)
            resp_headers = {k.lower(): v for k, v in resp.headers.items()}
            content_type = resp_headers.get("content-type", "")
            raw_bytes = resp.content
            is_binary = (
                content_type.lower().startswith("image/")
                or "application/zip" in content_type.lower()
                or "application/octet-stream" in content_type.lower()
            )
            body_text = "" if is_binary else raw_bytes.decode("utf-8", errors="replace")
            parsed_json = None
            is_json = False
            if not is_binary and body_text.strip():
                try:
                    parsed_json = json.loads(body_text)
                    is_json = True
                except Exception:
                    is_json = False

            results[req_id] = {
                "status_code": int(resp.status_code),
                "content_type": content_type,
                "headers": resp_headers,
                "body_text": body_text,
                "body_base64": base64.b64encode(raw_bytes).decode("ascii"),
                "is_json": is_json,
                "json": parsed_json,
            }

    return results


def _shutdown_v2(tmp_cfg: Optional[str]) -> None:
    try:
        from app.core.config import global_vars

        global_vars.is_system_stopped = True
    except Exception:
        pass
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
    parser = argparse.ArgumentParser(description="MoviePilot V2 System Read API differential parity probe")
    parser.add_argument("--v2-root", required=True, help="Path to local moviepilot_v2 checkout")
    args = parser.parse_args()

    raw_stdin = sys.stdin.read()
    payload = json.loads(raw_stdin) if raw_stdin.strip() else {}

    async def _run_all() -> Dict[str, Any]:
        try:
            return await _execute_requests_async(
                fastapi_app,
                payload.get("requests") or [],
                tokens,
            )
        finally:
            try:
                from app.utils.security import _image_proxy_block_log_coalescer

                await _image_proxy_block_log_coalescer.close()
            except Exception:
                pass
            try:
                import app.db as db_mod

                if hasattr(db_mod, "AsyncEngine"):
                    await db_mod.AsyncEngine.dispose()
            except Exception:
                pass

    real_stdout = sys.stdout
    captured_out = io.StringIO()
    sys.stdout = captured_out
    tmp_cfg: Optional[str] = None
    try:
        v2_root = Path(args.v2_root)
        if not v2_root.is_dir():
            raise FileNotFoundError(f"v2 root directory not found: {v2_root}")

        v2_version, tmp_cfg, tokens = _bootstrap_v2_env(v2_root, payload)
        fastapi_app, router_mode = _build_v2_fastapi_app()
        # Re-write deterministic log fixtures after V2 startup logs have flushed
        # so moviepilot.log matches Go's seeded log file line-for-line.
        from app.core.config import settings as _v2_settings

        _seed_log_files(Path(_v2_settings.LOG_PATH), payload.get("log_files") or {})
        results = asyncio.run(_run_all())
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

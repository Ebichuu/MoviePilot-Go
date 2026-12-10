#!/usr/bin/env python3
"""
MoviePilot V2 Operational Write API Differential Parity Probe
(tools/v2-parity/probe_api_ops.py)

Mounts REAL MoviePilot V2 FastAPI routers (download, system, site, tmdb, torrent)
over an isolated temporary CONFIG_DIR and SQLite database, connects to shared local
fake HTTP servers (qBittorrent / CookieCloud) on 127.0.0.1, executes the HTTP
requests provided on stdin via FastAPI TestClient, and emits structured JSON
responses + post-run DB/env/scheduler state on stdout for Go differential checks.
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


def _install_missing_optional_stubs() -> None:
    missing_prefixes: List[str] = []
    optional_checks = [
        ("pillow_avif", "pillow_avif"),
        ("PIL", "PIL"),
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


def _install_sites_helper_stub(seed_indexers: Dict[str, Dict[str, Any]], auth_level: int = 2) -> None:
    """Install a deterministic SitesHelper stub when V2's closed-source sites module
    is not present in stock open-source moviepilot_v2 checkouts."""
    if "app.helper.sites" in sys.modules:
        return

    stub = types.ModuleType("app.helper.sites")
    catalog = {str(k).lower(): dict(v) for k, v in (seed_indexers or {}).items()}

    class _SitesHelperStub:
        def __init__(self) -> None:
            self.auth_level = auth_level
            self.auth_version = ""
            self.indexer_version = ""

        def get_indexers(self) -> List[Dict[str, Any]]:
            return list(catalog.values())

        def get_indexer(self, domain: Optional[str] = None, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            if not domain:
                return None
            return catalog.get(str(domain).strip().lower())

        async def async_get_indexer(self, domain: Optional[str] = None, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            return self.get_indexer(domain)

        def get_authsites(self) -> Dict[str, Any]:
            return {
                "iyuu": {
                    "name": "IYUU (爱语飞飞)",
                    "params": {"sign": {"name": "IYUU令牌", "type": "password"}},
                }
            }

        def get_indexsites(self) -> Dict[str, Any]:
            return {
                dom: {"name": item.get("name"), "url": item.get("url"), "public": bool(item.get("public"))}
                for dom, item in catalog.items()
            }

        def check(self, *_args: Any, **_kwargs: Any):
            return False, "stub"

        def check_user(self, site: str, params: dict):
            if site not in self.get_authsites():
                return False, f"不支持的认证站点：{site}"
            return False, "离线测试环境不支持远端站点认证"

    stub.SitesHelper = _SitesHelperStub
    sys.modules["app.helper.sites"] = stub


def _bootstrap_v2_env(v2_root: Path, payload: Dict[str, Any]) -> tuple[str, str, List[str]]:
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    api_token = str(payload.get("api_token") or "parity-api-token")
    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-api-ops-probe-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["API_TOKEN"] = api_token
    os.environ["COOKIECLOUD_ENABLE_LOCAL"] = "false"

    _install_offline_network_guard()
    _install_missing_optional_stubs()

    seed_indexers = payload.get("seed_indexers") or {}
    auth_level = int(payload.get("sites_auth_level", 2))
    _install_sites_helper_stub(seed_indexers, auth_level=auth_level)

    from app.db.init import init_db

    init_db()

    from app.core.config import settings
    from app.core.module import ModuleManager
    from app.db import SessionFactory
    from app.db.models.site import Site
    from app.db.models.user import User
    from app.db.systemconfig_oper import SystemConfigOper
    from app.helper.server import MoviePilotServerHelper
    from app.utils.system import SystemUtils

    # Never allow restart/upgrade endpoints to send SIGTERM to the parity test process,
    # even when CI runs inside a Docker container (/.dockerenv present).
    SystemUtils.is_docker = staticmethod(lambda: False)

    settings.API_TOKEN = api_token
    settings.COOKIECLOUD_ENABLE_LOCAL = False
    settings.TORRENT_TAG = str(payload.get("torrent_tag") or "MOVIEPILOT")
    if payload.get("cookiecloud_host"):
        settings.COOKIECLOUD_HOST = str(payload["cookiecloud_host"])
    if payload.get("cookiecloud_key"):
        settings.COOKIECLOUD_KEY = str(payload["cookiecloud_key"])
    if payload.get("cookiecloud_password"):
        settings.COOKIECLOUD_PASSWORD = str(payload["cookiecloud_password"])
    Path(settings.COOKIE_PATH).mkdir(parents=True, exist_ok=True)

    # Seed superuser for API_TOKEN / X-API-KEY auth.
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

    # Seed Sites in SQLite if provided.
    seed_sites = payload.get("seed_sites") or []
    if seed_sites:
        with SessionFactory() as db:
            for item in seed_sites:
                site = Site(
                    name=item["name"],
                    domain=item["domain"],
                    url=item["url"],
                    pri=int(item.get("pri", 1)),
                    cookie=item.get("cookie"),
                    ua=item.get("ua"),
                    proxy=int(item.get("proxy", 0)),
                    render=int(item.get("render", 0)),
                    public=int(item.get("public", 0)),
                    timeout=int(item.get("timeout", 15)),
                    is_active=bool(item.get("is_active", True)),
                )
                db.add(site)
            db.commit()

    module_kind = str(payload.get("module") or "")
    scheduler_runs: List[str] = []

    if module_kind == "download":
        # Wire REAL QbittorrentModule pointed at the shared local fake qBittorrent server.
        from app.modules.qbittorrent import QbittorrentModule

        qbm = QbittorrentModule()
        qbm.init_module()
        mm._modules["QbittorrentModule"] = qbm
        mm._running_modules["QbittorrentModule"] = qbm

    # Configure safe deterministic Scheduler so runscheduler / cookiecloud / site reset
    # never spawn uncontrolled background loops or internet traffic.
    from app.scheduler import Scheduler

    sched = Scheduler()
    known_jobs = set(payload.get("scheduler_jobs") or ["cookiecloud", "subscribe_refresh", "rss"])

    def _safe_scheduler_start(job_id: str, *args: Any, **kwargs: Any) -> None:
        scheduler_runs.append(str(job_id))
        if module_kind == "site_write" and job_id == "cookiecloud":
            from app.chain.site import SiteChain

            SiteChain().sync_cookies(manual=bool(kwargs.get("manual", False)))

    sched.start = _safe_scheduler_start
    sched.init_plugin_jobs = lambda *_a, **_kw: None

    if module_kind == "site_write":
        from app.chain.site import SiteChain
        from app.command import Command
        from app.core.plugin import PluginManager
        import app.api.endpoints.site as site_ep

        # Treat sites with the fresh CookieCloud token as reachable, and sites with
        # stale cookies as needing refresh, without making external HTTP calls.
        def _fake_site_test(_self, domain: str):
            with SessionFactory() as _db:
                _s = _db.query(Site).filter(Site.domain == domain).first()
                if _s and _s.cookie and "fresh-cc-token" in _s.cookie:
                    return True, "ok"
            return False, "stale"

        SiteChain.test = _fake_site_test
        # Also allow CookieCloud sync to test a newly discovered site with its new cookie.
        from app.helper.rss import RssHelper
        RssHelper.get_rss_link = lambda _self, *_a, **_kw: ("", "")
        PluginManager.init_config = lambda _self: None
        Command.init_commands = lambda _self: None
        site_ep.register_plugin_api = lambda: None

    version = ""
    version_py = v2_root / "version.py"
    if version_py.exists():
        ns: Dict[str, Any] = {}
        try:
            exec(version_py.read_text(encoding="utf-8"), ns)
            version = str(ns.get("APP_VERSION", ""))
        except Exception:
            version = ""

    return version, tmp_cfg, scheduler_runs


def _build_v2_fastapi_app(module_kind: str) -> tuple[Any, str]:
    from fastapi import APIRouter
    from app.core.config import settings
    from app.factory import create_app
    from app.api.apiv2_utils import API_V2_STR
    from app.api.endpoints import download, site, system

    target_app = create_app()
    subset_v1 = APIRouter()
    subset_v1.include_router(download.router, prefix="/download", tags=["download"])
    subset_v1.include_router(system.router, prefix="/system", tags=["system"])
    subset_v1.include_router(site.router, prefix="/site", tags=["site"])

    if module_kind == "system_write":
        try:
            from app.api.endpoints import tmdb, torrent

            subset_v1.include_router(tmdb.router, prefix="/tmdb", tags=["tmdb"])
            subset_v1.include_router(torrent.router, prefix="/torrent", tags=["torrent"])
        except Exception:
            pass

    target_app.include_router(subset_v1, prefix=settings.API_V1_STR)
    target_app.include_router(subset_v1, prefix=API_V2_STR)
    return target_app, "ops_target_routers"


def _collect_state(payload: Dict[str, Any], scheduler_runs: List[str], sites_after_cc: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.core.config import settings
    from app.db.systemconfig_oper import SystemConfigOper

    sites_out = _snapshot_sites()

    sys_cfg = SystemConfigOper()
    settings_out: Dict[str, Any] = {}
    for key in payload.get("inspect_settings") or []:
        settings_out[key] = sys_cfg.get(key)

    env_out: Dict[str, Any] = {}
    for key in payload.get("inspect_env") or []:
        if hasattr(settings, key):
            env_out[key] = getattr(settings, key)

    return {
        "sites": sites_out,
        "sites_after_cookiecloud": sites_after_cc,
        "settings": settings_out,
        "env": env_out,
        "scheduler_runs": list(scheduler_runs),
    }


def _execute_requests(fastapi_app: Any, requests: List[Dict[str, Any]], capture_sites_after: Optional[str] = None) -> tuple[Dict[str, Any], List[Dict[str, Any]]]:
    from fastapi.testclient import TestClient

    client = TestClient(fastapi_app, raise_server_exceptions=False)
    results: Dict[str, Any] = {}
    captured_sites: List[Dict[str, Any]] = []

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
        if capture_sites_after and req_id == capture_sites_after:
            captured_sites = _snapshot_sites()

    return results, captured_sites


def _snapshot_sites() -> List[Dict[str, Any]]:
    from app.db import SessionFactory
    from app.db.models.site import Site

    sites_out: List[Dict[str, Any]] = []
    with SessionFactory() as db:
        rows = db.query(Site).order_by(Site.pri, Site.id).all()
        for row in rows:
            sites_out.append(
                {
                    "id": row.id,
                    "name": row.name,
                    "domain": row.domain,
                    "url": row.url,
                    "pri": row.pri,
                    "cookie": row.cookie,
                    "is_active": bool(row.is_active),
                }
            )
    return sites_out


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
    parser = argparse.ArgumentParser(description="MoviePilot V2 Ops API differential parity probe")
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

        v2_version, tmp_cfg, scheduler_runs = _bootstrap_v2_env(v2_root, payload)
        fastapi_app, router_mode = _build_v2_fastapi_app(str(payload.get("module") or ""))
        results, sites_after_cc = _execute_requests(
            fastapi_app,
            payload.get("requests") or [],
            capture_sites_after="site_write:cookiecloud_sync",
        )
        state = _collect_state(payload, scheduler_runs, sites_after_cc)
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

#!/usr/bin/env python3
"""
MoviePilot V2 Dashboard & Site Read API Differential Parity Probe
(tools/v2-parity/probe_api_dash_site.py)

Mounts REAL MoviePilot V2 FastAPI routers (dashboard, site) over an isolated
temporary CONFIG_DIR and SQLite database, connects to shared local fake HTTP
servers (qBittorrent / Jellyfin / NexusPHP site) on 127.0.0.1, executes the
HTTP requests provided on stdin via FastAPI TestClient, and emits structured
JSON responses on stdout for Go differential checks.

Note on closed-source V2 module:
Stock open-source `moviepilot_v2` checkouts omit the closed-source
`app.helper.sites` (`SitesHelper`) package. For site-read endpoints that call
`SitesHelper()` (`/site/category/{id}`, `/site/resource/{id}`, `/site/auth`,
`/site/supporting`), this probe installs a deterministic `SitesHelper` stub
populated from the exact input JSON fixture shared with Go.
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


def _install_sites_helper_stub(
    seed_indexers: Dict[str, Dict[str, Any]],
    auth_sites: Optional[Dict[str, Any]] = None,
    auth_level: int = 2,
) -> None:
    """Install a deterministic SitesHelper stub when V2's closed-source sites module
    is not present in stock open-source moviepilot_v2 checkouts."""
    if "app.helper.sites" in sys.modules:
        return

    stub = types.ModuleType("app.helper.sites")
    catalog = {str(k).lower(): dict(v) for k, v in (seed_indexers or {}).items()}
    configured_authsites = dict(auth_sites or {})
    if not configured_authsites:
        configured_authsites = {
            "iyuu": {
                "name": "IYUU (爱语飞飞)",
                "params": {"sign": {"name": "IYUU令牌", "type": "password"}},
            }
        }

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
            return dict(configured_authsites)

        def get_indexsites(self) -> Dict[str, Any]:
            return {
                dom: {
                    "name": item.get("name"),
                    "url": item.get("url") or item.get("domain"),
                    "public": bool(item.get("public")),
                }
                for dom, item in catalog.items()
            }

        def check(self, *_args: Any, **_kwargs: Any):
            return False, ""

        def check_user(self, site: str, params: dict):
            if site not in self.get_authsites():
                return False, f"不支持的认证站点：{site}"
            return False, "离线测试环境不支持远端站点认证"

    stub.SitesHelper = _SitesHelperStub
    sys.modules["app.helper.sites"] = stub


def _bootstrap_v2_env(v2_root: Path, payload: Dict[str, Any]) -> tuple[str, str, str]:
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    api_token = str(payload.get("api_token") or "parity-dash-site-token")
    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-api-dash-site-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["API_TOKEN"] = api_token
    os.environ["COOKIECLOUD_ENABLE_LOCAL"] = "false"
    os.environ["DEV"] = "true"

    _install_offline_network_guard()
    _install_missing_optional_stubs()

    seed_indexers = payload.get("seed_indexers") or {}
    auth_sites = payload.get("seed_auth_sites") or {}
    auth_level = int(payload.get("sites_auth_level", 2))
    _install_sites_helper_stub(seed_indexers, auth_sites=auth_sites, auth_level=auth_level)

    from app.db.init import init_db

    init_db()

    from app import schemas
    from app.core.config import settings
    from app.core.module import ModuleManager
    from app.core.security import create_access_token
    from app.db import SessionFactory
    from app.db.models.site import Site
    from app.db.models.siteicon import SiteIcon
    from app.db.models.sitestatistic import SiteStatistic
    from app.db.models.siteuserdata import SiteUserData
    from app.db.models.transferhistory import TransferHistory
    from app.db.models.user import User
    from app.db.systemconfig_oper import SystemConfigOper
    from app.utils.system import SystemUtils

    SystemUtils.is_docker = staticmethod(lambda: False)
    settings.API_TOKEN = api_token
    settings.COOKIECLOUD_ENABLE_LOCAL = False
    settings.DEV = True

    # Seed superuser for JWT Bearer + API_TOKEN auth.
    with SessionFactory() as db:
        admin_user = db.query(User).filter(User.name == settings.SUPERUSER).first()
        if admin_user is None:
            admin_user = User(
                name=settings.SUPERUSER,
                email="admin@moviepilot.local",
                hashed_password="not-used-in-parity-probe",
                is_active=True,
                is_superuser=True,
            )
            db.add(admin_user)
            db.commit()
            db.refresh(admin_user)
        admin_id = admin_user.id
        admin_name = admin_user.name

    superuser_jwt = create_access_token(
        userid=admin_id,
        username=admin_name,
        super_user=True,
        level=auth_level,
    )

    # Clear modules by default so offline runs never hit internet services.
    mm = ModuleManager()
    mm._modules = {}
    mm._running_modules = {}

    # Seed SystemConfig entries if provided.
    sys_cfg = SystemConfigOper()
    for key, val in (payload.get("seed_settings") or {}).items():
        if key == "Directories":
            # Substitute __TMP_DIR__ placeholder with isolated local temp directory.
            resolved_dirs = []
            for d in val or []:
                item = dict(d)
                for path_key in ("download_path", "library_path"):
                    if item.get(path_key) == "__TMP_DIR__":
                        item[path_key] = tmp_cfg
                resolved_dirs.append(item)
            sys_cfg.set(key, resolved_dirs)
        else:
            sys_cfg.set(key, val)

    # Seed TransferHistory rows if provided.
    seed_transfers = payload.get("seed_transfers") or []
    if seed_transfers:
        with SessionFactory() as db:
            for item in seed_transfers:
                db.add(
                    TransferHistory(
                        src=item.get("src") or "/downloads/sample.mkv",
                        dest=item.get("dest") or "/library/sample.mkv",
                        mode=item.get("mode") or "link",
                        type=item.get("type") or "电影",
                        title=item.get("title") or "Sample",
                        year=item.get("year") or "2025",
                        tmdbid=item.get("tmdbid"),
                        seasons=item.get("seasons"),
                        episodes=item.get("episodes"),
                        status=bool(item.get("status", True)),
                        date=item.get("date"),
                        files=item.get("files") or [],
                    )
                )
            db.commit()

    # Seed Sites, SiteIcons, SiteStatistics, SiteUserData if provided.
    seed_sites = payload.get("seed_sites") or []
    if seed_sites:
        with SessionFactory() as db:
            for item in seed_sites:
                db.add(
                    Site(
                        name=item["name"],
                        domain=item["domain"],
                        url=item["url"],
                        pri=int(item.get("pri", 1)),
                        rss=item.get("rss"),
                        cookie=item.get("cookie"),
                        ua=item.get("ua"),
                        apikey=item.get("apikey"),
                        token=item.get("token"),
                        proxy=int(item.get("proxy", 0)),
                        filter=item.get("filter"),
                        render=int(item.get("render", 0)),
                        public=int(item.get("public", 0)),
                        note=item.get("note"),
                        timeout=int(item.get("timeout", 15)),
                        is_active=bool(item.get("is_active", True)),
                        downloader=item.get("downloader"),
                    )
                )
            db.commit()

    seed_icons = payload.get("seed_site_icons") or []
    if seed_icons:
        with SessionFactory() as db:
            for item in seed_icons:
                db.add(
                    SiteIcon(
                        name=item["name"],
                        domain=item["domain"],
                        url=item.get("url") or "",
                        base64=item.get("base64"),
                    )
                )
            db.commit()

    seed_stats = payload.get("seed_site_statistics") or []
    if seed_stats:
        with SessionFactory() as db:
            for item in seed_stats:
                db.add(
                    SiteStatistic(
                        domain=item["domain"],
                        success=int(item.get("success", 0)),
                        fail=int(item.get("fail", 0)),
                        seconds=int(item.get("seconds", 0)),
                        lst_state=int(item.get("lst_state", 0)),
                        lst_mod_date=item.get("lst_mod_date"),
                        note=item.get("note"),
                    )
                )
            db.commit()

    seed_userdata = payload.get("seed_site_userdata") or []
    if seed_userdata:
        with SessionFactory() as db:
            for item in seed_userdata:
                db.add(
                    SiteUserData(
                        domain=item["domain"],
                        name=item.get("name") or item["domain"],
                        username=item.get("username"),
                        userid=item.get("userid"),
                        user_level=item.get("user_level"),
                        join_at=item.get("join_at"),
                        bonus=float(item.get("bonus", 0)),
                        upload=float(item.get("upload", 0)),
                        download=float(item.get("download", 0)),
                        ratio=float(item.get("ratio", 0)),
                        seeding=float(item.get("seeding", 0)),
                        leeching=float(item.get("leeching", 0)),
                        seeding_size=float(item.get("seeding_size", 0)),
                        leeching_size=float(item.get("leeching_size", 0)),
                        seeding_info=item.get("seeding_info") if item.get("seeding_info") is not None else [],
                        message_unread=int(item.get("message_unread", 0)),
                        message_unread_contents=item.get("message_unread_contents") if item.get("message_unread_contents") is not None else [],
                        err_msg=item.get("err_msg"),
                        updated_day=item.get("updated_day"),
                        updated_time=item.get("updated_time"),
                    )
                )
            db.commit()

    module_kind = str(payload.get("module") or "")

    if module_kind == "dashboard":
        # Wire REAL QbittorrentModule -> shared local fake qBittorrent server.
        from app.modules.qbittorrent import QbittorrentModule

        qbm = QbittorrentModule()
        qbm.init_module()
        mm._modules["QbittorrentModule"] = qbm
        mm._running_modules["QbittorrentModule"] = qbm

        # Wire REAL JellyfinModule -> shared local fake Jellyfin server.
        from app.modules.jellyfin import JellyfinModule

        jfm = JellyfinModule()
        jfm.init_module()
        mm._modules["JellyfinModule"] = jfm
        mm._running_modules["JellyfinModule"] = jfm

        # Wire REAL LocalFileModule for /dashboard/storage local disk usage.
        from app.modules.filemanager import FileManagerModule

        fmm = FileManagerModule()
        fmm.init_module()
        mm._modules["FileManagerModule"] = fmm
        mm._running_modules["FileManagerModule"] = fmm

        # Configure deterministic Scheduler list() & get_progress() for /schedule* endpoints.
        from app.scheduler import Scheduler

        sched = Scheduler()
        seed_schedules = payload.get("seed_schedules") or []
        seed_progress = payload.get("seed_schedule_progress") or {}

        progress_models: Dict[str, schemas.ScheduleProgress] = {}
        for jid, p in seed_progress.items():
            progress_models[jid] = schemas.ScheduleProgress(**p)

        schedule_models: List[schemas.ScheduleInfo] = []
        for s in seed_schedules:
            s_copy = dict(s)
            jid = s_copy.get("id")
            if jid in progress_models and "progress_detail" not in s_copy:
                pm = progress_models[jid]
                s_copy.setdefault("progress", pm.value)
                s_copy.setdefault("progress_text", pm.text)
                s_copy.setdefault("progress_enable", pm.enable)
                s_copy["progress_detail"] = pm
            schedule_models.append(schemas.ScheduleInfo(**s_copy))

        sched.list = lambda: list(schedule_models)
        sched.get_progress = lambda job_id: progress_models.get(job_id)

    elif module_kind == "site_read":
        # Wire REAL IndexerModule so /site/resource/{site_id} runs real SiteSpider
        # against the shared local fake NexusPHP HTTP server.
        from app.modules.indexer import IndexerModule

        im = IndexerModule()
        im.init_module()
        mm._modules["IndexerModule"] = im
        mm._running_modules["IndexerModule"] = im

    version = ""
    version_py = v2_root / "version.py"
    if version_py.exists():
        ns: Dict[str, Any] = {}
        try:
            exec(version_py.read_text(encoding="utf-8"), ns)
            version = str(ns.get("APP_VERSION", ""))
        except Exception:
            version = ""

    return version, tmp_cfg, superuser_jwt


def _build_v2_fastapi_app(module_kind: str) -> tuple[Any, str]:
    from fastapi import APIRouter
    from app.core.config import settings
    from app.factory import create_app
    from app.api.apiv2_utils import API_V2_STR
    from app.api.endpoints import dashboard, site

    target_app = create_app()
    subset_v1 = APIRouter()
    if module_kind == "dashboard":
        subset_v1.include_router(dashboard.router, prefix="/dashboard", tags=["dashboard"])
    elif module_kind == "site_read":
        subset_v1.include_router(site.router, prefix="/site", tags=["site"])
    else:
        subset_v1.include_router(dashboard.router, prefix="/dashboard", tags=["dashboard"])
        subset_v1.include_router(site.router, prefix="/site", tags=["site"])

    target_app.include_router(subset_v1, prefix=settings.API_V1_STR)
    target_app.include_router(subset_v1, prefix=API_V2_STR)
    return target_app, f"{module_kind or 'dash_site'}_router"


def _execute_requests(
    fastapi_app: Any,
    requests: List[Dict[str, Any]],
    superuser_jwt: str,
) -> Dict[str, Any]:
    from fastapi.testclient import TestClient

    client = TestClient(fastapi_app, raise_server_exceptions=False)
    results: Dict[str, Any] = {}

    for req in requests:
        req_id = req["id"]
        method = str(req.get("method") or "GET").upper()
        path = str(req.get("path") or "/")
        headers: Dict[str, str] = {}
        for k, v in (req.get("headers") or {}).items():
            headers[k] = str(v).replace("__SUPERUSER_JWT__", superuser_jwt)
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
        description="MoviePilot V2 Dashboard & Site Read API differential parity probe"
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

        v2_version, tmp_cfg, superuser_jwt = _bootstrap_v2_env(v2_root, payload)
        fastapi_app, router_mode = _build_v2_fastapi_app(str(payload.get("module") or ""))
        results = _execute_requests(
            fastapi_app,
            payload.get("requests") or [],
            superuser_jwt,
        )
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

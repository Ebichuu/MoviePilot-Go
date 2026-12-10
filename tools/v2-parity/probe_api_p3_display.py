#!/usr/bin/env python3
"""
MoviePilot V2 Priority-3 Display / Torrent-Cache / Plugin API Differential Parity Probe
(tools/v2-parity/probe_api_p3_display.py)

Mounts REAL MoviePilot V2 FastAPI routers for three domains over an isolated
temporary CONFIG_DIR and SQLite database with ZERO real internet calls:
  1) module="recommend_discover": recommend, discover, anilist (28 endpoints)
     using shared local fake HTTP servers for TMDB, Douban, Bangumi, and AniList.
  2) module="torrent_cache": torrent (5 endpoints)
     with identically seeded torrent cache entries and shared local fake metadata servers.
  3) module="plugin": plugin (22 in-scope endpoints)
     with identically seeded synthetic local plugins + temp static file directory.

Reads JSON payload from stdin, executes requests via FastAPI TestClient, and
emits structured JSON responses on stdout for Go differential checks.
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
from typing import Any, Dict, List, Optional, Tuple
from urllib.parse import urlparse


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
    """Provides no-op stubs ONLY for optional third-party/agent modules absent in lightweight parity venvs."""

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
    """Block outbound DNS lookups outside loopback while allowing shared local fake HTTP servers."""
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
        ("watchfiles", "watchfiles"),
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

        async def async_get_indexers(self) -> List[Dict[str, Any]]:
            return []

        def get_indexer(self, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            return None

        async def async_get_indexer(self, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            return None

        def get_authsites(self) -> Dict[str, Any]:
            return {}

        def get_indexsites(self) -> Dict[str, Any]:
            return {}

        def check(self, *_args: Any, **_kwargs: Any):
            return False, ""

        def check_user(self, *_args: Any, **_kwargs: Any):
            return False, "offline"

    stub.SitesHelper = _SitesHelperStub
    sys.modules["app.helper.sites"] = stub


def _seed_superuser_and_tokens(settings: Any) -> None:
    from app.db import SessionFactory
    from app.db.models.user import User

    with SessionFactory() as db:
        existing = db.query(User).filter(User.name == settings.SUPERUSER).first()
        if existing is None:
            db.add(
                User(
                    id=1,
                    name=settings.SUPERUSER,
                    email="admin@moviepilot.local",
                    hashed_password="not-used-in-parity-probe",
                    is_active=True,
                    is_superuser=True,
                )
            )
            db.commit()


def _wire_fake_metadata_modules(payload: Dict[str, Any]) -> None:
    from app.core.config import settings
    from app.core.module import ModuleManager
    from app.helper.server import MoviePilotServerHelper
    from app.modules.themoviedb.tmdbv3api.tmdb import TMDb
    from app.modules.douban.apiv2 import DoubanApi
    from app.modules.bangumi.bangumi import BangumiApi
    from app.modules.anilist.anilist import AniListApi

    tmdb_url = str(payload.get("tmdb_url") or "").rstrip("/")
    douban_url = str(payload.get("douban_url") or "").rstrip("/")
    bangumi_url = str(payload.get("bangumi_url") or "").rstrip("/")
    anilist_url = str(payload.get("anilist_url") or "").rstrip("/")

    # Disable outbound recognize-share calls to moviepilot.org.
    async def _no_recognize_share(*_args: Any, **_kwargs: Any) -> None:
        return None

    MoviePilotServerHelper.async_query_recognize_share = staticmethod(_no_recognize_share)
    MoviePilotServerHelper.query_recognize_share = staticmethod(lambda *_a, **_kw: None)

    if tmdb_url:
        tmdb_host = urlparse(tmdb_url).netloc
        settings.TMDB_API_DOMAIN = tmdb_host
        settings.TMDB_IMAGE_DOMAIN = tmdb_host

        def _local_tmdb_build_url(self, action, params=""):
            scheme = "http" if str(self.domain).startswith(("127.0.0.1", "localhost")) else "https"
            return "%s://%s/3%s?api_key=%s&%s&language=%s" % (
                scheme,
                self.domain,
                action,
                self.api_key,
                params,
                self.language,
            )

        TMDb._build_url = _local_tmdb_build_url

    if douban_url:
        DoubanApi._base_url = douban_url + "/api/v2"
        DoubanApi._api_url = douban_url + "/v2"
    if bangumi_url:
        BangumiApi._base_url = bangumi_url + "/"
    if anilist_url:
        AniListApi._base_url = anilist_url + "/graphql"
        AniListApi._official_url = anilist_url + "/graphql"
        AniListApi._translations_url = anilist_url + "/translations.json"

    mm = ModuleManager()
    mm._modules = {}
    mm._running_modules = {}

    from app.modules.themoviedb import TheMovieDbModule
    from app.modules.douban import DoubanModule
    from app.modules.bangumi import BangumiModule
    from app.modules.anilist import AniListModule

    tmdb_mod = TheMovieDbModule()
    tmdb_mod.init_module()
    mm._modules["TheMovieDbModule"] = tmdb_mod
    mm._running_modules["TheMovieDbModule"] = tmdb_mod

    douban_mod = DoubanModule()
    douban_mod.init_module()
    mm._modules["DoubanModule"] = douban_mod
    mm._running_modules["DoubanModule"] = douban_mod

    bangumi_mod = BangumiModule()
    bangumi_mod.init_module()
    mm._modules["BangumiModule"] = bangumi_mod
    mm._running_modules["BangumiModule"] = bangumi_mod

    anilist_mod = AniListModule()
    anilist_mod.init_module()
    mm._modules["AniListModule"] = anilist_mod
    mm._running_modules["AniListModule"] = anilist_mod


def _seed_torrent_cache(payload: Dict[str, Any]) -> None:
    from app.chain.torrents import TorrentsChain
    from app.core.context import Context, MediaInfo, TorrentInfo
    from app.core.metainfo import MetaInfo
    from app.schemas.types import MediaType

    seed_items = payload.get("torrent_cache_items") or []
    cache_map: Dict[str, List[Context]] = {}
    for item in seed_items:
        domain = str(item.get("domain") or "demo.pt")
        title = str(item.get("title") or "")
        desc = str(item.get("description") or "")
        tinfo = TorrentInfo(
            site=int(item.get("site_id") or 1),
            site_name=str(item.get("site_name") or "DemoPT"),
            title=title,
            description=desc,
            enclosure=str(item.get("enclosure") or ""),
            page_url=str(item.get("page_url") or ""),
            size=float(item.get("size") or 0),
            pubdate=str(item.get("pubdate") or ""),
        )
        meta = MetaInfo(title=title, subtitle=desc)
        media_name = str(item.get("media_name") or "")
        media_year = str(item.get("media_year") or "")
        media_type_str = str(item.get("media_type") or "")
        mtype = None
        if media_type_str == "电影":
            mtype = MediaType.MOVIE
        elif media_type_str == "电视剧":
            mtype = MediaType.TV
        minfo = MediaInfo(
            type=mtype,
            title=media_name or None,
            year=media_year or None,
        )
        ctx = Context(meta_info=meta, media_info=minfo, torrent_info=tinfo)
        cache_map.setdefault(domain, []).append(ctx)

    chain = TorrentsChain()
    chain.save_cache(cache_map, chain.cache_file)


def _wire_synthetic_plugins(tmp_cfg: str) -> None:
    """Register two deterministic local plugins matching Go's pluginengine test fixtures."""
    from app.core.config import settings
    from app.core.plugin import PluginManager
    from app.db.systemconfig_oper import SystemConfigOper
    from app.helper.server import MoviePilotServerHelper
    from app.plugins import _PluginBase
    from app.schemas.types import SystemConfigKey
    from app.api.endpoints import plugin as plugin_endpoint

    # Create isolated temp root for plugin static file serving (no repo writes).
    fake_root = Path(tmp_cfg) / "fake_root"
    asset_dir = fake_root / "app" / "plugins" / "paritydemo" / "assets"
    asset_dir.mkdir(parents=True, exist_ok=True)
    (asset_dir / "hello.js").write_bytes(b"export const ok = true;\n")
    type(settings).ROOT_PATH = property(lambda _self: fake_root)  # type: ignore[assignment]

    # Prevent outbound calls and scheduler/command side effects during plugin operations.
    async def _no_online_plugins(*_args: Any, **_kwargs: Any) -> List[Any]:
        return []

    async def _empty_statistic(*_args: Any, **_kwargs: Any) -> Dict[str, Any]:
        return {}

    async def _no_install_reg(*_args: Any, **_kwargs: Any) -> None:
        return None

    pm = PluginManager()
    pm.async_get_online_plugins = _no_online_plugins  # type: ignore[method-assign]
    pm.get_local_repo_plugins = lambda: []  # type: ignore[method-assign]
    MoviePilotServerHelper.async_get_plugin_statistic = staticmethod(_empty_statistic)
    MoviePilotServerHelper.async_install_plugin_reg = staticmethod(_no_install_reg)
    plugin_endpoint.register_plugin = lambda _pid: None
    plugin_endpoint.remove_plugin_api = lambda _pid: None
    try:
        from app.scheduler import Scheduler

        Scheduler().remove_plugin_job = lambda _pid: None  # type: ignore[method-assign]
    except Exception:
        pass

    class ParityDemo(_PluginBase):
        plugin_name = "Parity Demo"
        plugin_desc = "Deterministic plugin for V2-vs-Go parity checks"
        plugin_icon = "mdi-puzzle"
        plugin_version = "1.0.0"
        plugin_author = "MoviePilot"
        author_url = "https://github.com/jxxghp/MoviePilot"
        plugin_config_prefix = "paritydemo_"
        plugin_order = 1
        auth_level = 1

        _enabled: bool = True
        _interval: int = 30
        _label: str = "demo"

        def init_plugin(self, config: dict = None):
            if config is not None:
                self._enabled = bool(config.get("enabled", True))
                self._interval = int(config.get("interval", 30))
                self._label = str(config.get("label", "demo"))
            else:
                self._enabled = True
                self._interval = 30
                self._label = "demo"

        def get_state(self) -> bool:
            return self._enabled

        def get_form(self) -> Tuple[List[dict], Dict[str, Any]]:
            return (
                [
                    {
                        "component": "div",
                        "props": {"class": "d-flex flex-column ga-3"},
                        "content": [
                            {"component": "VSwitch", "props": {"model": "enabled", "label": "启用"}},
                            {"component": "VTextField", "props": {"model": "interval", "label": "间隔", "type": "number"}},
                            {"component": "VTextField", "props": {"model": "label", "label": "标签"}},
                        ],
                    }
                ],
                {"enabled": True, "interval": 30, "label": "demo"},
            )

        def get_page(self) -> List[dict]:
            return [{"component": "VAlert", "props": {"type": "info"}, "text": "Parity Demo Page"}]

        def get_dashboard_meta(self) -> Optional[List[Dict[str, str]]]:
            return [{"key": "status", "name": "Parity Status"}]

        def get_dashboard(self, key: str = "", **kwargs) -> Optional[Tuple[Dict[str, Any], Dict[str, Any], List[dict]]]:
            if key and key != "status":
                return None
            return (
                {"cols": 12, "md": 6},
                {"title": "Parity Status", "refresh": 30},
                [{"component": "VChip", "text": "ok"}],
            )

        def get_api(self) -> List[Dict[str, Any]]:
            return []

        def get_command(self) -> List[Dict[str, Any]]:
            return []

        def stop_service(self):
            pass

    class ParityUninstalled(_PluginBase):
        plugin_name = "Parity Uninstalled"
        plugin_desc = "Secondary uninstalled plugin for install/uninstall lifecycle"
        plugin_icon = "mdi-package-variant"
        plugin_version = "1.0.0"
        plugin_author = "MoviePilot"
        author_url = "https://github.com/jxxghp/MoviePilot"
        plugin_config_prefix = "parityuninstalled_"
        plugin_order = 2
        auth_level = 1

        _enabled: bool = False

        def init_plugin(self, config: dict = None):
            self._enabled = bool((config or {}).get("enabled", True))

        def get_state(self) -> bool:
            return self._enabled

        def get_form(self) -> Tuple[List[dict], Dict[str, Any]]:
            return ([], {"enabled": True})

        def get_page(self) -> List[dict]:
            pass

        def get_api(self) -> List[Dict[str, Any]]:
            return []

        def get_command(self) -> List[Dict[str, Any]]:
            return []

        def stop_service(self):
            pass

    ParityDemo.__name__ = "paritydemo"
    ParityUninstalled.__name__ = "parityuninstalled"

    plugin_registry_classes = {
        "paritydemo": ParityDemo,
        "parityuninstalled": ParityUninstalled,
    }

    # Seed initial state: paritydemo installed + running with default config; parityuninstalled not installed.
    SystemConfigOper().set(SystemConfigKey.UserInstalledPlugins, ["paritydemo"])
    pm._plugins = dict(plugin_registry_classes)
    demo_inst = ParityDemo()
    default_demo_cfg = {"enabled": True, "interval": 30, "label": "demo"}
    pm.save_plugin_config("paritydemo", default_demo_cfg)
    demo_inst.init_plugin(default_demo_cfg)
    pm._running_plugins = {"paritydemo": demo_inst}

    # Patch reload_plugin / remove_plugin / stop so lifecycle calls stay in-memory without scanning V2's app/plugins dir.
    def _synthetic_reload(pid: str):
        cls = plugin_registry_classes.get(pid)
        if not cls:
            return
        pm._plugins[pid] = cls
        inst = cls()
        cfg = pm.get_plugin_config(pid)
        inst.init_plugin(cfg if cfg else None)
        pm._running_plugins[pid] = inst

    def _synthetic_remove(pid: str):
        pm._running_plugins.pop(pid, None)
        # Keep uninstalled local plugin available in pm._plugins (matches local available plugin list).

    def _synthetic_stop(pid: Optional[str] = None):
        if pid:
            pm._running_plugins.pop(pid, None)
        else:
            pm._running_plugins.clear()

    pm.reload_plugin = _synthetic_reload  # type: ignore[method-assign]
    pm.remove_plugin = _synthetic_remove  # type: ignore[method-assign]
    pm.stop = _synthetic_stop  # type: ignore[method-assign]
    pm.get_plugin_ids = lambda: list(plugin_registry_classes.keys())  # type: ignore[method-assign]


def _bootstrap_v2_env(v2_root: Path, payload: Dict[str, Any]) -> Tuple[str, str]:
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    module = str(payload.get("module") or "recommend_discover")
    api_token = str(payload.get("api_token") or "parity-p3-api-token")
    jwt_secret = str(payload.get("jwt_secret") or "parity-p3-jwt-secret")
    resource_secret = str(payload.get("resource_secret") or "parity-p3-resource-secret")

    tmp_cfg = tempfile.mkdtemp(prefix=f"mp-v2-api-p3-{module}-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["API_TOKEN"] = api_token
    os.environ["SECRET_KEY"] = jwt_secret
    os.environ["RESOURCE_SECRET_KEY"] = resource_secret
    os.environ["COOKIECLOUD_ENABLE_LOCAL"] = "false"
    os.environ["MEDIA_RECOGNIZE_SHARE"] = "false"
    os.environ["AI_AGENT_ENABLE"] = "false"
    os.environ["AI_RECOMMEND_ENABLED"] = "false"
    os.environ["PLUGIN_AUTO_RELOAD"] = "false"
    os.environ["DEV"] = "false"
    os.environ["SUBSCRIBE_MODE"] = "spider"
    os.environ["RECOGNIZE_SOURCE"] = "themoviedb"
    os.environ["SEARCH_SOURCE"] = "themoviedb,douban,bangumi,anilist"
    os.environ["TMDB_LOCALE"] = "zh-CN"
    os.environ["TMDB_API_KEY"] = "parity-tmdb-key"

    tmdb_url = str(payload.get("tmdb_url") or "").rstrip("/")
    if tmdb_url:
        tmdb_host = urlparse(tmdb_url).netloc
        os.environ["TMDB_API_DOMAIN"] = tmdb_host
        os.environ["TMDB_IMAGE_DOMAIN"] = tmdb_host

    _install_offline_network_guard()
    _install_missing_optional_stubs()
    _install_sites_helper_stub()

    from app.db.init import init_db

    init_db()

    from app.core.config import settings
    from app.utils.system import SystemUtils

    SystemUtils.is_docker = staticmethod(lambda: False)

    settings.API_TOKEN = api_token
    settings.SECRET_KEY = jwt_secret
    settings.RESOURCE_SECRET_KEY = resource_secret
    settings.COOKIECLOUD_ENABLE_LOCAL = False
    settings.MEDIA_RECOGNIZE_SHARE = False
    settings.AI_AGENT_ENABLE = False
    settings.AI_RECOMMEND_ENABLED = False
    settings.PLUGIN_AUTO_RELOAD = False
    settings.DEV = False
    settings.SUBSCRIBE_MODE = "spider"
    settings.RECOGNIZE_SOURCE = "themoviedb"
    settings.SEARCH_SOURCE = "themoviedb,douban,bangumi,anilist"
    settings.TMDB_LOCALE = "zh-CN"
    settings.TMDB_API_KEY = "parity-tmdb-key"

    _seed_superuser_and_tokens(settings)

    if module in ("recommend_discover", "torrent_cache"):
        _wire_fake_metadata_modules(payload)
    if module == "torrent_cache":
        _seed_torrent_cache(payload)
    if module == "plugin":
        _wire_synthetic_plugins(tmp_cfg)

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


def _build_v2_fastapi_app(module: str) -> Tuple[Any, str]:
    from fastapi import APIRouter
    from app.core.config import settings
    from app.factory import create_app
    from app.api.apiv2_utils import API_V2_STR

    target_app = create_app()
    subset_v1 = APIRouter()

    if module == "recommend_discover":
        from app.api.endpoints import recommend, discover, anilist

        subset_v1.include_router(recommend.router, prefix="/recommend", tags=["recommend"])
        subset_v1.include_router(discover.router, prefix="/discover", tags=["discover"])
        subset_v1.include_router(anilist.router, prefix="/anilist", tags=["anilist"])
        router_mode = "p3_recommend_discover_anilist"
    elif module == "torrent_cache":
        from app.api.endpoints import torrent

        subset_v1.include_router(torrent.router, prefix="/torrent", tags=["torrent"])
        router_mode = "p3_torrent_cache"
    elif module == "plugin":
        from app.api.endpoints import plugin

        subset_v1.include_router(plugin.router, prefix="/plugin", tags=["plugin"])
        router_mode = "p3_plugin"
    else:
        raise ValueError(f"unsupported p3 module: {module}")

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

        client.cookies.clear()
        resp = client.request(method, path, headers=headers, content=body_bytes)
        content_type = resp.headers.get("content-type", "")
        body_text = resp.text
        parsed_json: Any = None
        is_json = False
        if body_text.strip() and "text/event-stream" not in content_type.lower():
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
        description="MoviePilot V2 Priority-3 Recommend/Discover/AniList, Torrent Cache & Plugin parity probe"
    )
    parser.add_argument("--v2-root", required=True, help="Path to local moviepilot_v2 checkout")
    args = parser.parse_args()

    raw_stdin = sys.stdin.read()
    payload = json.loads(raw_stdin) if raw_stdin.strip() else {}
    module = str(payload.get("module") or "recommend_discover")

    real_stdout = sys.stdout
    captured_out = io.StringIO()
    sys.stdout = captured_out
    tmp_cfg: Optional[str] = None
    try:
        v2_root = Path(args.v2_root)
        if not v2_root.is_dir():
            raise FileNotFoundError(f"v2 root directory not found: {v2_root}")

        v2_version, tmp_cfg = _bootstrap_v2_env(v2_root, payload)
        fastapi_app, router_mode = _build_v2_fastapi_app(module)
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

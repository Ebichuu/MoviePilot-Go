#!/usr/bin/env python3
"""
MoviePilot V2 Search & Media Recognition API Differential Parity Probe
(tools/v2-parity/probe_api_search_media.py)

Mounts REAL MoviePilot V2 FastAPI routers (search, media, tmdb, douban, bangumi)
over an isolated temporary CONFIG_DIR and SQLite database, points TheMovieDb,
Douban, Bangumi, and Indexer (torrents + subtitles) at shared local fake HTTP
servers on 127.0.0.1, executes the HTTP requests provided on stdin via FastAPI
TestClient, and emits structured JSON responses on stdout for Go differential checks.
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


def _build_local_indexer_config(site_id: int, site_name: str, base_url: str) -> Dict[str, Any]:
    parsed = urlparse(base_url)
    host_key = parsed.netloc or "127.0.0.1"
    domain_url = base_url.rstrip("/") + "/"
    return {
        "id": site_id,
        "name": site_name,
        "domain": domain_url,
        "url": domain_url,
        "ext_domains": [host_key],
        "encoding": "UTF-8",
        "public": True,
        "proxy": False,
        "cookie": "uid=42; pass=parity-cookie",
        "ua": "MoviePilot-Parity/1.0",
        "pri": 1,
        "timeout": 10,
        "result_num": 50,
        "search": {
            "paths": [{"path": "torrents.php", "method": "get"}],
            "params": {"search": "{keyword}", "incldead": "1"},
        },
        "torrents": {
            "list": {"selector": "table.torrents > tbody > tr:has(a[href*='details.php']), table.torrents > tr:has(a[href*='details.php'])"},
            "fields": {
                "title": {"selector": "table.torrentname a[href*='details.php']", "attribute": "title"},
                "description": {"selector": "table.torrentname span.sub-desc"},
                "details": {"selector": "table.torrentname a[href*='details.php']", "attribute": "href"},
                "download": {"selector": "a[href*='download.php']", "attribute": "href"},
                "imdbid": {"selector": "a[href*='imdb.com/title/']", "attribute": "href"},
                "size": {"selector": "td.col-size"},
                "seeders": {"selector": "td.col-seeders"},
                "leechers": {"selector": "td.col-leechers"},
                "grabs": {"selector": "td.col-grabs"},
                "date_added": {"selector": "td.col-date span", "attribute": "title"},
                "downloadvolumefactor": {
                    "case": {
                        "img.pro_free": 0,
                        "img.pro_free2up": 0,
                        "img.pro_50pctdown": 0.5,
                        "*": 1,
                    }
                },
                "uploadvolumefactor": {
                    "case": {
                        "img.pro_free2up": 2,
                        "img.pro_2up": 2,
                        "*": 1,
                    }
                },
                "labels": {"selector": "span.torrent-tag"},
            },
        },
        "subtitles": {
            "search": {
                "paths": [{"path": "subtitles.php", "method": "get"}],
                "params": {"search": "{keyword}"},
            },
            "list": {"selector": "table.subtitles > tbody > tr:has(a[href*='downloadsub.php']), table.subtitles > tr:has(a[href*='downloadsub.php'])"},
            "fields": {
                "title": {"selector": "a.sub-title"},
                "description": {"selector": "span.sub-desc"},
                "details": {"selector": "a.sub-detail", "attribute": "href"},
                "download": {"selector": "a[href*='downloadsub.php']", "attribute": "href"},
                "language": {"selector": "td.sub-lang"},
                "size": {"selector": "td.sub-size"},
                "date_added": {"selector": "td.sub-date"},
                "grabs": {"selector": "td.sub-grabs"},
                "uploader": {"selector": "td.sub-uploader"},
                "subtitle_id": {"selector": "a[href*='downloadsub.php']", "attribute": "data-subid"},
                "file_name": {"selector": "a[href*='downloadsub.php']", "attribute": "data-filename"},
            },
        },
    }


def _install_sites_helper_stub(indexer_url: str, site_id: int = 1, site_name: str = "ParityPT") -> None:
    if "app.helper.sites" in sys.modules:
        return

    stub = types.ModuleType("app.helper.sites")
    catalog: Dict[str, Dict[str, Any]] = {}
    if indexer_url:
        cfg = _build_local_indexer_config(site_id, site_name, indexer_url)
        parsed = urlparse(indexer_url)
        key = (parsed.netloc or "127.0.0.1").lower()
        catalog[key] = cfg
        catalog["127.0.0.1"] = cfg
        catalog["localhost"] = cfg

    class _SitesHelperStub:
        def __init__(self) -> None:
            self.auth_level = 2
            self.auth_version = ""
            self.indexer_version = ""

        def get_indexers(self) -> List[Dict[str, Any]]:
            if not indexer_url:
                return []
            seen = set()
            out = []
            for item in catalog.values():
                iid = item.get("id")
                if iid not in seen:
                    seen.add(iid)
                    out.append(dict(item))
            return out

        async def async_get_indexers(self) -> List[Dict[str, Any]]:
            return self.get_indexers()

        def get_indexer(self, domain: Optional[str] = None, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            if not domain or not indexer_url:
                return None
            raw = str(domain).strip().lower()
            if raw in catalog:
                return dict(catalog[raw])
            parsed = urlparse(raw if "://" in raw else "http://" + raw)
            if parsed.netloc in catalog:
                return dict(catalog[parsed.netloc])
            if parsed.hostname and parsed.hostname in catalog:
                return dict(catalog[parsed.hostname])
            return None

        async def async_get_indexer(self, domain: Optional[str] = None, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            return self.get_indexer(domain)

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


def _bootstrap_v2_env(v2_root: Path, payload: Dict[str, Any]) -> tuple[str, str]:
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    api_token = str(payload.get("api_token") or "parity-sm-api-token")
    jwt_secret = str(payload.get("jwt_secret") or "parity-sm-jwt-secret")
    resource_secret = str(payload.get("resource_secret") or "parity-sm-resource-secret")
    tmdb_url = str(payload.get("tmdb_url") or "").rstrip("/")
    douban_url = str(payload.get("douban_url") or "").rstrip("/")
    bangumi_url = str(payload.get("bangumi_url") or "").rstrip("/")
    indexer_url = str(payload.get("indexer_url") or "").rstrip("/")

    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-api-sm-probe-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["API_TOKEN"] = api_token
    os.environ["SECRET_KEY"] = jwt_secret
    os.environ["RESOURCE_SECRET_KEY"] = resource_secret
    os.environ["COOKIECLOUD_ENABLE_LOCAL"] = "false"
    os.environ["MEDIA_RECOGNIZE_SHARE"] = "false"
    os.environ["AI_AGENT_ENABLE"] = "false"
    os.environ["AI_RECOMMEND_ENABLED"] = "false"
    os.environ["RECOGNIZE_SOURCE"] = "themoviedb"
    os.environ["SEARCH_SOURCE"] = "themoviedb,douban,bangumi"
    os.environ["TMDB_LOCALE"] = "zh-CN"
    os.environ["TMDB_API_KEY"] = "parity-tmdb-key"
    if tmdb_url:
        tmdb_host = urlparse(tmdb_url).netloc
        os.environ["TMDB_API_DOMAIN"] = tmdb_host
        os.environ["TMDB_IMAGE_DOMAIN"] = tmdb_host

    _install_offline_network_guard()
    _install_missing_optional_stubs()
    _install_sites_helper_stub(indexer_url, site_id=1, site_name="ParityPT")

    from app.db.init import init_db

    init_db()

    from app.core.config import settings
    from app.core.module import ModuleManager
    from app.db import SessionFactory
    from app.db.models.site import Site
    from app.db.models.user import User
    from app.db.systemconfig_oper import SystemConfigOper
    from app.helper.server import MoviePilotServerHelper
    from app.schemas.types import SystemConfigKey
    from app.utils.system import SystemUtils

    SystemUtils.is_docker = staticmethod(lambda: False)

    settings.API_TOKEN = api_token
    settings.SECRET_KEY = jwt_secret
    settings.RESOURCE_SECRET_KEY = resource_secret
    settings.COOKIECLOUD_ENABLE_LOCAL = False
    settings.MEDIA_RECOGNIZE_SHARE = False
    settings.AI_AGENT_ENABLE = False
    settings.AI_RECOMMEND_ENABLED = False
    settings.RECOGNIZE_SOURCE = "themoviedb"
    settings.SEARCH_SOURCE = "themoviedb,douban,bangumi"
    settings.TMDB_LOCALE = "zh-CN"
    settings.TMDB_API_KEY = "parity-tmdb-key"
    if tmdb_url:
        tmdb_host = urlparse(tmdb_url).netloc
        settings.TMDB_API_DOMAIN = tmdb_host
        settings.TMDB_IMAGE_DOMAIN = tmdb_host

    # Seed superuser for API_TOKEN / X-API-KEY / Bearer auth.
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

    # Disable outbound recognize-share calls to moviepilot.org.
    async def _no_recognize_share(*_args: Any, **_kwargs: Any) -> None:
        return None

    MoviePilotServerHelper.async_query_recognize_share = staticmethod(_no_recognize_share)
    MoviePilotServerHelper.query_recognize_share = staticmethod(lambda *_a, **_kw: None)

    # Patch TMDB URL builder to use http:// for local 127.0.0.1 / localhost fake server.
    from app.modules.themoviedb.tmdbv3api.tmdb import TMDb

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

    # Point Douban and Bangumi API clients at our shared local fake servers.
    from app.modules.douban.apiv2 import DoubanApi
    from app.modules.bangumi.bangumi import BangumiApi

    if douban_url:
        DoubanApi._base_url = douban_url + "/api/v2"
    if bangumi_url:
        BangumiApi._base_url = bangumi_url + "/"

    # Wire ONLY deterministic local modules into ModuleManager.
    mm = ModuleManager()
    mm._modules = {}
    mm._running_modules = {}

    from app.modules.themoviedb import TheMovieDbModule
    from app.modules.douban import DoubanModule
    from app.modules.bangumi import BangumiModule
    from app.modules.indexer import IndexerModule
    from app.modules.filemanager.storages.local import LocalStorage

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

    indexer_mod = IndexerModule()
    indexer_mod.init_module()
    mm._modules["IndexerModule"] = indexer_mod
    mm._running_modules["IndexerModule"] = indexer_mod

    # Wire FileManagerModule if scrape is exercised so LocalStorage writes NFO cleanly.
    if str(payload.get("module") or "") == "media":
        try:
            from app.modules.filemanager import FileManagerModule

            fm_mod = FileManagerModule()
            fm_mod.init_module()
            mm._modules["FileManagerModule"] = fm_mod
            mm._running_modules["FileManagerModule"] = fm_mod
        except Exception:
            pass

    # Seed local fake PT site in SQLite + IndexerSites when running search suite.
    if indexer_url:
        parsed_idx = urlparse(indexer_url)
        idx_domain = parsed_idx.netloc or "127.0.0.1"
        with SessionFactory() as db:
            db.add(
                Site(
                    id=1,
                    name="ParityPT",
                    domain=idx_domain,
                    url=indexer_url + "/",
                    pri=1,
                    cookie="uid=42; pass=parity-cookie",
                    ua="MoviePilot-Parity/1.0",
                    proxy=0,
                    render=0,
                    public=1,
                    timeout=10,
                    is_active=True,
                )
            )
            db.commit()
        SystemConfigOper().set(SystemConfigKey.IndexerSites, [1])

    # Avoid downloading external images during scrape (no https://image.tmdb.org).
    if tmdb_url:
        orig_tmdb_img_url = settings.TMDB_IMAGE_URL

        def _local_tmdb_img_url(path: str, prefix: str = "original") -> str:
            if not path:
                return ""
            if str(path).startswith(("http://", "https://")):
                return str(path)
            return f"http://{settings.TMDB_IMAGE_DOMAIN}/t/p/{prefix}{path}"

        try:
            settings.TMDB_IMAGE_URL = _local_tmdb_img_url  # type: ignore[assignment]
        except Exception:
            pass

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
    from fastapi import APIRouter
    from app.core.config import settings
    from app.factory import create_app
    from app.api.apiv2_utils import API_V2_STR
    from app.api.endpoints import search, media, tmdb, douban, bangumi

    target_app = create_app()
    subset_v1 = APIRouter()
    subset_v1.include_router(search.router, prefix="/search", tags=["search"])
    subset_v1.include_router(media.router, prefix="/media", tags=["media"])
    subset_v1.include_router(tmdb.router, prefix="/tmdb", tags=["tmdb"])
    subset_v1.include_router(douban.router, prefix="/douban", tags=["douban"])
    subset_v1.include_router(bangumi.router, prefix="/bangumi", tags=["bangumi"])

    target_app.include_router(subset_v1, prefix=settings.API_V1_STR)
    target_app.include_router(subset_v1, prefix=API_V2_STR)
    return target_app, "search_media_target_routers"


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

        # Clear TestClient cookie jar between requests so unauth cases don't inherit prior cookies.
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
    parser = argparse.ArgumentParser(description="MoviePilot V2 Search & Media API differential parity probe")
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

        v2_version, tmp_cfg = _bootstrap_v2_env(v2_root, payload)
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

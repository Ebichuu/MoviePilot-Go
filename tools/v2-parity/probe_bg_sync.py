#!/usr/bin/env python3
"""
MoviePilot V2 Background Sync Workflows Differential Parity Probe
(tools/v2-parity/probe_bg_sync.py)

Runs REAL MoviePilot V2 non-HTTP background sync workflows over an isolated
temporary CONFIG_DIR and SQLite database against shared local fake HTTP servers
on 127.0.0.1, emitting structured JSON snapshots on stdout for Go differential
parity verification:

1. mode == "site_sync" (`diff_bg_site_sync`):
   - Runs REAL V2 `SiteChain.test`, `SiteUtils.is_logged_in`, `SiteUtils.is_checkin`,
     `SiteStatistic` DB updates, `SiteChain.refresh_userdatas` / `refresh_userdata`,
     `IndexerModule.refresh_userdata`, and `NexusPhpSiteUserInfo` HTML parser
     (`app/modules/indexer/parser/nexus_php.py`) against the shared local fake
     NexusPHP HTTP site server.
   - Note on closed-source V2 module:
     Stock open-source `moviepilot_v2` checkouts omit the closed-source
     `app.helper.sites` (`SitesHelper`) package. This probe installs a minimal,
     deterministic `SitesHelper` stub populated exclusively from the shared
     `seed_sites` JSON fixture so V2's real open-source `SiteChain`, `IndexerModule`,
     `SiteOper`, and `NexusPhpSiteUserInfo` HTML parsers execute end-to-end.

2. mode == "mediaserver_sync" (`diff_bg_mediaserver_sync`):
   - Runs REAL V2 `MediaServerChain.sync` with real `EmbyModule` and `JellyfinModule`
     against shared local fake Emby & Jellyfin HTTP servers across Phase 1 (initial
     full sync: Movies + nested folders + multi-season TV Series) and Phase 2
     (incremental sync: +1 movie, +1 TV episode, -1 removed movie -> stale prune),
     emitting the persisted `MediaServerItem` DB snapshots after each phase.
"""

from __future__ import annotations

import argparse
import importlib.abc
import importlib.machinery
import io
import json
import os
import shutil
import socket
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
    absent in lightweight parity venvs and unrelated to the tested workflows."""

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
        ("plexapi", "plexapi"),
        ("pywebpush", "pywebpush"),
        ("playwright", "playwright"),
    ]
    for pkg_name, stub_prefix in optional_checks:
        try:
            __import__(pkg_name)
        except ImportError:
            missing_prefixes.append(stub_prefix)

    if missing_prefixes:
        sys.meta_path.insert(0, _OptionalPrefixFinder(missing_prefixes))


def _install_sites_helper_stub(seed_indexers: List[Dict[str, Any]]) -> str:
    """Install a deterministic SitesHelper stub because stock open-source
    moviepilot_v2 checkouts omit the closed-source app.helper.sites module."""
    note = (
        "Closed-source app.helper.sites (SitesHelper) is stubbed with fixture site metadata "
        "only; real open-source SiteChain, IndexerModule, SiteOper, SiteUtils, and "
        "app.modules.indexer.parser.nexus_php.NexusPhpSiteUserInfo execute live."
    )
    if "app.helper.sites" in sys.modules:
        return note

    stub = types.ModuleType("app.helper.sites")
    ordered = [dict(item) for item in (seed_indexers or [])]
    by_domain = {str(item.get("domain") or "").strip().lower(): dict(item) for item in ordered}

    class _SitesHelperStub:
        def __init__(self) -> None:
            self.auth_level = 2
            self.auth_version = ""
            self.indexer_version = ""

        def get_indexers(self) -> List[Dict[str, Any]]:
            return [dict(item) for item in ordered]

        def get_indexer(self, domain: Optional[str] = None, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            if not domain:
                return None
            return by_domain.get(str(domain).strip().lower())

        async def async_get_indexer(self, domain: Optional[str] = None, *_args: Any, **_kwargs: Any) -> Optional[Dict[str, Any]]:
            return self.get_indexer(domain)

        def get_authsites(self) -> Dict[str, Any]:
            return {}

        def get_indexsites(self) -> Dict[str, Any]:
            return {
                dom: {
                    "name": item.get("name"),
                    "url": item.get("url") or item.get("domain"),
                    "public": bool(item.get("public")),
                }
                for dom, item in by_domain.items()
            }

        def check(self, *_args: Any, **_kwargs: Any):
            return False, ""

    stub.SitesHelper = _SitesHelperStub
    sys.modules["app.helper.sites"] = stub
    return note


def _read_v2_version(v2_root: Path) -> str:
    version_py = v2_root / "version.py"
    if not version_py.exists():
        return ""
    ns: Dict[str, Any] = {}
    try:
        exec(version_py.read_text(encoding="utf-8"), ns)
        return str(ns.get("APP_VERSION", ""))
    except Exception:
        return ""


def _run_site_sync(v2_root: Path, payload: Dict[str, Any]) -> tuple[Dict[str, Any], str]:
    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-bg-site-sync-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["COOKIECLOUD_ENABLE_LOCAL"] = "false"
    os.environ["DEV"] = "true"

    _install_offline_network_guard()
    _install_missing_optional_stubs()

    seed_sites = payload.get("seed_sites") or []
    stub_note = _install_sites_helper_stub(seed_sites)

    from app.db.init import init_db

    init_db()

    from app.chain.site import SiteChain
    from app.core.config import settings
    from app.core.event import eventmanager
    from app.core.module import ModuleManager
    from app.db import SessionFactory
    from app.db.models.site import Site
    from app.db.models.sitestatistic import SiteStatistic
    from app.db.models.siteuserdata import SiteUserData
    from app.modules.indexer import IndexerModule
    from app.schemas.types import EventType
    from app.utils.http import RequestUtils
    from app.utils.site import SiteUtils
    from app.utils.system import SystemUtils

    SystemUtils.is_docker = staticmethod(lambda: False)
    settings.COOKIECLOUD_ENABLE_LOCAL = False
    settings.SITE_MESSAGE = bool(payload.get("site_message", False))

    mm = ModuleManager()
    mm._modules = {}
    mm._running_modules = {}

    im = IndexerModule()
    im.init_module()
    mm._modules["IndexerModule"] = im
    mm._running_modules["IndexerModule"] = im

    # Seed Site rows in isolated SQLite DB.
    with SessionFactory() as db:
        for item in seed_sites:
            db.add(
                Site(
                    id=item.get("id"),
                    name=item["name"],
                    domain=item["domain"],
                    url=item["url"],
                    pri=int(item.get("pri", 1)),
                    cookie=item.get("cookie"),
                    ua=item.get("ua"),
                    apikey=item.get("apikey"),
                    token=item.get("token"),
                    proxy=int(item.get("proxy", 0)),
                    render=int(item.get("render", 0)),
                    public=int(item.get("public", 0)),
                    timeout=int(item.get("timeout", 5)),
                    is_active=bool(item.get("is_active", True)),
                )
            )
        db.commit()

    # Observe SiteRefreshed events and notifications without outbound push calls.
    refreshed_events: List[Dict[str, Any]] = []
    real_send_event = eventmanager.send_event

    def _observed_send_event(etype: Any, data: Any = None, *args: Any, **kwargs: Any):
        if etype == EventType.SiteRefreshed:
            refreshed_events.append(dict(data or {}))
        return real_send_event(etype, data, *args, **kwargs)

    eventmanager.send_event = _observed_send_event

    notifications: List[Dict[str, Any]] = []
    site_chain = SiteChain()

    def _capture_post_message(message: Any, *_args: Any, **_kwargs: Any):
        if message is not None:
            notifications.append(
                {
                    "title": str(getattr(message, "title", "") or ""),
                    "text": str(getattr(message, "text", "") or ""),
                    "link": str(getattr(message, "link", "") or ""),
                }
            )

    site_chain.post_message = _capture_post_message

    # Part A: Site Signin & Connectivity scenarios.
    signin_results: Dict[str, Any] = {}
    already_markers = (
        "已经签到",
        "已签到",
        "今日已签",
        "重复签到",
        "已经打过卡",
        "already signed",
        "already attended",
        "already checked in",
    )

    for case in payload.get("signin_cases") or []:
        cid = str(case["id"])
        domain = str(case["domain"])
        index_url = str(case.get("url") or "")
        att_url = str(case.get("attendance_url") or "")
        cookie = str(case.get("cookie") or "")
        ua = str(case.get("ua") or settings.USER_AGENT)
        is_active = bool(case.get("is_active", True))

        if not is_active:
            signin_results[cid] = {
                "domain": domain,
                "skipped": True,
                "test_ok": False,
                "test_message": "站点未启用",
                "index_logged_in": False,
                "index_checked_in": False,
                "attendance_status_code": 0,
                "attendance_logged_in": False,
                "attendance_checked_in": False,
                "attendance_already_signed": False,
                "signed": False,
                "stat_success": 0,
                "stat_fail": 0,
                "stat_lst_state": 0,
            }
            continue

        test_ok, test_msg = site_chain.test(domain)

        idx_res = RequestUtils(cookies=cookie, ua=ua, timeout=5).get_res(url=index_url)
        idx_html = idx_res.text if idx_res is not None and idx_res.status_code == 200 else ""
        idx_logged_in = bool(idx_html and SiteUtils.is_logged_in(idx_html))
        idx_checked_in = bool(idx_logged_in and SiteUtils.is_checkin(idx_html))

        att_res = RequestUtils(cookies=cookie, ua=ua, timeout=5).get_res(url=att_url)
        att_code = int(att_res.status_code) if att_res is not None else 0
        att_html = att_res.text if att_res is not None and att_res.status_code == 200 else ""
        att_logged_in = bool(att_html and SiteUtils.is_logged_in(att_html))
        att_checked_in = bool(att_logged_in and SiteUtils.is_checkin(att_html))
        lower_att = att_html.lower()
        att_already = bool(att_logged_in and any(m in lower_att for m in already_markers))
        signed = bool(att_code == 200 and att_logged_in and att_checked_in)

        stat_success = 0
        stat_fail = 0
        stat_lst_state = 0
        with SessionFactory() as db:
            stat = db.query(SiteStatistic).filter(SiteStatistic.domain == domain).first()
            if stat is not None:
                stat_success = int(stat.success or 0)
                stat_fail = int(stat.fail or 0)
                stat_lst_state = int(stat.lst_state or 0)

        signin_results[cid] = {
            "domain": domain,
            "skipped": False,
            "test_ok": bool(test_ok),
            "test_message": str(test_msg or ""),
            "index_logged_in": idx_logged_in,
            "index_checked_in": idx_checked_in,
            "attendance_status_code": att_code,
            "attendance_logged_in": att_logged_in,
            "attendance_checked_in": att_checked_in,
            "attendance_already_signed": att_already,
            "signed": signed,
            "stat_success": stat_success,
            "stat_fail": stat_fail,
            "stat_lst_state": stat_lst_state,
        }

    # Part B: Site Userdata Refresh (`SiteChain.refresh_userdatas` -> real `NexusPhpSiteUserInfo`).
    refreshed_map = site_chain.refresh_userdatas() or {}
    parsed_userdata: Dict[str, Any] = {}
    for site_name, ud in refreshed_map.items():
        if ud is not None:
            parsed_userdata[str(site_name)] = ud.model_dump()

    db_userdata: List[Dict[str, Any]] = []
    with SessionFactory() as db:
        rows = db.query(SiteUserData).order_by(SiteUserData.domain.asc(), SiteUserData.id.asc()).all()
        for row in rows:
            db_userdata.append(
                {
                    "domain": row.domain,
                    "name": row.name,
                    "username": row.username,
                    "userid": row.userid,
                    "user_level": row.user_level,
                    "join_at": row.join_at,
                    "bonus": float(row.bonus or 0),
                    "upload": float(row.upload or 0),
                    "download": float(row.download or 0),
                    "ratio": float(row.ratio or 0),
                    "seeding": float(row.seeding or 0),
                    "leeching": float(row.leeching or 0),
                    "seeding_size": float(row.seeding_size or 0),
                    "leeching_size": float(row.leeching_size or 0),
                    "seeding_info": row.seeding_info if row.seeding_info is not None else [],
                    "message_unread": int(row.message_unread or 0),
                    "message_unread_contents": (
                        row.message_unread_contents if row.message_unread_contents is not None else []
                    ),
                    "err_msg": row.err_msg or "",
                    "updated_day": row.updated_day or "",
                }
            )

    return (
        {
            "ok": True,
            "mode": "site_sync",
            "v2_version": _read_v2_version(v2_root),
            "python_version": sys.version.split()[0],
            "stub_note": stub_note,
            "signin_results": signin_results,
            "parsed_userdata": parsed_userdata,
            "db_userdata": db_userdata,
            "refreshed_events": refreshed_events,
            "notifications": notifications,
        },
        tmp_cfg,
    )


def _snapshot_mediaserver_items() -> List[Dict[str, Any]]:
    from app.db import SessionFactory
    from app.db.models.mediaserver import MediaServerItem

    out: List[Dict[str, Any]] = []
    with SessionFactory() as db:
        rows = (
            db.query(MediaServerItem)
            .order_by(MediaServerItem.server.asc(), MediaServerItem.item_id.asc())
            .all()
        )
        for row in rows:
            raw_seasons = row.seasoninfo or {}
            norm_seasons: Dict[str, List[int]] = {}
            if isinstance(raw_seasons, dict):
                for sk, eps in raw_seasons.items():
                    ep_list = sorted(int(e) for e in (eps or []))
                    norm_seasons[str(sk)] = ep_list
            out.append(
                {
                    "server": row.server or "",
                    "library": row.library or "",
                    "item_id": row.item_id or "",
                    "item_type": row.item_type or "",
                    "title": row.title or "",
                    "original_title": row.original_title or "",
                    "year": str(row.year) if row.year is not None else "",
                    "tmdbid": int(row.tmdbid) if row.tmdbid is not None else 0,
                    "imdbid": row.imdbid or "",
                    "tvdbid": row.tvdbid or "",
                    "path": row.path or "",
                    "seasoninfo": norm_seasons,
                }
            )
    return out


def _run_mediaserver_sync(v2_root: Path, payload: Dict[str, Any]) -> tuple[Dict[str, Any], str]:
    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-bg-ms-sync-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["COOKIECLOUD_ENABLE_LOCAL"] = "false"
    os.environ["DEV"] = "true"

    _install_offline_network_guard()
    _install_missing_optional_stubs()
    _install_sites_helper_stub([])

    from app.db.init import init_db

    init_db()

    import requests

    from app.chain.mediaserver import MediaServerChain
    from app.core.config import settings
    from app.core.module import ModuleManager
    from app.db.systemconfig_oper import SystemConfigOper
    from app.modules.emby import EmbyModule
    from app.modules.jellyfin import JellyfinModule
    from app.utils.system import SystemUtils

    SystemUtils.is_docker = staticmethod(lambda: False)
    settings.COOKIECLOUD_ENABLE_LOCAL = False

    mm = ModuleManager()
    mm._modules = {}
    mm._running_modules = {}

    sys_cfg = SystemConfigOper()
    for key, val in (payload.get("seed_settings") or {}).items():
        sys_cfg.set(key, val)

    # Wire REAL EmbyModule and JellyfinModule pointed at shared local fake servers.
    emby_mod = EmbyModule()
    emby_mod.init_module()
    mm._modules["EmbyModule"] = emby_mod
    mm._running_modules["EmbyModule"] = emby_mod

    jf_mod = JellyfinModule()
    jf_mod.init_module()
    mm._modules["JellyfinModule"] = jf_mod
    mm._running_modules["JellyfinModule"] = jf_mod

    control_urls = payload.get("phase_control_urls") or []
    ms_chain = MediaServerChain()

    def _set_phase(phase: int) -> None:
        for url in control_urls:
            resp = requests.post(f"{url}?phase={phase}", timeout=5)
            resp.raise_for_status()

    # Phase 1: Initial full sync (Movies + nested folder + multi-season TV Series).
    _set_phase(1)
    ms_chain.sync()
    phase1_items = _snapshot_mediaserver_items()

    # Wait briefly so Phase 2 sync_time (`%Y-%m-%d %H:%M:%S.%f`) is strictly newer.
    time.sleep(0.02)

    # Phase 2: Incremental sync (+1 new movie, +1 TV episode, -1 removed movie).
    _set_phase(2)
    ms_chain.sync()
    phase2_items = _snapshot_mediaserver_items()

    # Phase 3 (optional): Disable Jellyfin server in MediaServers and re-sync to verify
    # `delete_excluded_servers` prunes excluded server rows while preserving Emby rows.
    phase3_items: Optional[List[Dict[str, Any]]] = None
    phase3_servers = payload.get("phase3_media_servers")
    if phase3_servers is not None:
        time.sleep(0.02)
        sys_cfg.set("MediaServers", phase3_servers)
        emby_mod.init_module()
        jf_mod.init_module()
        ms_chain.sync()
        phase3_items = _snapshot_mediaserver_items()

    return (
        {
            "ok": True,
            "mode": "mediaserver_sync",
            "v2_version": _read_v2_version(v2_root),
            "python_version": sys.version.split()[0],
            "phase1_items": phase1_items,
            "phase2_items": phase2_items,
            "phase3_items": phase3_items,
        },
        tmp_cfg,
    )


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
    # Align Python process timezone with V2 settings.TZ / Go siteUserDataLocation()
    # (defaults to Asia/Shanghai) so updated_day matches on UTC Ubuntu CI runners.
    if not os.environ.get("TZ"):
        os.environ["TZ"] = os.environ.get("MOVIEPILOT_TIMEZONE") or "Asia/Shanghai"
    if hasattr(time, "tzset"):
        time.tzset()

    parser = argparse.ArgumentParser(
        description="MoviePilot V2 Background Sync Workflows differential parity probe"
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

        root_str = str(v2_root.resolve())
        if root_str not in sys.path:
            sys.path.insert(0, root_str)

        mode = str(payload.get("mode") or "")
        if mode == "site_sync":
            response, tmp_cfg = _run_site_sync(v2_root, payload)
        elif mode == "mediaserver_sync":
            response, tmp_cfg = _run_mediaserver_sync(v2_root, payload)
        else:
            raise ValueError(f"unsupported probe mode: {mode!r}")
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

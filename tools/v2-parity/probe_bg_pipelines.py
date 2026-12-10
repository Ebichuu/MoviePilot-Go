#!/usr/bin/env python3
"""
MoviePilot V2 Background Pipelines Differential Parity Probe
(tools/v2-parity/probe_bg_pipelines.py)

Executes REAL MoviePilot V2 background workflows from a local checkout (--v2-root)
against shared local fake HTTP servers (qBittorrent / RSS XML / .torrent server)
and isolated temporary directories & SQLite databases, emitting structured JSON
results on stdout for Go-vs-V2 differential checks across 3 flows:
  1) download_transfer     (TransferChain.process)
  2) subscribe_refresh_rss (SubscribeChain.refresh / match / search)
  3) delete_linkage        (delete_transfer_history -> DownloadFileDeleted -> DownloadChain,
                            move-mode _can_delete_torrent, remove_downloading)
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


class _OptionalStubModule(types.ModuleType):
    def __init__(self, name: str) -> None:
        super().__init__(name)
        self.__path__ = []

    def __getattr__(self, item: str) -> Any:
        if item.startswith("__") and item.endswith("__"):
            raise AttributeError(item)
        return _OptionalDummy()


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


def _install_sites_helper_stub(seed_indexers: Dict[str, Dict[str, Any]]) -> None:
    if "app.helper.sites" in sys.modules:
        return
    stub = types.ModuleType("app.helper.sites")
    catalog = {str(k).lower(): dict(v) for k, v in (seed_indexers or {}).items()}

    class _SitesHelperStub:
        def __init__(self) -> None:
            self.auth_level = 2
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
            return {}

        def get_indexsites(self) -> Dict[str, Any]:
            return {
                dom: {"name": item.get("name"), "url": item.get("url"), "public": bool(item.get("public"))}
                for dom, item in catalog.items()
            }

        def check(self, *_args: Any, **_kwargs: Any):
            return True, "ok"

        def check_user(self, *_args: Any, **_kwargs: Any):
            return False, "stub"

    stub.SitesHelper = _SitesHelperStub
    sys.modules["app.helper.sites"] = stub


def _build_v2_mediainfo(entry: Dict[str, Any]):
    from app.core.context import MediaInfo
    from app.schemas.types import MediaType

    mi = MediaInfo()
    mtype_raw = str(entry.get("type") or "").strip().lower()
    if mtype_raw in ("tv", "电视剧"):
        mi.type = MediaType.TV
    else:
        mi.type = MediaType.MOVIE
    mi.title = str(entry.get("title") or "")
    if entry.get("original_title"):
        mi.original_title = str(entry["original_title"])
    if entry.get("year"):
        mi.year = str(entry["year"])
    if entry.get("tmdbid"):
        mi.tmdb_id = int(entry["tmdbid"])
        mi.media_source = "themoviedb"
        mi.media_id = str(entry["tmdbid"])
    if entry.get("imdbid"):
        mi.imdb_id = str(entry["imdbid"])
    if entry.get("category"):
        mi.category = str(entry["category"])
    if entry.get("original_language"):
        mi.original_language = str(entry["original_language"])
    if entry.get("names"):
        mi.names = list(entry["names"])
    if entry.get("seasons"):
        mi.seasons = {int(k): list(v) for k, v in entry["seasons"].items()}
    if entry.get("season_years"):
        mi.season_years = {int(k): str(v) for k, v in entry["season_years"].items()}
    elif mi.type == MediaType.TV and mi.year:
        mi.season_years = {1: str(mi.year)}
    return mi


def _install_offline_media_catalog(catalog: List[Dict[str, Any]]) -> None:
    """Install a deterministic offline recognize_media/recognize_by_meta lookup
    matching the shared JSON fixture catalog (zero outbound TMDB HTTP calls)."""
    from app.chain import ChainBase
    from app.chain.media import MediaChain
    from app.schemas.types import MediaType

    by_tmdb: Dict[int, Dict[str, Any]] = {}
    by_norm_title: Dict[str, Dict[str, Any]] = {}
    for item in catalog or []:
        if item.get("tmdbid"):
            by_tmdb[int(item["tmdbid"])] = item
        for name in [item.get("title"), item.get("original_title"), *(item.get("names") or [])]:
            if name:
                by_norm_title[str(name).strip().lower()] = item

    def _lookup(meta=None, mtype=None, tmdbid=None, **_kwargs):
        if tmdbid is not None:
            try:
                entry = by_tmdb.get(int(tmdbid))
                if entry:
                    return _build_v2_mediainfo(entry)
            except (TypeError, ValueError):
                pass
        candidates = []
        if meta is not None:
            for attr in ("name", "cn_name", "en_name", "title"):
                val = getattr(meta, attr, None)
                if val:
                    candidates.append(str(val).strip().lower())
        for key in candidates:
            entry = by_norm_title.get(key)
            if entry:
                if mtype is not None:
                    em = MediaType.TV if str(entry.get("type") or "").lower() in ("tv", "电视剧") else MediaType.MOVIE
                    if mtype != MediaType.UNKNOWN and em != mtype:
                        continue
                return _build_v2_mediainfo(entry)
        return None

    def _fake_recognize_media(self, meta=None, mtype=None, tmdbid=None, **_kwargs):
        return _lookup(meta=meta, mtype=mtype, tmdbid=tmdbid)

    def _fake_recognize_by_meta(self, metainfo=None, **_kwargs):
        return _lookup(meta=metainfo, mtype=getattr(metainfo, "type", None))

    ChainBase.recognize_media = _fake_recognize_media
    MediaChain.recognize_media = _fake_recognize_media
    MediaChain.recognize_by_meta = _fake_recognize_by_meta
    ChainBase.obtain_images = lambda _self, mediainfo, **_kw: mediainfo
    MediaChain.obtain_images = lambda _self, mediainfo, **_kw: mediainfo


def _bootstrap_v2(v2_root: Path, payload: Dict[str, Any]) -> tuple[str, str]:
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-bg-probe-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    tz_name = os.environ.get("MOVIEPILOT_TIMEZONE") or os.environ.get("TZ") or "Asia/Shanghai"
    os.environ["TZ"] = tz_name
    if hasattr(time, "tzset"):
        time.tzset()
    os.environ["API_TOKEN"] = "bg-parity-token"
    os.environ["COOKIECLOUD_ENABLE_LOCAL"] = "false"

    _install_offline_network_guard()
    _install_missing_optional_stubs()
    _install_sites_helper_stub(payload.get("seed_indexers") or {})

    from app.db.init import init_db

    init_db()

    from app.core.config import settings
    from app.core.module import ModuleManager
    from app.db.systemconfig_oper import SystemConfigOper
    from app.helper.server import MoviePilotServerHelper
    from app.schemas.types import SystemConfigKey
    from app.utils.system import SystemUtils

    SystemUtils.is_docker = staticmethod(lambda: False)
    settings.TZ = tz_name
    settings.TORRENT_TAG = str(payload.get("torrent_tag") or "MOVIEPILOT")
    settings.SUBSCRIBE_MODE = "rss"
    settings.RECOGNIZE_SOURCE = "themoviedb"
    settings.TRANSFER_THREADS = 1
    if payload.get("movie_rename_format"):
        settings.MOVIE_RENAME_FORMAT = str(payload["movie_rename_format"])
    if payload.get("tv_rename_format"):
        settings.TV_RENAME_FORMAT = str(payload["tv_rename_format"])
    Path(settings.TEMP_PATH).mkdir(parents=True, exist_ok=True)
    Path(settings.CACHE_PATH).mkdir(parents=True, exist_ok=True)

    async def _no_recognize_share(*_args: Any, **_kwargs: Any) -> None:
        return None

    MoviePilotServerHelper.async_query_recognize_share = staticmethod(_no_recognize_share)
    MoviePilotServerHelper.subscribe_add = staticmethod(lambda *_a, **_kw: None)
    MoviePilotServerHelper.subscribe_statistic = staticmethod(lambda *_a, **_kw: None)

    # Clear auto-loaded modules so we wire ONLY the deterministic real V2 modules needed.
    mm = ModuleManager()
    mm._modules = {}
    mm._running_modules = {}

    sys_cfg = SystemConfigOper()
    downloaders_cfg: List[Dict[str, Any]] = []
    default_dl = str(payload.get("default_downloader") or "").strip()
    if payload.get("qb_url"):
        is_default = (default_dl == "qBittorrent") or (not default_dl)
        downloaders_cfg.append(
            {
                "name": "qBittorrent",
                "type": "qbittorrent",
                "default": is_default,
                "enabled": True,
                "config": {
                    "host": str(payload["qb_url"]),
                    "username": "admin",
                    "password": "parity-password",
                    "category": False,
                    "sequentail": False,
                    "force_resume": False,
                    "first_last_piece": False,
                },
            }
        )
    if payload.get("tr_url"):
        is_default = (default_dl == "Transmission") or (not payload.get("qb_url"))
        downloaders_cfg.append(
            {
                "name": "Transmission",
                "type": "transmission",
                "default": is_default,
                "enabled": True,
                "config": {
                    "host": str(payload["tr_url"]),
                    "username": "admin",
                    "password": "parity-password",
                },
            }
        )
    if downloaders_cfg:
        sys_cfg.set(SystemConfigKey.Downloaders, downloaders_cfg)

    for key, val in (payload.get("seed_settings") or {}).items():
        sys_cfg.set(key, val)

    # Wire real V2 FileManagerModule (LocalStorage + TransHandler)
    from app.modules.filemanager import FileManagerModule

    fm = FileManagerModule()
    fm.init_module()
    mm._modules["FileManagerModule"] = fm
    mm._running_modules["FileManagerModule"] = fm

    # Wire real V2 QbittorrentModule pointed at shared local fake qBittorrent
    if payload.get("qb_url"):
        from app.modules.qbittorrent import QbittorrentModule

        qbm = QbittorrentModule()
        qbm.init_module()
        mm._modules["QbittorrentModule"] = qbm
        mm._running_modules["QbittorrentModule"] = qbm

    # Wire real V2 TransmissionModule pointed at shared local fake Transmission RPC
    if payload.get("tr_url"):
        from app.modules.transmission import TransmissionModule

        trm = TransmissionModule()
        trm.init_module()
        mm._modules["TransmissionModule"] = trm
        mm._running_modules["TransmissionModule"] = trm

    # Wire real V2 FilterModule
    from app.modules.filter import FilterModule

    flt = FilterModule()
    flt.init_module()
    mm._modules["FilterModule"] = flt
    mm._running_modules["FilterModule"] = flt

    # Install deterministic offline media catalog
    if payload.get("media_catalog") is not None:
        _install_offline_media_catalog(payload.get("media_catalog") or [])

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


def _snapshot_dir_tree(root: Path) -> Dict[str, str]:
    out: Dict[str, str] = {}
    if not root.exists():
        return out
    for dirpath, _dirnames, filenames in os.walk(root):
        for fname in filenames:
            fp = Path(dirpath) / fname
            rel = fp.relative_to(root).as_posix()
            try:
                out[rel] = fp.read_text(encoding="utf-8", errors="replace")
            except Exception:
                out[rel] = ""
    return dict(sorted(out.items()))


def _run_download_transfer(payload: Dict[str, Any]) -> Dict[str, Any]:
    from app.chain.transfer import TransferChain
    from app.db import SessionFactory
    from app.db.models.downloadhistory import DownloadHistory
    from app.db.models.transferhistory import TransferHistory

    # Seed DownloadHistory rows if provided
    with SessionFactory() as db:
        for item in payload.get("seed_download_history") or []:
            db.add(
                DownloadHistory(
                    path=str(item.get("path") or ""),
                    type=str(item.get("type") or "电影"),
                    title=str(item.get("title") or ""),
                    year=str(item.get("year") or ""),
                    tmdbid=item.get("tmdbid"),
                    imdbid=item.get("imdbid"),
                    downloader=str(item.get("downloader") or "qBittorrent"),
                    download_hash=str(item.get("download_hash") or ""),
                    torrent_name=str(item.get("torrent_name") or ""),
                    media_category=item.get("media_category"),
                    date="2026-01-01 00:00:00",
                )
            )
        for item in payload.get("seed_transfer_history") or []:
            src_posix = Path(str(item.get("src") or "")).as_posix()
            dest_posix = Path(str(item.get("dest") or "")).as_posix() if item.get("dest") else ""
            db.add(
                TransferHistory(
                    src=src_posix,
                    src_storage="local",
                    dest=dest_posix,
                    dest_storage="local",
                    mode=str(item.get("mode") or "copy"),
                    type=str(item.get("type") or "电影"),
                    title=str(item.get("title") or ""),
                    year=str(item.get("year") or ""),
                    tmdbid=item.get("tmdbid"),
                    download_hash=str(item.get("download_hash") or ""),
                    status=bool(item.get("status", True)),
                    date="2026-01-01 00:00:00",
                )
            )
        db.commit()

    chain = TransferChain()
    # Disable async notification/scraping side effects that do not affect transfer files/history/tags
    chain.post_message = lambda *_a, **_kw: None
    chain.scrape_metadata = lambda *_a, **_kw: None
    chain.refresh_mediaserver = lambda *_a, **_kw: None

    try:
        chain.process()
        # Wait deterministically until background queue & active tasks drain completely
        chain._queue.join()
        deadline = time.monotonic() + 15.0
        while time.monotonic() < deadline:
            if chain._queue.empty() and getattr(chain, "_active_tasks", 0) == 0:
                if not chain.jobview._job_view:
                    break
            time.sleep(0.05)
    finally:
        try:
            chain.stop()
        except Exception:
            pass

    lib_root = Path(str(payload["library_root"]))
    dl_root = Path(str(payload["download_root"]))

    history_rows: List[Dict[str, Any]] = []
    with SessionFactory() as db:
        for row in db.query(TransferHistory).order_by(TransferHistory.id.asc()).all():
            src_rel = row.src or ""
            dest_rel = row.dest or ""
            try:
                src_rel = Path(row.src).relative_to(dl_root).as_posix()
            except Exception:
                pass
            try:
                if row.dest:
                    dest_rel = Path(row.dest).relative_to(lib_root).as_posix()
            except Exception:
                pass
            history_rows.append(
                {
                    "src_rel": src_rel,
                    "dest_rel": dest_rel,
                    "mode": row.mode or "",
                    "type": row.type or "",
                    "title": row.title or "",
                    "year": row.year or "",
                    "seasons": row.seasons or "",
                    "episodes": row.episodes or "",
                    "download_hash": (row.download_hash or "").lower(),
                    "status": bool(row.status),
                }
            )

    return {
        "library_files": _snapshot_dir_tree(lib_root),
        "download_files": _snapshot_dir_tree(dl_root),
        "transfer_history": history_rows,
    }


def _run_subscribe_refresh_rss(payload: Dict[str, Any]) -> Dict[str, Any]:
    from app.chain.download import DownloadChain
    from app.chain.subscribe import SubscribeChain
    from app.db import SessionFactory
    from app.db.models.site import Site
    from app.db.models.subscribe import Subscribe
    from app.schemas import ExistMediaInfo
    from app.schemas.types import MediaType

    # Seed Sites
    with SessionFactory() as db:
        for s in payload.get("seed_sites") or []:
            db.add(
                Site(
                    id=int(s["id"]),
                    name=str(s["name"]),
                    domain=str(s["domain"]),
                    url=str(s["url"]),
                    rss=str(s["rss"]),
                    pri=int(s.get("pri", 1)),
                    cookie=s.get("cookie") or "",
                    ua=s.get("ua") or "",
                    proxy=0,
                    render=0,
                    public=int(s.get("public", 0)),
                    timeout=15,
                    is_active=True,
                )
            )
        for sub in payload.get("seed_subscribes") or []:
            db.add(
                Subscribe(
                    id=int(sub["id"]),
                    name=str(sub["name"]),
                    year=str(sub.get("year") or ""),
                    type=str(sub["type"]),
                    tmdbid=sub.get("tmdbid"),
                    imdbid=sub.get("imdbid"),
                    season=sub.get("season"),
                    total_episode=sub.get("total_episode"),
                    start_episode=sub.get("start_episode"),
                    lack_episode=sub.get("lack_episode"),
                    state=str(sub.get("state") or "R"),
                    best_version=int(sub.get("best_version") or 0),
                    current_priority=sub.get("current_priority"),
                    episode_priority=sub.get("episode_priority") or {},
                    note=list(sub.get("note") or []),
                    sites=list(sub.get("sites") or []),
                    filter_groups=list(sub.get("filter_groups") or []),
                    include=sub.get("include") or "",
                    exclude=sub.get("exclude") or "",
                    quality=sub.get("quality") or "",
                    resolution=sub.get("resolution") or "",
                    effect=sub.get("effect") or "",
                    save_path=sub.get("save_path") or "",
                    downloader=sub.get("downloader") or "qBittorrent",
                    username=sub.get("username") or "admin",
                    media_category=sub.get("media_category") or "",
                )
            )
        db.commit()

    # Deterministic media_exists stub seeded from payload["exist_episodes"] (e.g. {"1001": {"1": [1, 2]}})
    exist_map = payload.get("exist_episodes") or {}
    sub_chain = SubscribeChain()
    dl_chain = DownloadChain()
    sub_chain.post_message = lambda *_a, **_kw: None
    dl_chain.post_message = lambda *_a, **_kw: None

    def _fake_media_exists(self, mediainfo, itemid=None, server=None):
        key = str(getattr(mediainfo, "tmdb_id", "") or "")
        seasons_data = exist_map.get(key)
        if not seasons_data:
            return None
        return ExistMediaInfo(
            type=mediainfo.type,
            seasons={int(sk): list(sv) for sk, sv in seasons_data.items()},
            server="emby",
        )

    SubscribeChain.media_exists = _fake_media_exists
    DownloadChain.media_exists = _fake_media_exists
    # Keep deterministic episodes list from seeded media_catalog (no remote TMDB episodes call)
    catalog_seasons = {}
    for item in payload.get("media_catalog") or []:
        if item.get("tmdbid") and item.get("seasons"):
            catalog_seasons[int(item["tmdbid"])] = {
                int(k): list(v) for k, v in item["seasons"].items()
            }

    from app.chain.tmdb import TmdbChain

    TmdbChain.tmdb_episodes = lambda _self, tmdbid, season, **_kw: [
        types.SimpleNamespace(episode_number=ep)
        for ep in catalog_seasons.get(int(tmdbid), {}).get(int(season), [])
    ]

    # Run N refresh passes (default 2 so pass 2 verifies duplicate-download prevention!)
    passes = int(payload.get("passes") or 2)
    pass_snapshots: List[Dict[str, Any]] = []
    for _pass_idx in range(passes):
        sub_chain.refresh()
        with SessionFactory() as db:
            rows = []
            for s in db.query(Subscribe).order_by(Subscribe.id.asc()).all():
                rows.append(
                    {
                        "id": s.id,
                        "name": s.name,
                        "type": s.type,
                        "state": s.state or "",
                        "lack_episode": int(s.lack_episode or 0),
                        "best_version": int(s.best_version or 0),
                        "current_priority": s.current_priority,
                        "note": sorted([int(x) for x in (s.note or [])]),
                    }
                )
            pass_snapshots.append({"subscribes": rows})

    return {
        "passes": pass_snapshots,
    }


def _run_delete_linkage(payload: Dict[str, Any]) -> Dict[str, Any]:
    from app.api.endpoints.history import delete_transfer_history
    from app.chain.download import DownloadChain
    from app.chain.transfer import TransferChain
    from app.core.event import eventmanager
    from app.db import SessionFactory
    from app.db.models.downloadhistory import DownloadFiles, DownloadHistory
    from app.db.models.transferhistory import TransferHistory
    from app.schemas import TransferHistory as TransferHistorySchema
    from app.schemas.types import EventType

    # Instantiate DownloadChain so its @eventmanager.register(EventType.DownloadFileDeleted)
    # handler is registered on eventmanager.
    dl_chain = DownloadChain()
    dl_chain.post_message = lambda *_a, **_kw: None

    download_deleted_events: List[Dict[str, Any]] = []

    def _capture_download_deleted(event):
        download_deleted_events.append(
            {
                "hash": str((event.event_data or {}).get("hash") or "").lower(),
                "torrent_count": len((event.event_data or {}).get("torrents") or []),
            }
        )

    # Register listener for DownloadDeleted & make broadcast event delivery synchronous
    # so every DownloadFileDeleted -> DownloadChain.download_file_deleted -> DownloadDeleted
    # completes deterministically before we snapshot DB/disk/qBittorrent state!
    real_send = eventmanager.send_event

    def _sync_send_event(etype, data=None, priority=10):
        from app.core.event import Event

        ev = Event(etype, data, priority)
        if etype == EventType.DownloadFileDeleted:
            dl_chain.download_file_deleted(ev)
            return ev
        if etype == EventType.DownloadDeleted:
            _capture_download_deleted(ev)
            return ev
        return real_send(etype, data, priority)

    eventmanager.send_event = _sync_send_event

    dl_root = Path(str(payload["download_root"]))
    lib_root = Path(str(payload["library_root"]))

    # Seed DownloadHistory, DownloadFiles, TransferHistory
    with SessionFactory() as db:
        for item in payload.get("seed_download_history") or []:
            db.add(
                DownloadHistory(
                    id=int(item["id"]),
                    path=str(item["path"]),
                    type=str(item.get("type") or "电影"),
                    title=str(item.get("title") or ""),
                    year=str(item.get("year") or ""),
                    downloader=str(item.get("downloader") or "qBittorrent"),
                    download_hash=str(item["download_hash"]),
                    torrent_name=str(item.get("torrent_name") or ""),
                    date="2026-01-01 00:00:00",
                )
            )
        for item in payload.get("seed_download_files") or []:
            db.add(
                DownloadFiles(
                    id=int(item["id"]),
                    downloader=str(item.get("downloader") or "qBittorrent"),
                    download_hash=str(item["download_hash"]),
                    fullpath=Path(str(item["fullpath"])).as_posix(),
                    savepath=Path(str(item["savepath"])).as_posix(),
                    filepath=str(item["filepath"]),
                    torrentname=str(item.get("torrentname") or ""),
                    state=int(item.get("state", 1)),
                )
            )
        for item in payload.get("seed_transfer_history") or []:
            src_posix = Path(str(item["src"])).as_posix()
            dest_posix = Path(str(item["dest"])).as_posix() if item.get("dest") else ""
            src_fi = {
                "storage": "local",
                "type": "file",
                "path": src_posix,
                "name": Path(src_posix).name,
                "basename": Path(src_posix).stem,
                "extension": Path(src_posix).suffix.lstrip("."),
            }
            dest_fi = (
                {
                    "storage": "local",
                    "type": "file",
                    "path": dest_posix,
                    "name": Path(dest_posix).name,
                    "basename": Path(dest_posix).stem,
                    "extension": Path(dest_posix).suffix.lstrip("."),
                }
                if dest_posix
                else None
            )
            db.add(
                TransferHistory(
                    id=int(item["id"]),
                    src=src_posix,
                    src_storage="local",
                    src_fileitem=src_fi,
                    dest=dest_posix,
                    dest_storage="local",
                    dest_fileitem=dest_fi,
                    mode=str(item.get("mode") or "copy"),
                    type=str(item.get("type") or "电影"),
                    title=str(item.get("title") or ""),
                    year=str(item.get("year") or ""),
                    download_hash=str(item.get("download_hash") or ""),
                    status=True,
                    date="2026-01-01 00:00:00",
                )
            )
        db.commit()

    # Execute ordered delete actions
    default_dl_name = str(payload.get("default_downloader") or ("Transmission" if payload.get("tr_url") and not payload.get("qb_url") else "qBittorrent"))
    action_results: List[Dict[str, Any]] = []
    transfer_chain = TransferChain()
    try:
        for act in payload.get("actions") or []:
            kind = str(act.get("kind") or "")
            aid = str(act.get("id") or "")
            dl_name = str(act.get("downloader") or default_dl_name)
            if kind == "delete_transfer_history":
                with SessionFactory() as db:
                    resp = delete_transfer_history(
                        history_in=TransferHistorySchema(id=int(act["history_id"])),
                        deletesrc=bool(act.get("deletesrc", False)),
                        deletedest=bool(act.get("deletedest", False)),
                        db=db,
                        _=types.SimpleNamespace(name="admin", is_superuser=True),
                    )
                    action_results.append(
                        {
                            "id": aid,
                            "kind": kind,
                            "success": bool(resp.success),
                            "message": str(resp.message or ""),
                        }
                    )
            elif kind == "can_delete_moved_torrent":
                h = str(act["hash"]).lower()
                can_del = bool(
                    transfer_chain._can_delete_torrent(
                        h, dl_name, act.get("exclude_words") or []
                    )
                )
                removed = False
                if can_del:
                    removed = bool(transfer_chain.remove_torrents(h, downloader=dl_name))
                action_results.append(
                    {
                        "id": aid,
                        "kind": kind,
                        "can_delete": can_del,
                        "removed": removed,
                    }
                )
            elif kind == "remove_downloading":
                h = str(act["hash"]).lower()
                removed = bool(dl_chain.remove_downloading(h, name=dl_name))
                action_results.append(
                    {
                        "id": aid,
                        "kind": kind,
                        "removed": removed,
                    }
                )
    finally:
        try:
            transfer_chain.stop()
        except Exception:
            pass

    # Snapshot DB states
    with SessionFactory() as db:
        dl_files_out = []
        for row in db.query(DownloadFiles).order_by(DownloadFiles.id.asc()).all():
            rel = row.fullpath or ""
            try:
                rel = Path(row.fullpath).relative_to(dl_root).as_posix()
            except Exception:
                pass
            dl_files_out.append(
                {
                    "id": row.id,
                    "download_hash": (row.download_hash or "").lower(),
                    "rel_path": rel,
                    "state": int(row.state),
                }
            )
        dl_hist_out = [
            {
                "id": row.id,
                "download_hash": (row.download_hash or "").lower(),
                "title": row.title or "",
            }
            for row in db.query(DownloadHistory).order_by(DownloadHistory.id.asc()).all()
        ]
        tr_hist_out = [
            {
                "id": row.id,
                "download_hash": (row.download_hash or "").lower(),
                "title": row.title or "",
            }
            for row in db.query(TransferHistory).order_by(TransferHistory.id.asc()).all()
        ]

    return {
        "action_results": action_results,
        "download_deleted_events": download_deleted_events,
        "download_files_db": dl_files_out,
        "download_history_db": dl_hist_out,
        "transfer_history_db": tr_hist_out,
        "download_files_disk": _snapshot_dir_tree(dl_root),
        "library_files_disk": _snapshot_dir_tree(lib_root),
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
    parser = argparse.ArgumentParser(description="MoviePilot V2 Background Pipelines Differential Probe")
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

        v2_version, tmp_cfg = _bootstrap_v2(v2_root, payload)
        flow = str(payload.get("flow") or "").strip()
        if flow == "download_transfer":
            result = _run_download_transfer(payload)
        elif flow == "subscribe_refresh_rss":
            result = _run_subscribe_refresh_rss(payload)
        elif flow == "delete_linkage":
            result = _run_delete_linkage(payload)
        else:
            raise ValueError(f"unsupported flow: {flow}")

        response = {
            "ok": True,
            "v2_version": v2_version,
            "python_version": sys.version.split()[0],
            "flow": flow,
            "result": result,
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

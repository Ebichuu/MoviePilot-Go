#!/usr/bin/env python3
"""
MoviePilot V2 Subscription & Workflow Live API Differential Parity Probe
(tools/v2-parity/probe_api_sub_wf.py)

Mounts REAL MoviePilot V2 FastAPI routers (subscribe, workflow) over an isolated
temporary CONFIG_DIR and SQLite database, connects to a shared local fake
MoviePilot community server on 127.0.0.1 for share/fork/popular endpoints,
executes the HTTP requests provided on stdin via FastAPI TestClient, and emits
structured JSON responses + post-run DB/scheduler state on stdout.
"""

from __future__ import annotations

import argparse
import base64
import importlib.abc
import importlib.machinery
import io
import json
import os
import re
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


def _install_sites_helper_stub() -> None:
    if "app.helper.sites" in sys.modules:
        return
    stub = types.ModuleType("app.helper.sites")

    class _SitesHelperStub:
        auth_level = 2
        auth_version = ""
        indexer_version = ""

        def get_indexers(self):
            return []

        def get_indexer(self, *_args, **_kwargs):
            return None

        def get_authsites(self):
            return {}

        def get_indexsites(self):
            return {}

        def check(self, *_args, **_kwargs):
            return False, "stub"

        def check_user(self, *_args, **_kwargs):
            return False, "stub"

    stub.SitesHelper = _SitesHelperStub
    sys.modules["app.helper.sites"] = stub


def _build_catalog_mediainfo(entry: Dict[str, Any]) -> Any:
    from app.core.context import MediaInfo
    from app.schemas.types import MediaType

    m = MediaInfo()
    mtype_raw = str(entry.get("type") or "电影")
    m.type = MediaType.TV if mtype_raw == "电视剧" else MediaType.MOVIE
    m.title = str(entry.get("title") or "")
    m.year = str(entry.get("year") or "")
    if entry.get("tmdb_id"):
        m.tmdb_id = int(entry["tmdb_id"])
    if entry.get("douban_id"):
        m.douban_id = str(entry["douban_id"])
    if entry.get("bangumi_id"):
        m.bangumi_id = int(entry["bangumi_id"])
    if entry.get("anilist_id"):
        m.anilist_id = int(entry["anilist_id"])
    m.source = str(entry.get("source") or "themoviedb")
    m.media_id = str(entry.get("media_id") or (m.tmdb_id or ""))
    m.poster_path = entry.get("poster_path") or ""
    m.backdrop_path = entry.get("backdrop_path") or ""
    m.vote_average = float(entry.get("vote_average") or 0.0)
    m.overview = str(entry.get("overview") or "")
    seasons_cfg = entry.get("seasons") or {}
    if seasons_cfg:
        m.seasons = {int(k): list(v) for k, v in seasons_cfg.items()}
    return m


def _lookup_catalog_media(
    catalog: List[Dict[str, Any]],
    *,
    meta: Any = None,
    mtype: Any = None,
    source: Optional[str] = None,
    mediaid: Optional[str] = None,
    tmdbid: Optional[int] = None,
    doubanid: Optional[str] = None,
    bangumiid: Optional[int] = None,
    anilistid: Optional[int] = None,
) -> Any:
    for entry in catalog:
        if tmdbid is not None and entry.get("tmdb_id") is not None:
            if int(entry["tmdb_id"]) == int(tmdbid):
                return _build_catalog_mediainfo(entry)
        if doubanid and entry.get("douban_id"):
            if str(entry["douban_id"]) == str(doubanid):
                return _build_catalog_mediainfo(entry)
        if bangumiid is not None and entry.get("bangumi_id") is not None:
            if int(entry["bangumi_id"]) == int(bangumiid):
                return _build_catalog_mediainfo(entry)
        if anilistid is not None and entry.get("anilist_id") is not None:
            if int(entry["anilist_id"]) == int(anilistid):
                return _build_catalog_mediainfo(entry)
        if source and mediaid:
            norm_src = "themoviedb" if str(source).lower() in ("tmdb", "themoviedb") else str(source).lower()
            entry_src = str(entry.get("source") or "").lower()
            entry_mid = str(entry.get("media_id") or "")
            if entry_src == norm_src and entry_mid == str(mediaid):
                return _build_catalog_mediainfo(entry)
    # Fallback by title if provided
    if meta is not None:
        title = str(getattr(meta, "name", None) or getattr(meta, "cn_name", None) or "").strip()
        if title:
            for entry in catalog:
                if str(entry.get("title") or "").strip().lower() == title.lower():
                    return _build_catalog_mediainfo(entry)
    return None


def _bootstrap_v2_env(
    v2_root: Path, payload: Dict[str, Any]
) -> tuple[str, str, Dict[str, str], List[Dict[str, Any]]]:
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    api_token = str(payload.get("api_token") or "parity-sub-wf-api-token-2026")
    mp_server_host = str(payload.get("mp_server_host") or "")

    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-sub-wf-probe-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["API_TOKEN"] = api_token
    if mp_server_host:
        os.environ["MP_SERVER_HOST"] = mp_server_host

    _install_offline_network_guard()
    _install_missing_optional_stubs()
    _install_sites_helper_stub()

    from app.db.init import init_db

    init_db()

    from datetime import timedelta

    from app.chain.media import MediaChain
    from app.chain.subscribe import SubscribeChain
    from app.chain.tmdb import TmdbChain
    from app.core.config import settings
    from app.core.module import ModuleManager
    from app.core.plugin import PluginManager
    from app.core.security import create_access_token, get_password_hash
    from app.db import SessionFactory
    from app.db.models.subscribe import Subscribe
    from app.db.models.subscribehistory import SubscribeHistory
    from app.db.models.user import User
    from app.db.models.workflow import Workflow
    from app.helper.server import MoviePilotServerHelper
    from app.scheduler import Scheduler

    settings.API_TOKEN = api_token
    if mp_server_host:
        settings.MP_SERVER_HOST = mp_server_host
    settings.SUBSCRIBE_STATISTIC_SHARE = True
    settings.WORKFLOW_STATISTIC_SHARE = True

    # Deterministic instance UID for share/delete requests to fake MP server.
    MoviePilotServerHelper._user_uid = "parity-user-uid-001"
    # Prevent background daemon threads from firing outbound calls after TestClient exits.
    MoviePilotServerHelper.sub_reg_async = classmethod(lambda cls, sub: True)
    MoviePilotServerHelper.sub_done_async = classmethod(lambda cls, sub: True)

    mm = ModuleManager()
    mm._modules = {}
    mm._running_modules = {}

    PluginManager.get_plugin_actions = lambda self, plugin_id=None: []

    # Seed users and issue JWT tokens matching each seeded user.
    tokens: Dict[str, str] = {}
    with SessionFactory() as db:
        db.query(User).delete()
        db.commit()
        for item in payload.get("seed_users") or []:
            user = User(
                name=str(item["name"]),
                email=item.get("email") or f"{item['name']}@moviepilot.local",
                hashed_password=get_password_hash(str(item.get("password") or "ParityPass123!")),
                is_active=bool(item.get("is_active", True)),
                is_superuser=bool(item.get("is_superuser", False)),
                permissions=dict(item.get("permissions") or {}),
                settings=dict(item.get("settings") or {}),
            )
            db.add(user)
            db.commit()
            db.refresh(user)
            tok = create_access_token(
                userid=user.id,
                username=user.name,
                super_user=bool(user.is_superuser),
                level=2,
                expires_delta=timedelta(hours=2),
            )
            tokens[f"{user.name}_token"] = tok

    # Seed active subscriptions if provided.
    with SessionFactory() as db:
        for item in payload.get("seed_subscribes") or []:
            sub = Subscribe(
                name=item["name"],
                year=item.get("year"),
                type=item.get("type"),
                keyword=item.get("keyword"),
                tmdbid=item.get("tmdbid"),
                doubanid=item.get("doubanid"),
                bangumiid=item.get("bangumiid"),
                anilistid=item.get("anilistid"),
                mediaid=item.get("mediaid"),
                media_source=item.get("media_source"),
                media_id=item.get("media_id"),
                season=item.get("season"),
                poster=item.get("poster"),
                backdrop=item.get("backdrop"),
                vote=item.get("vote", 0.0),
                description=item.get("description"),
                total_episode=item.get("total_episode", 0),
                start_episode=item.get("start_episode", 0),
                lack_episode=item.get("lack_episode", 0),
                note=item.get("note") or [],
                state=item.get("state") or "R",
                username=item.get("username") or "admin",
                sites=item.get("sites") or [],
                filter_groups=item.get("filter_groups") or [],
                date=item.get("date") or "2026-01-01 00:00:00",
                last_update=item.get("last_update") or "2026-01-01 00:00:00",
            )
            db.add(sub)
        db.commit()

    # Seed subscription histories if provided.
    with SessionFactory() as db:
        for item in payload.get("seed_histories") or []:
            hist = SubscribeHistory(
                name=item["name"],
                year=item.get("year"),
                type=item.get("type"),
                tmdbid=item.get("tmdbid"),
                doubanid=item.get("doubanid"),
                media_source=item.get("media_source"),
                media_id=item.get("media_id"),
                season=item.get("season"),
                total_episode=item.get("total_episode", 0),
                start_episode=item.get("start_episode", 0),
                username=item.get("username") or "admin",
                sites=item.get("sites") or [],
                filter_groups=item.get("filter_groups") or [],
                date=item.get("date") or "2026-01-02 12:00:00",
            )
            db.add(hist)
        db.commit()

    # Seed workflows if provided.
    with SessionFactory() as db:
        for item in payload.get("seed_workflows") or []:
            wf = Workflow(
                name=item["name"],
                description=item.get("description") or "",
                timer=item.get("timer") or "",
                trigger_type=item.get("trigger_type") or "timer",
                event_type=item.get("event_type") or "",
                event_conditions=item.get("event_conditions") or {},
                state=item.get("state") or "P",
                current_action=item.get("current_action") or "",
                result=item.get("result") or "",
                run_count=int(item.get("run_count") or 0),
                actions=item.get("actions") or [],
                flows=item.get("flows") or [],
                context=item.get("context") or {},
                execution_config=item.get("execution_config") or {},
                execution_state=item.get("execution_state") or {},
                add_time=item.get("add_time") or "2026-01-01 00:00:00",
                last_time=item.get("last_time") or "",
            )
            db.add(wf)
        db.commit()

    # Wire deterministic offline media recognition for SubscribeChain / MediaChain / TmdbChain.
    catalog = list(payload.get("seed_media_catalog") or [])

    def _sync_recognize(
        _self: Any,
        meta: Any = None,
        mtype: Any = None,
        tmdbid: Optional[int] = None,
        doubanid: Optional[str] = None,
        bangumiid: Optional[int] = None,
        anilistid: Optional[int] = None,
        source: Optional[str] = None,
        mediaid: Optional[str] = None,
        **_kwargs: Any,
    ):
        return _lookup_catalog_media(
            catalog,
            meta=meta,
            mtype=mtype,
            source=source,
            mediaid=mediaid,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )

    async def _async_recognize(
        _self: Any,
        meta: Any = None,
        mtype: Any = None,
        tmdbid: Optional[int] = None,
        doubanid: Optional[str] = None,
        bangumiid: Optional[int] = None,
        anilistid: Optional[int] = None,
        source: Optional[str] = None,
        mediaid: Optional[str] = None,
        **_kwargs: Any,
    ):
        return _lookup_catalog_media(
            catalog,
            meta=meta,
            mtype=mtype,
            source=source,
            mediaid=mediaid,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )

    async def _async_recognize_by_meta(_self: Any, metainfo: Any, **_kwargs: Any):
        return _lookup_catalog_media(catalog, meta=metainfo)

    def _sync_recognize_by_meta(_self: Any, metainfo: Any, **_kwargs: Any):
        return _lookup_catalog_media(catalog, meta=metainfo)

    async def _noop_async_obtain_images(_self: Any, mediainfo: Any = None, **_kwargs: Any):
        return mediainfo

    def _noop_obtain_images(_self: Any, mediainfo: Any = None, **_kwargs: Any):
        return mediainfo

    async def _noop_async_post_message(_self: Any, *_args: Any, **_kwargs: Any):
        return None

    def _noop_post_message(_self: Any, *_args: Any, **_kwargs: Any):
        return None

    SubscribeChain.recognize_media = _sync_recognize
    SubscribeChain.async_recognize_media = _async_recognize
    SubscribeChain.obtain_images = _noop_obtain_images
    SubscribeChain.async_obtain_images = _noop_async_obtain_images
    SubscribeChain.post_message = _noop_post_message
    SubscribeChain.async_post_message = _noop_async_post_message
    SubscribeChain.media_files = lambda _self, _mediainfo: []
    MediaChain.recognize_by_meta = _sync_recognize_by_meta
    MediaChain.async_recognize_by_meta = _async_recognize_by_meta
    TmdbChain.tmdb_episodes = lambda _self, **_kw: []

    # Record scheduler invocations deterministically without launching background jobs.
    scheduler_runs: List[Dict[str, Any]] = []
    sched = Scheduler()

    def _safe_scheduler_start(job_id: str, *args: Any, **kwargs: Any) -> None:
        scheduler_runs.append({"job_id": str(job_id), "kwargs": dict(kwargs)})

    sched.start = _safe_scheduler_start
    sched.update_workflow_job = lambda wf: scheduler_runs.append(
        {"job_id": f"workflow_update:{getattr(wf, 'id', '')}", "kwargs": {}}
    )
    sched.remove_workflow_job = lambda wf: scheduler_runs.append(
        {"job_id": f"workflow_remove:{getattr(wf, 'id', '')}", "kwargs": {}}
    )

    version = ""
    version_py = v2_root / "version.py"
    if version_py.exists():
        ns: Dict[str, Any] = {}
        try:
            exec(version_py.read_text(encoding="utf-8"), ns)
            version = str(ns.get("APP_VERSION", ""))
        except Exception:
            version = ""

    return version, tmp_cfg, tokens, scheduler_runs


def _build_v2_fastapi_app() -> Any:
    from fastapi import APIRouter
    from app.core.config import settings
    from app.factory import create_app
    from app.api.apiv2_utils import API_V2_STR
    from app.api.endpoints import subscribe, workflow

    target_app = create_app()
    subset = APIRouter()
    subset.include_router(subscribe.router, prefix="/subscribe", tags=["subscribe"])
    subset.include_router(workflow.router, prefix="/workflow", tags=["workflow"])

    target_app.include_router(subset, prefix=settings.API_V1_STR)
    target_app.include_router(subset, prefix=API_V2_STR)
    return target_app


_VAR_RE = re.compile(r"\{\{([a-zA-Z0-9_]+)\}\}")


def _resolve_template(text: str, variables: Dict[str, Any]) -> str:
    def _repl(match: re.Match[str]) -> str:
        name = match.group(1)
        if name in variables and variables[name] is not None:
            return str(variables[name])
        return match.group(0)

    return _VAR_RE.sub(_repl, text)


def _extract_path(obj: Any, dot_path: str) -> Any:
    cur = obj
    for part in dot_path.split("."):
        if isinstance(cur, dict) and part in cur:
            cur = cur[part]
        elif isinstance(cur, list):
            try:
                cur = cur[int(part)]
            except Exception:
                return None
        else:
            return None
    return cur


def _execute_requests(
    fastapi_app: Any,
    requests: List[Dict[str, Any]],
    initial_vars: Dict[str, Any],
) -> Dict[str, Any]:
    from fastapi.testclient import TestClient

    client = TestClient(fastapi_app, raise_server_exceptions=False)
    variables = dict(initial_vars)
    results: Dict[str, Any] = {}

    for req in requests:
        req_id = req["id"]
        method = str(req.get("method") or "GET").upper()
        path = _resolve_template(str(req.get("path") or "/"), variables)
        headers = {
            k: _resolve_template(str(v), variables)
            for k, v in (req.get("headers") or {}).items()
        }
        body_bytes: Optional[bytes] = None
        if req.get("body") is not None:
            body_bytes = _resolve_template(str(req["body"]), variables).encode("utf-8")
        elif req.get("body_base64"):
            body_bytes = base64.b64decode(req["body_base64"])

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

        if is_json and req.get("capture"):
            for var_name, json_path in req["capture"].items():
                val = _extract_path(parsed_json, str(json_path))
                if val is not None:
                    variables[var_name] = val

    return results


def _collect_state(scheduler_runs: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.db import SessionFactory
    from app.db.models.subscribe import Subscribe
    from app.db.models.subscribehistory import SubscribeHistory
    from app.db.models.workflow import Workflow
    from app.db.systemconfig_oper import SystemConfigOper
    from app.schemas.types import SystemConfigKey

    subs_out: List[Dict[str, Any]] = []
    hist_out: List[Dict[str, Any]] = []
    wf_out: List[Dict[str, Any]] = []

    with SessionFactory() as db:
        for row in db.query(Subscribe).order_by(Subscribe.id).all():
            subs_out.append(
                {
                    "id": row.id,
                    "username": row.username or "",
                    "name": row.name or "",
                    "type": row.type or "",
                    "year": row.year or "",
                    "season": row.season,
                    "media_source": row.media_source or "",
                    "media_id": str(row.media_id or ""),
                    "state": row.state or "",
                    "total_episode": int(row.total_episode or 0),
                    "lack_episode": int(row.lack_episode or 0),
                    "manual_total_episode": int(row.manual_total_episode or 0),
                    "note": list(row.note or []),
                }
            )
        for row in db.query(SubscribeHistory).order_by(SubscribeHistory.id).all():
            hist_out.append(
                {
                    "id": row.id,
                    "username": row.username or "",
                    "name": row.name or "",
                    "type": row.type or "",
                    "year": row.year or "",
                    "season": row.season,
                    "media_source": row.media_source or "",
                    "media_id": str(row.media_id or ""),
                }
            )
        for row in db.query(Workflow).order_by(Workflow.id).all():
            wf_out.append(
                {
                    "id": row.id,
                    "name": row.name or "",
                    "description": row.description or "",
                    "timer": row.timer or "",
                    "trigger_type": row.trigger_type or "",
                    "event_type": row.event_type or "",
                    "state": row.state or "",
                    "run_count": int(row.run_count or 0),
                    "current_action": row.current_action or "",
                    "result": row.result or "",
                }
            )

    follows = SystemConfigOper().get(SystemConfigKey.FollowSubscribers) or []
    return {
        "subscribes": subs_out,
        "histories": hist_out,
        "follow_subscribers": list(follows),
        "workflows": wf_out,
        "scheduler_runs": list(scheduler_runs),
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
        description="MoviePilot V2 Subscription & Workflow API differential parity probe"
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

        v2_version, tmp_cfg, tokens, scheduler_runs = _bootstrap_v2_env(v2_root, payload)
        fastapi_app = _build_v2_fastapi_app()
        results = _execute_requests(
            fastapi_app,
            payload.get("requests") or [],
            initial_vars=tokens,
        )
        state = _collect_state(scheduler_runs)
        response = {
            "ok": True,
            "v2_version": v2_version,
            "python_version": sys.version.split()[0],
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

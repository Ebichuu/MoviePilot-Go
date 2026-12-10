#!/usr/bin/env python3
"""
MoviePilot V2 Subscription & Search Differential Parity Probe
(tools/v2-parity/probe_sub_search.py)

Executes REAL MoviePilot V2 runtime code from a local checkout (--v2-root)
against JSON fixtures fed over stdin and emits JSON results on stdout so Go
can compare V2 and Go subscription/search outputs side-by-side.
"""

from __future__ import annotations

import argparse
import io
import json
import os
import sys
import tempfile
import traceback
from datetime import datetime, timedelta
from pathlib import Path
from types import SimpleNamespace
from typing import Any, Dict, List, Optional


def _bootstrap_v2(v2_root: Path) -> str:
    """Add v2_root to sys.path and initialize isolated V2 test backend."""
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    try:
        from app.testing.bootstrap import prepare_backend

        prepare_backend()
    except ModuleNotFoundError:
        tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-sub-probe-cfg-")
        os.environ["CONFIG_DIR"] = tmp_cfg
        if "app.helper.sites" not in sys.modules:
            from types import ModuleType

            stub = ModuleType("app.helper.sites")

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

    version = ""
    version_py = v2_root / "version.py"
    if version_py.exists():
        ns: Dict[str, Any] = {}
        try:
            exec(version_py.read_text(encoding="utf-8"), ns)
            version = str(ns.get("APP_VERSION", ""))
        except Exception:
            version = ""
    return version


def _shutdown_v2() -> None:
    """Release V2 background executors/loggers/DB handles so exit is instant."""
    for fn in (
        lambda: __import__("app.helper.thread", fromlist=["ThreadHelper"]).ThreadHelper.get_existing_instance(),
    ):
        try:
            helper = fn()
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


def _build_torrent_info(item: Dict[str, Any], now_dt: datetime):
    from app.core.context import TorrentInfo

    pubdate = ""
    if item.get("published_minutes_ago") is not None:
        mins = float(item["published_minutes_ago"])
        pubdate = (now_dt - timedelta(minutes=mins)).strftime("%Y-%m-%d %H:%M:%S")

    ti = TorrentInfo(
        site_name=item.get("site_name") or "TestSite",
        site_order=int(item.get("site_order") or 0),
        title=item.get("title") or "",
        description=item.get("description") or "",
        labels=list(item.get("labels") or []),
        size=float(item.get("size") or 0),
        seeders=int(item.get("seeders") or 0),
        pri_order=int(item.get("pri_order") or 0),
        uploadvolumefactor=item.get("uploadvolumefactor"),
        downloadvolumefactor=item.get("downloadvolumefactor"),
        hit_and_run=bool(item.get("hit_and_run") or False),
        pubdate=pubdate or None,
        category=item.get("category") or "",
    )
    return ti


def _build_media_info(
    media_type: str = "",
    title: str = "",
    original_title: str = "",
    aliases: Optional[List[str]] = None,
    year: str = "",
    season_years: Optional[Dict[str, str]] = None,
    category: str = "",
    original_language: str = "",
):
    from app.core.context import MediaInfo
    from app.schemas.types import MediaType

    mi = MediaInfo()
    mt = (media_type or "").strip()
    if mt in ("电视剧", "tv", "TV"):
        mi.type = MediaType.TV
    elif mt in ("电影", "movie", "Movie"):
        mi.type = MediaType.MOVIE
    else:
        mi.type = MediaType.UNKNOWN
    if title:
        mi.title = title
    if original_title:
        mi.original_title = original_title
    if aliases:
        mi.names = list(aliases)
    if year:
        mi.year = str(year)
    if season_years:
        mi.season_years = {int(k): str(v) for k, v in season_years.items()}
    elif mi.type == MediaType.TV and year:
        mi.season_years = {1: str(year)}
    if category:
        mi.category = category
    if original_language:
        mi.original_language = original_language
    return mi


def _run_season_episode_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.core.context import TorrentInfo
    from app.core.metainfo import MetaInfo
    from app.helper.torrent import TorrentHelper

    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        title = case.get("title") or ""
        desc = case.get("description") or ""
        ti = TorrentInfo(site_name="TestSite", title=title, description=desc)
        meta = MetaInfo(title=title, subtitle=desc)
        raw_se = case.get("season_episodes") or {}
        season_episodes: Dict[int, List[int]] = {
            int(k): [int(e) for e in (v or [])] for k, v in raw_se.items()
        }
        matched = bool(TorrentHelper.match_season_episodes(ti, meta, season_episodes))
        results[cid] = {"matched": matched}
    return results


def _run_match_torrent_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.core.context import TorrentInfo
    from app.core.metainfo import MetaInfo
    from app.helper.torrent import TorrentHelper

    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        mi = _build_media_info(
            media_type=case.get("media_type") or "",
            title=case.get("media_title") or "",
            original_title=case.get("original_title") or "",
            aliases=case.get("aliases") or [],
            year=case.get("year") or "",
            season_years=case.get("season_years") or None,
        )
        title = case.get("torrent_title") or ""
        desc = case.get("torrent_description") or ""
        ti = TorrentInfo(
            site_name="TestSite",
            title=title,
            description=desc,
            category=case.get("torrent_category") or "",
        )
        meta = MetaInfo(title=title, subtitle=desc)
        matched = bool(TorrentHelper.match_torrent(mi, meta, ti))
        results[cid] = {"matched": matched}
    return results


def _configure_v2_filter_rules(
    groups: List[Dict[str, Any]],
    custom_rules: List[Dict[str, Any]],
):
    from app.db.systemconfig_oper import SystemConfigOper
    from app.modules.filter import FilterModule
    from app.schemas.types import SystemConfigKey

    oper = SystemConfigOper()
    group_dicts = [
        {
            "name": g.get("name") or "",
            "rule_string": g.get("rule_string") or "",
            "media_type": g.get("media_type") or "",
            "category": g.get("category") or "",
        }
        for g in (groups or [])
    ]
    custom_dicts = [
        {
            "id": r.get("id") or "",
            "name": r.get("name") or r.get("id") or "",
            "include": r.get("include") or "",
            "exclude": r.get("exclude") or "",
            "size_range": r.get("size_range") or "",
            "seeders": r.get("seeders") or "",
            "publish_time": r.get("publish_time") or "",
        }
        for r in (custom_rules or [])
    ]
    oper.set(SystemConfigKey.UserFilterRuleGroups, group_dicts)
    oper.set(SystemConfigKey.CustomFilterRules, custom_dicts)

    mod = FilterModule()
    mod.init_module()
    return mod


def _run_filter_group_cases(cases: List[Dict[str, Any]], now_dt: datetime) -> Dict[str, Any]:
    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        mod = _configure_v2_filter_rules(
            case.get("groups") or [],
            case.get("custom_rules") or [],
        )
        mi = None
        if (
            case.get("media_type")
            or case.get("category")
            or case.get("original_language")
        ):
            mi = _build_media_info(
                media_type=case.get("media_type") or "",
                category=case.get("category") or "",
                original_language=case.get("original_language") or "",
            )

        torrents = []
        id_by_obj: Dict[int, str] = {}
        for item in case.get("torrents") or []:
            ti = _build_torrent_info(item, now_dt)
            torrents.append(ti)
            id_by_obj[id(ti)] = str(item["id"])

        filtered = mod.filter_torrents(
            rule_groups=list(case.get("requested_groups") or []),
            torrent_list=torrents,
            mediainfo=mi,
        )
        kept_ids: List[str] = []
        pri_orders: Dict[str, int] = {}
        for ti in filtered or []:
            tid = id_by_obj[id(ti)]
            kept_ids.append(tid)
            pri_orders[tid] = int(ti.pri_order or 0)
        results[cid] = {
            "kept_ids": kept_ids,
            "pri_orders": pri_orders,
        }
    return results


def _run_best_version_cases(cases: List[Dict[str, Any]], now_dt: datetime) -> Dict[str, Any]:
    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        rule_string = case.get("rule_string") or ""
        group_name = "wash_probe_group"
        mod = _configure_v2_filter_rules(
            [{"name": group_name, "rule_string": rule_string, "media_type": "", "category": ""}],
            case.get("custom_rules") or [],
        )
        mi = None
        if case.get("media_type") or case.get("original_language"):
            mi = _build_media_info(
                media_type=case.get("media_type") or "",
                original_language=case.get("original_language") or "",
            )
        ti = _build_torrent_info(case["torrent"], now_dt)
        filtered = mod.filter_torrents(
            rule_groups=[group_name],
            torrent_list=[ti],
            mediainfo=mi,
        )
        if not filtered:
            results[cid] = {
                "matched": False,
                "pri_order": 0,
                "rank": 0,
                "upgrade_allowed": False,
                "will_complete": False,
            }
            continue

        pri = int(filtered[0].pri_order or 0)
        rank = (100 - pri + 1) if 0 < pri <= 100 else 0
        cur = case.get("current_priority")
        # V2 movie best-version gate (app/chain/subscribe.py):
        # if not subscribe.current_priority or candidate_priority > subscribe.current_priority
        upgrade_allowed = (cur is None) or (int(cur) == 0) or (pri > int(cur))
        will_complete = pri == 100
        results[cid] = {
            "matched": True,
            "pri_order": pri,
            "rank": rank,
            "upgrade_allowed": bool(upgrade_allowed),
            "will_complete": bool(will_complete),
        }
    return results


def _run_tv_best_version_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    if "app.agent" not in sys.modules:
        try:
            __import__("app.agent")
        except ImportError:
            from types import ModuleType

            agent_stub = ModuleType("app.agent")
            agent_stub.ReplyMode = None
            agent_stub.prompt_manager = None
            agent_stub.agent_manager = None
            sys.modules["app.agent"] = agent_stub

    from app.chain.subscribe import SubscribeChain
    from app.core.context import Context, MediaInfo, TorrentInfo
    from app.core.meta import MetaBase
    from app.schemas.types import MediaType

    prepare_cand = SubscribeChain._SubscribeChain__prepare_best_version_tv_candidate
    prefer_full = SubscribeChain._SubscribeChain__should_prefer_full_pack_for_episode_best_version

    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        ep_pri = {str(k): int(v) for k, v in (case.get("episode_priority") or {}).items()}
        sub = SimpleNamespace(
            type=MediaType.TV.value,
            season=int(case.get("season") or 1),
            total_episode=int(case.get("total_episode") or 0),
            start_episode=int(case.get("start_episode") or 1),
            best_version=1 if case.get("best_version", True) else 0,
            best_version_full=1 if case.get("best_version_full", False) else 0,
            current_priority=case.get("current_priority"),
            episode_priority=ep_pri if ep_pri else None,
            note=list(case.get("note") or []),
        )
        cur_pri = int(SubscribeChain.get_best_version_current_priority(sub) or 0)
        complete = bool(SubscribeChain.is_best_version_complete(sub))

        cand_eps = [int(e) for e in (case.get("candidate_episodes") or [])]
        meta = MetaBase(title="Probe.Show")
        if cand_eps:
            meta.begin_episode = min(cand_eps)
            meta.end_episode = max(cand_eps) if len(cand_eps) > 1 else None
            meta.total_episode = len(cand_eps)
        ctx = Context(
            meta_info=meta,
            media_info=MediaInfo(),
            torrent_info=TorrentInfo(title="Probe.Show"),
        )
        # If explicit non-contiguous candidate_episodes were passed, mirror V2 selected_episodes.
        if cand_eps:
            ctx.selected_episodes = cand_eps

        cand_pri = int(case.get("candidate_priority") or 0)
        allowed = bool(prepare_cand(sub, ctx, cand_pri))
        interested = sorted(int(e) for e in (getattr(ctx, "allowed_episodes", None) or []))
        prefer_pack = bool(prefer_full(sub, cand_pri))

        results[cid] = {
            "current_priority": cur_pri,
            "complete": complete,
            "allowed": allowed,
            "interested_episodes": interested,
            "prefer_full_pack": prefer_pack,
        }
    return results


def _run_promo_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.core.context import TorrentInfo

    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        label = TorrentInfo.get_free_string(case.get("upload"), case.get("download"))
        results[cid] = {"label": str(label)}
    return results


def _run_sort_cases(cases: List[Dict[str, Any]], now_dt: datetime) -> Dict[str, Any]:
    from app.core.context import Context
    from app.core.metainfo import MetaInfo
    from app.db import SessionFactory
    from app.db.models.siteuserdata import SiteUserData
    from app.db.systemconfig_oper import SystemConfigOper
    from app.helper.torrent import TorrentHelper
    from app.schemas.types import SystemConfigKey

    oper = SystemConfigOper()
    results: Dict[str, Any] = {}

    for case in cases:
        cid = case["id"]
        pri_rules = case.get("priority_rules")
        if pri_rules:
            oper.set(SystemConfigKey.TorrentsPriority, list(pri_rules))
        else:
            oper.set(SystemConfigKey.TorrentsPriority, None)

        # Populate real SiteUserData rows in V2's isolated SQLite DB.
        with SessionFactory() as db:
            db.query(SiteUserData).delete()
            for site_name, upload_val in (case.get("site_uploads") or {}).items():
                db.add(
                    SiteUserData(
                        domain=f"{site_name.lower()}.probe.local",
                        name=site_name,
                        upload=float(upload_val),
                        updated_day="2026-11-21",
                        updated_time="12:00:00",
                        err_msg="",
                    )
                )
            db.commit()

        raw_candidates = case.get("candidates") or []
        torrents = []
        item_by_obj: Dict[int, Dict[str, Any]] = {}
        for item in raw_candidates:
            ti = _build_torrent_info(item, now_dt)
            torrents.append(ti)
            item_by_obj[id(ti)] = item

        # Optional pre-sort filter rule group (e.g. promotion/FREE priority scoring).
        filter_rule_string = (case.get("filter_rule_string") or "").strip()
        if filter_rule_string:
            group_name = "sort_probe_group"
            mod = _configure_v2_filter_rules(
                [{"name": group_name, "rule_string": filter_rule_string, "media_type": "", "category": ""}],
                [],
            )
            torrents = mod.filter_torrents(
                rule_groups=[group_name],
                torrent_list=torrents,
                mediainfo=None,
            )

        contexts: List[Context] = []
        id_by_ctx: Dict[int, str] = {}
        for ti in torrents:
            item = item_by_obj[id(ti)]
            meta = MetaInfo(title=ti.title, subtitle=ti.description or "")
            mi = _build_media_info(
                media_type=item.get("media_type") or "电视剧",
                title=item.get("media_title") or "",
            )
            ctx = Context(meta_info=meta, media_info=mi, torrent_info=ti)
            contexts.append(ctx)
            id_by_ctx[id(ctx)] = str(item["id"])

        ordered = TorrentHelper.sort_torrents(contexts)
        results[cid] = {
            "ordered_ids": [id_by_ctx[id(c)] for c in ordered],
        }

    return results


def main() -> int:
    parser = argparse.ArgumentParser(
        description="MoviePilot V2 subscription & search differential parity probe"
    )
    parser.add_argument("--v2-root", required=True, help="Path to local moviepilot_v2 checkout")
    args = parser.parse_args()

    raw_stdin = sys.stdin.read()
    payload = json.loads(raw_stdin) if raw_stdin.strip() else {}

    real_stdout = sys.stdout
    captured_out = io.StringIO()
    sys.stdout = captured_out
    try:
        v2_root = Path(args.v2_root)
        if not v2_root.is_dir():
            raise FileNotFoundError(f"v2 root directory not found: {v2_root}")

        v2_version = _bootstrap_v2(v2_root)
        now_dt = datetime.now()
        response = {
            "ok": True,
            "v2_version": v2_version,
            "python_version": sys.version.split()[0],
            "season_episode_results": _run_season_episode_cases(payload.get("season_episode_cases") or []),
            "match_torrent_results": _run_match_torrent_cases(payload.get("match_torrent_cases") or []),
            "filter_group_results": _run_filter_group_cases(payload.get("filter_group_cases") or [], now_dt),
            "best_version_results": _run_best_version_cases(payload.get("best_version_cases") or [], now_dt),
            "tv_best_version_results": _run_tv_best_version_cases(payload.get("tv_best_version_cases") or []),
            "promo_results": _run_promo_cases(payload.get("promo_cases") or []),
            "sort_results": _run_sort_cases(payload.get("sort_cases") or [], now_dt),
        }
        _shutdown_v2()
    except Exception as exc:
        response = {
            "ok": False,
            "error": f"{type(exc).__name__}: {exc}",
            "traceback": traceback.format_exc(),
            "captured_stdout": captured_out.getvalue(),
        }
    finally:
        sys.stdout = real_stdout

    real_stdout.write(json.dumps(response, ensure_ascii=False))
    real_stdout.flush()
    return 0 if response.get("ok") else 1


if __name__ == "__main__":
    raise SystemExit(main())

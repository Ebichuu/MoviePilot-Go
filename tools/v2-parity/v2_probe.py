#!/usr/bin/env python3
"""
MoviePilot V2 Differential Parity Probe (tools/v2-parity/v2_probe.py)

Executes REAL MoviePilot V2 runtime code from a local checkout (--v2-root)
against JSON fixtures fed over stdin and emits JSON results on stdout so Go
can compare V2 and Go runtime outputs side-by-side.

Setup requirement (when running with -v2-root / -require-v2):
  Requires a Python 3.11+ interpreter with V2's core runtime dependencies
  installed (or MoviePilot V2's own venv). For a lightweight isolated venv:
    uv venv --python 3.12 "$env:LOCALAPPDATA/moviepilot-v2-parity-venv"
    uv pip install --python "$env:LOCALAPPDATA/moviepilot-v2-parity-venv/Scripts/python.exe" \\
      pydantic pydantic-settings jinja2 regex cn2an zhconv-rs anitopy cachetools \\
      ruamel.yaml PyYAML psutil requests torrentool SQLAlchemy greenlet aiosqlite \\
      alembic python-dotenv packaging pytz python-dateutil dateparser pycryptodome \\
      cryptography pyparsing lxml pyquery chardet urllib3 httpx aiofiles aioshutil \\
      click fastapi starlette apscheduler pympler parse langchain-core pyjwt passlib \\
      Pinyin2Hanzi redis qbittorrent-api transmission-rpc jieba-next watchfiles \\
      watchdog beautifulsoup4 tqdm

  The Go harness auto-discovers:
    1. -v2-python / V2_PARITY_PYTHON
    2. <v2-root>/.venv or <v2-root>/venv
    3. %LOCALAPPDATA%/moviepilot-v2-parity-venv (Windows) or ~/.local/share/moviepilot-v2-parity-venv
    4. python3 / python on PATH
"""

from __future__ import annotations

import argparse
import io
import json
import os
import shutil
import sys
import tempfile
import traceback
from pathlib import Path
from types import SimpleNamespace
from typing import Any, Dict, List, Optional


def _bootstrap_v2(v2_root: Path) -> str:
    """Add v2_root to sys.path and initialize isolated V2 test backend."""
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    # Prefer V2's own official test bootstrap (isolates CONFIG_DIR, shims
    # app.helper.sites if dynamic site pack is absent, and initializes temp SQLite).
    try:
        from app.testing.bootstrap import prepare_backend

        prepare_backend()
    except ModuleNotFoundError:
        tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-probe-cfg-")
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


def _run_media_path_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.core.metainfo import MetaInfo, MetaInfoPath

    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        mode = case.get("mode", "path")
        raw = case["input"]
        if mode == "title":
            meta = MetaInfo(title=raw)
        else:
            meta = MetaInfoPath(Path(raw))

        results[cid] = {
            "type": meta.type.value if getattr(meta, "type", None) else "",
            "name": meta.name or "",
            "cn_name": meta.cn_name or "",
            "en_name": meta.en_name or "",
            "year": str(meta.year) if meta.year is not None else "",
            "begin_season": int(meta.begin_season) if meta.begin_season is not None else 0,
            "end_season": int(meta.end_season) if meta.end_season is not None else 0,
            "begin_episode": int(meta.begin_episode) if meta.begin_episode is not None else 0,
            "end_episode": int(meta.end_episode) if meta.end_episode is not None else 0,
            "resolution": meta.resource_pix or "",
            "part": meta.part or "",
            "season": meta.season or "",
            "episode": meta.episode or "",
        }
    return results


def _run_rename_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.core.config import settings
    from app.core.context import MediaInfo
    from app.core.metainfo import MetaInfoPath
    from app.modules.filemanager.transhandler import TransHandler
    from app.schemas.types import MediaType

    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        src_path = Path(case["source_path"])
        meta = MetaInfoPath(src_path)

        mtype_raw = (case.get("media_type") or "").strip().lower()
        is_tv = mtype_raw in ("tv", "电视剧")
        mediainfo = MediaInfo()
        mediainfo.type = MediaType.TV if is_tv else MediaType.MOVIE
        if case.get("title"):
            mediainfo.title = case["title"]
        if case.get("year"):
            mediainfo.year = str(case["year"])
        if case.get("category"):
            mediainfo.category = case["category"]
        if case.get("tmdbid"):
            try:
                mediainfo.tmdb_id = int(case["tmdbid"])
            except ValueError:
                pass
        if case.get("imdbid"):
            mediainfo.imdb_id = case["imdbid"]

        if case.get("season"):
            meta.begin_season = int(case["season"])
            meta.total_season = 1
        eps = case.get("episodes") or []
        if eps:
            meta.begin_episode = int(eps[0])
            if len(eps) > 1:
                meta.end_episode = int(eps[-1])
                meta.total_episode = meta.end_episode - meta.begin_episode + 1
            else:
                meta.end_episode = None
                meta.total_episode = 1
        if is_tv:
            meta.type = MediaType.TV

        file_ext = src_path.suffix
        rename_dict = TransHandler.get_naming_dict(
            meta=meta,
            mediainfo=mediainfo,
            file_ext=file_ext,
        )
        template = (case.get("explicit_template") or "").strip()
        if not template:
            if is_tv:
                template = (case.get("tv_template") or "").strip() or settings.TV_RENAME_FORMAT
            else:
                template = (case.get("movie_template") or "").strip() or settings.MOVIE_RENAME_FORMAT

        try:
            rendered = TransHandler.get_rename_path(
                template_string=template,
                rename_dict=rename_dict,
            )
            results[cid] = {
                "path": rendered.as_posix(),
                "error": "",
            }
        except Exception as exc:
            results[cid] = {
                "path": "",
                "error": str(exc),
            }
    return results


def _run_wash_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.core.context import MediaInfo
    from app.core.metainfo import MetaInfoPath
    from app.modules.filemanager.storages.local import LocalStorage
    from app.modules.filemanager.transhandler import TransHandler
    from app.schemas import FileItem
    from app.schemas.types import MediaType

    handler = TransHandler()
    local = object.__new__(LocalStorage)
    results: Dict[str, Any] = {}

    for case in cases:
        cid = case["id"]
        tmp_dir = Path(tempfile.mkdtemp(prefix=f"mp-v2-wash-{cid}-"))
        try:
            src_root = tmp_dir / "downloads"
            lib_root = tmp_dir / "library"
            src_file = src_root / Path(case["source_rel"])
            src_file.parent.mkdir(parents=True, exist_ok=True)
            src_file.write_bytes(case.get("source_content", "video-payload").encode("utf-8"))

            for rel_path, body in (case.get("existing_files") or {}).items():
                p = lib_root / Path(rel_path)
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_bytes(str(body).encode("utf-8"))

            target_file = lib_root / Path(case["target_rel"])
            target_dir = target_file.parent
            target_dir.mkdir(parents=True, exist_ok=True)

            # TransHandler.transfer_media with need_rename=False transfers to
            # target_path / fileitem.name. Place source under the target filename
            # if source_rel's basename differs from target_rel's basename so both
            # V2 and Go target the exact same destination file path.
            actual_src = src_file
            if src_file.name != target_file.name:
                staged = tmp_dir / "staged" / target_file.name
                staged.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(src_file, staged)
                actual_src = staged

            in_meta = MetaInfoPath(target_file)
            mtype_raw = (case.get("media_type") or "").strip().lower()
            is_tv = mtype_raw in ("tv", "电视剧")
            mediainfo = MediaInfo()
            mediainfo.type = MediaType.TV if is_tv else MediaType.MOVIE
            mediainfo.title = case.get("title") or in_meta.name or "Unknown"
            if case.get("year"):
                mediainfo.year = str(case["year"])

            fileitem = FileItem(
                storage="local",
                type="file",
                path=actual_src.as_posix(),
                name=actual_src.name,
                basename=actual_src.stem,
                extension=actual_src.suffix.lstrip("."),
                size=actual_src.stat().st_size,
            )

            transfer_info = handler.transfer_media(
                fileitem=fileitem,
                in_meta=in_meta,
                mediainfo=mediainfo,
                target_storage="local",
                target_path=target_dir,
                transfer_type="copy",
                source_oper=local,
                target_oper=local,
                need_scrape=False,
                need_rename=False,
                need_notify=False,
                overwrite_mode=case.get("overwrite_mode") or "never",
            )

            surviving: List[str] = []
            for root_walk, _dirs, files in os.walk(lib_root):
                for fname in files:
                    rel = (Path(root_walk) / fname).relative_to(lib_root).as_posix()
                    surviving.append(rel)
            surviving.sort()

            target_content = ""
            if target_file.exists():
                target_content = target_file.read_text(encoding="utf-8", errors="replace")

            results[cid] = {
                "success": bool(transfer_info.success),
                "message": transfer_info.message or "",
                "surviving_files": surviving,
                "target_content": target_content,
            }
        finally:
            shutil.rmtree(tmp_dir, ignore_errors=True)

    return results


def _run_bluray_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.utils.system import SystemUtils

    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        tmp_dir = Path(tempfile.mkdtemp(prefix=f"mp-v2-bluray-{cid}-"))
        try:
            for d in case.get("dirs") or []:
                (tmp_dir / Path(d)).mkdir(parents=True, exist_ok=True)
            for rel_f, body in (case.get("files") or {}).items():
                fp = tmp_dir / Path(rel_f)
                fp.parent.mkdir(parents=True, exist_ok=True)
                fp.write_bytes(str(body).encode("utf-8"))

            results[cid] = {
                "is_bluray": bool(SystemUtils.is_bluray_dir(tmp_dir)),
            }
        finally:
            shutil.rmtree(tmp_dir, ignore_errors=True)
    return results


def _run_companion_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    # app.chain.transfer imports app.agent (which requires heavy optional LLM
    # packages like langchain). Stub app.agent only if unavailable so the real
    # TransferChain companion-matching methods can be imported cleanly.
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

    from app.chain.transfer import TransferChain
    from app.core.config import settings
    from app.schemas import FileItem

    # Instantiate TransferChain without starting background transfer threads,
    # binding the exact real V2 extension lists from settings.
    chain = object.__new__(TransferChain)
    chain._media_exts = list(settings.RMT_MEDIAEXT)
    chain._subtitle_exts = list(settings.RMT_SUBEXT)
    chain._audio_exts = list(settings.RMT_AUDIOEXT)
    chain._allowed_exts = chain._media_exts + chain._audio_exts + chain._subtitle_exts

    is_sub = chain._TransferChain__is_subtitle_file
    is_aud = chain._TransferChain__is_audio_file
    get_related = chain._TransferChain__get_related_main_file_key

    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        video_name = case["video_filename"]
        video_path = Path("/probe_dir") / video_name
        main_item = FileItem(
            storage="local",
            type="file",
            path=video_path.as_posix(),
            name=video_path.name,
            basename=video_path.stem,
            extension=video_path.suffix.lstrip("."),
        )

        matched_subs: List[str] = []
        matched_audios: List[str] = []
        for cand_name in case.get("candidates") or []:
            cand_path = Path("/probe_dir") / cand_name
            cand_item = FileItem(
                storage="local",
                type="file",
                path=cand_path.as_posix(),
                name=cand_path.name,
                basename=cand_path.stem,
                extension=cand_path.suffix.lstrip("."),
            )
            related = get_related(cand_item, [main_item])
            if related is None:
                continue
            if is_sub(cand_item):
                matched_subs.append(cand_name)
            elif is_aud(cand_item):
                matched_audios.append(cand_name)

        matched_subs.sort()
        matched_audios.sort()
        results[cid] = {
            "subtitles": matched_subs,
            "audios": matched_audios,
            "rmt_subext": list(settings.RMT_SUBEXT),
            "rmt_audioext": list(settings.RMT_AUDIOEXT),
        }
    return results


def _run_torrent_filter_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.core.context import TorrentInfo
    from app.helper.torrent import TorrentHelper

    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        flt = case.get("filter") or {}
        # Pass only non-empty filter keys just as V2 FilterTorrentsAction does.
        filter_params = {k: v for k, v in flt.items() if v not in (None, "")}
        kept_ids: List[str] = []
        for item in case.get("torrents") or []:
            ti = TorrentInfo(
                title=item.get("title") or "",
                description=item.get("description") or "",
                labels=list(item.get("labels") or []),
                uploadvolumefactor=item.get("uploadvolumefactor"),
                downloadvolumefactor=item.get("downloadvolumefactor"),
                size=item.get("size") or 0,
            )
            if TorrentHelper.filter_torrent(ti, filter_params):
                kept_ids.append(str(item["id"]))
        results[cid] = {
            "kept_ids": kept_ids,
        }
    return results


def _build_v2_action_context(ctx_dict: Dict[str, Any]):
    from app.schemas import ActionContext

    ctx = ActionContext()
    if not ctx_dict:
        return ctx
    if "torrents" in ctx_dict and ctx_dict["torrents"] is not None:
        ctx.torrents = ctx_dict["torrents"]
    if "medias" in ctx_dict and ctx_dict["medias"] is not None:
        ctx.medias = ctx_dict["medias"]
    if "downloads" in ctx_dict and ctx_dict["downloads"] is not None:
        ctx.downloads = ctx_dict["downloads"]
    if "fileitems" in ctx_dict and ctx_dict["fileitems"] is not None:
        ctx.fileitems = ctx_dict["fileitems"]
    if "workflow_context" in ctx_dict and ctx_dict["workflow_context"] is not None:
        ctx.workflow_context = dict(ctx_dict["workflow_context"])
    if "node_outputs" in ctx_dict and ctx_dict["node_outputs"] is not None:
        ctx.node_outputs = dict(ctx_dict["node_outputs"])
    if "runtime_state" in ctx_dict and ctx_dict["runtime_state"] is not None:
        ctx.runtime_state = dict(ctx_dict["runtime_state"])
    if "artifacts" in ctx_dict and ctx_dict["artifacts"] is not None:
        ctx.artifacts = dict(ctx_dict["artifacts"])
    if "progress" in ctx_dict and ctx_dict["progress"] is not None:
        ctx.progress = int(ctx_dict["progress"])
    if "content" in ctx_dict and ctx_dict["content"] is not None:
        ctx.content = ctx_dict["content"]
    return ctx


def _run_condition_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.chain.workflow import WorkflowExecutor

    results: Dict[str, Any] = {}
    for case in cases:
        cid = case["id"]
        wf = SimpleNamespace(
            id=9001,
            name="diff-cond",
            actions=[],
            flows=[],
            current_action=None,
            context=None,
            execution_config={"max_workers": 1},
            execution_state={},
        )
        executor = WorkflowExecutor(wf)
        executor.context = _build_v2_action_context(case.get("context") or {})
        executor.ensure_context_partitions()
        # Preserve explicit runtime_state fields (e.g., last_outputs) after partition init.
        raw_rs = (case.get("context") or {}).get("runtime_state") or {}
        if raw_rs:
            executor.context.runtime_state.update(raw_rs)

        try:
            matched = bool(executor.evaluate_condition(case.get("expression")))
            results[cid] = {"matched": matched, "is_error": False, "error": ""}
        except Exception as exc:
            results[cid] = {"matched": False, "is_error": True, "error": str(exc)}
        finally:
            executor.executor.shutdown(wait=True, cancel_futures=True)
    return results


def _run_dag_cases(cases: List[Dict[str, Any]]) -> Dict[str, Any]:
    from app.chain.workflow import WorkflowExecutor
    from app.schemas import ActionContext, ActionResult

    class _ProbeWorkflowManager:
        def __init__(self, node_behaviors: Dict[str, Any]):
            self.node_behaviors = node_behaviors
            self.executed: List[str] = []

        def execute(self, workflow_id, action, context=None, inputs=None, runtime=None, cancel_token=None):
            _ = workflow_id, inputs, runtime, cancel_token
            self.executed.append(action.id)
            ctx = context or ActionContext()
            beh = self.node_behaviors.get(action.id) or {}
            ok = beh.get("success", True)
            outputs = beh.get("outputs") or {}
            wf_updates = beh.get("workflow_context") or {}
            if wf_updates:
                ctx.workflow_context = dict(ctx.workflow_context or {})
                ctx.workflow_context.update(wf_updates)
            return ActionResult(
                success=bool(ok),
                message=beh.get("message") or ("ok" if ok else "forced failure"),
                context=ctx,
                outputs=outputs,
            )

        def excute(self, workflow_id, action, context=None):
            res = self.execute(workflow_id, action, context=context)
            return res.success, res.message, res.context

        def get_action_contract(self, action_type):
            _ = action_type
            return {}

    results: Dict[str, Any] = {}
    for idx, case in enumerate(cases, start=1):
        cid = case["id"]
        actions = []
        for act in case.get("actions") or []:
            entry = {
                "id": act["id"],
                "type": act.get("type") or "ProbeAction",
                "name": act.get("name") or act["id"],
                "data": dict(act.get("data") or {}),
            }
            if act.get("branch_policy"):
                entry["branch_policy"] = act["branch_policy"]
            if act.get("join_policy"):
                entry["join_policy"] = act["join_policy"]
            if act.get("fail_policy"):
                entry["fail_policy"] = act["fail_policy"]
            actions.append(entry)

        flows = []
        for fl in case.get("flows") or []:
            fentry = {
                "id": fl["id"],
                "source": fl["source"],
                "target": fl["target"],
            }
            if fl.get("condition"):
                fentry["condition"] = fl["condition"]
            if fl.get("data"):
                fentry["data"] = dict(fl["data"])
            flows.append(fentry)

        wf = SimpleNamespace(
            id=9100 + idx,
            name=f"diff-dag-{cid}",
            actions=actions,
            flows=flows,
            current_action=None,
            context=None,
            execution_config={"max_workers": 1},
            execution_state={},
        )
        executor = WorkflowExecutor(wf)
        if case.get("context"):
            executor.context = _build_v2_action_context(case["context"])
            executor.ensure_context_partitions()
        mgr = _ProbeWorkflowManager(case.get("node_behaviors") or {})
        executor.workflowmanager = mgr
        executor.execute()

        results[cid] = {
            "success": bool(executor.success),
            "executed": list(mgr.executed),
            "node_states": dict(executor.node_states),
            "error": executor.errmsg or "",
        }
    return results


def main() -> int:
    parser = argparse.ArgumentParser(description="MoviePilot V2 differential parity probe")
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
        response = {
            "ok": True,
            "v2_version": v2_version,
            "python_version": sys.version.split()[0],
            "media_path_results": _run_media_path_cases(payload.get("media_path_cases") or []),
            "rename_results": _run_rename_cases(payload.get("rename_cases") or []),
            "wash_results": _run_wash_cases(payload.get("wash_cases") or []),
            "bluray_results": _run_bluray_cases(payload.get("bluray_cases") or []),
            "companion_results": _run_companion_cases(payload.get("companion_cases") or []),
            "torrent_filter_results": _run_torrent_filter_cases(payload.get("torrent_filter_cases") or []),
            "condition_results": _run_condition_cases(payload.get("condition_cases") or []),
            "dag_results": _run_dag_cases(payload.get("dag_cases") or []),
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

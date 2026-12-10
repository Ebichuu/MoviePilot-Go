#!/usr/bin/env python3
"""
MoviePilot V2 File-Mutating HTTP API Differential Parity Probe
(tools/v2-parity/probe_api_files.py)

Mounts REAL MoviePilot V2 FastAPI routers (`history`, `storage`, `transfer`) with
REAL `FileManagerModule` (`LocalStorage` + `TransHandler`) over an isolated
temporary CONFIG_DIR, SQLite database, and per-scenario temporary filesystem root.
Executes seeded HTTP request scenarios via Starlette/FastAPI `TestClient` and
captures HTTP responses plus real filesystem, database, and EventManager side
effects so Go can compare V2 and Go `httpapi.NewRouter` side-by-side.
"""

from __future__ import annotations

import argparse
import base64
import hashlib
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
        return _OptionalDummy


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
    """Prevent accidental outbound network calls during parity probes."""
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
    ]
    for pkg_name, stub_prefix in optional_checks:
        try:
            __import__(pkg_name)
        except ImportError:
            missing_prefixes.append(stub_prefix)
    if missing_prefixes:
        sys.meta_path.insert(0, _OptionalPrefixFinder(missing_prefixes))


def _substitute_root(obj: Any, root_posix: str) -> Any:
    if isinstance(obj, str):
        return obj.replace("{{ROOT}}", root_posix).replace("{{STORAGE_ROOT}}", root_posix)
    if isinstance(obj, list):
        return [_substitute_root(item, root_posix) for item in obj]
    if isinstance(obj, dict):
        return {k: _substitute_root(v, root_posix) for k, v in obj.items()}
    return obj


def _normalize_root(obj: Any, root_posix: str) -> Any:
    if isinstance(obj, str):
        norm = obj.replace("\\", "/")
        if root_posix:
            parent_posix = root_posix.rsplit("/", 1)[0] if "/" in root_posix else ""
            if parent_posix and parent_posix != "/":
                norm = norm.replace(root_posix + "/..", parent_posix)
            norm = norm.replace(root_posix, "{{ROOT}}")
            if parent_posix and parent_posix != "/":
                norm = norm.replace(parent_posix, "{{PARENT}}")
        return norm
    if isinstance(obj, list):
        return [_normalize_root(item, root_posix) for item in obj]
    if isinstance(obj, dict):
        return {k: _normalize_root(v, root_posix) for k, v in obj.items()}
    return obj


def _snapshot_fs(root: Path, outside_base: Optional[Path], outside_names: List[str]) -> Dict[str, Any]:
    files: List[str] = []
    dirs: List[str] = []
    contents: Dict[str, str] = {}
    inodes: Dict[str, str] = {}
    if root.exists():
        for dirpath, dirnames, filenames in os.walk(root):
            dirnames.sort()
            filenames.sort()
            rel_dir = Path(dirpath).relative_to(root)
            for d in dirnames:
                rel = (rel_dir / d).as_posix()
                if rel.startswith("./"):
                    rel = rel[2:]
                dirs.append(rel)
            for fn in filenames:
                full = Path(dirpath) / fn
                rel = (rel_dir / fn).as_posix()
                if rel.startswith("./"):
                    rel = rel[2:]
                files.append(rel)
                try:
                    st = full.stat()
                    inodes[rel] = f"{st.st_dev}:{st.st_ino}"
                    if st.st_size <= 65536:
                        contents[rel] = hashlib.sha256(full.read_bytes()).hexdigest()
                except OSError:
                    pass
    files.sort()
    dirs.sort()

    outside_existing: List[str] = []
    if outside_base is not None:
        for name in sorted(outside_names):
            if (outside_base / name).exists():
                outside_existing.append(name)

    return {
        "files": files,
        "dirs": dirs,
        "contents": contents,
        "inodes": inodes,
        "outside_existing": outside_existing,
    }


def _make_stub_mediainfo(tmdbid: Optional[int], title: str, mtype_val: Optional[str]) -> Any:
    from app.core.context import MediaInfo
    from app.schemas.types import MediaType

    key = (title or "").lower()
    if tmdbid == 438631 or "dune" in key:
        m = MediaInfo()
        m.type = MediaType.MOVIE
        m.title = "Dune"
        m.en_title = "Dune"
        m.original_title = "Dune"
        m.year = "2021"
        m.tmdb_id = 438631
        m.source = "themoviedb"
        m.category = ""
        return m
    if tmdbid == 1396 or "breaking" in key:
        m = MediaInfo()
        m.type = MediaType.TV
        m.title = "Breaking Bad"
        m.en_title = "Breaking Bad"
        m.original_title = "Breaking Bad"
        m.year = "2008"
        m.tmdb_id = 1396
        m.source = "themoviedb"
        m.category = ""
        return m
    return None


def _bootstrap_v2_env(v2_root: Path, api_token: str) -> tuple[str, str, str]:
    root_str = str(v2_root.resolve())
    if root_str not in sys.path:
        sys.path.insert(0, root_str)

    tmp_cfg = tempfile.mkdtemp(prefix="mp-v2-files-probe-cfg-")
    os.environ["CONFIG_DIR"] = tmp_cfg
    os.environ["API_TOKEN"] = api_token
    os.environ["AI_AGENT_ENABLE"] = "false"

    _install_offline_network_guard()
    _install_missing_optional_stubs()

    try:
        from app.testing.bootstrap import prepare_backend

        prepare_backend()
    except ModuleNotFoundError:
        if "app.helper.sites" not in sys.modules:
            stub = types.ModuleType("app.helper.sites")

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

    from app.core.config import settings
    from app.core.module import ModuleManager
    from app.core.security import create_access_token
    from app.db import SessionFactory
    from app.db.models.user import User
    from app.helper.server import MoviePilotServerHelper
    from app.modules.filemanager import FileManagerModule
    from app.modules.filemanager.storages.local import LocalStorage

    settings.API_TOKEN = api_token
    settings.AI_AGENT_ENABLE = False

    user_id = 1
    with SessionFactory() as db:
        existing = db.query(User).filter(User.name == settings.SUPERUSER).first()
        if existing is None:
            existing = User(
                name=settings.SUPERUSER,
                email="admin@moviepilot.local",
                hashed_password="not-used-in-parity-probe",
                is_active=True,
                is_superuser=True,
                permissions={"manage": True},
            )
            db.add(existing)
            db.commit()
            db.refresh(existing)
        user_id = int(existing.id)

    jwt_token = create_access_token(
        userid=user_id,
        username=settings.SUPERUSER,
        super_user=True,
        level=2,
    )

    fm = FileManagerModule()
    fm._storage_schemas = [LocalStorage]
    fm._support_storages = [LocalStorage.schema.value]

    mm = ModuleManager()
    mm._modules = {"FileManagerModule": FileManagerModule}
    mm._running_modules = {"FileManagerModule": fm}

    async def _no_recognize_share(*_args: Any, **_kwargs: Any) -> None:
        return None

    MoviePilotServerHelper.async_query_recognize_share = staticmethod(_no_recognize_share)

    version = ""
    version_py = v2_root / "version.py"
    if version_py.exists():
        ns: Dict[str, Any] = {}
        try:
            exec(version_py.read_text(encoding="utf-8"), ns)
            version = str(ns.get("APP_VERSION", ""))
        except Exception:
            version = ""

    return version, tmp_cfg, jwt_token


def _build_v2_fastapi_app() -> tuple[Any, str]:
    from fastapi import APIRouter

    from app.api.apiv2_utils import API_V2_STR
    from app.api.endpoints import history, storage, transfer
    from app.core.config import settings
    from app.factory import create_app

    target_app = create_app()
    subset_v1 = APIRouter()
    subset_v1.include_router(history.router, prefix="/history", tags=["history"])
    subset_v1.include_router(storage.router, prefix="/storage", tags=["storage"])
    subset_v1.include_router(transfer.router, prefix="/transfer", tags=["transfer"])

    target_app.include_router(subset_v1, prefix=settings.API_V1_STR)
    target_app.include_router(subset_v1, prefix=API_V2_STR)
    return target_app, "files_target_routers"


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


def _reset_and_seed_db(scenario: Dict[str, Any], root_posix: str) -> None:
    from app.db import SessionFactory
    from app.db.models.downloadhistory import DownloadFiles, DownloadHistory
    from app.db.models.transferhistory import TransferHistory
    from app.db.systemconfig_oper import SystemConfigOper
    from app.schemas.types import SystemConfigKey

    with SessionFactory() as db:
        db.query(TransferHistory).delete()
        db.query(DownloadHistory).delete()
        db.query(DownloadFiles).delete()
        db.commit()

        for row in scenario.get("seed_transfer_history") or []:
            data = _substitute_root(dict(row), root_posix)
            db.add(TransferHistory(**data))

        for row in scenario.get("seed_download_history") or []:
            data = _substitute_root(dict(row), root_posix)
            db.add(DownloadHistory(**data))

        for row in scenario.get("seed_download_files") or []:
            data = _substitute_root(dict(row), root_posix)
            db.add(DownloadFiles(**data))

        db.commit()

    sys_oper = SystemConfigOper()
    dirs_conf = _substitute_root(scenario.get("seed_directories_conf") or [], root_posix)
    sys_oper.set(SystemConfigKey.Directories, dirs_conf)
    ep_rules = scenario.get("seed_episode_format_rules")
    if ep_rules is not None:
        sys_oper.set(SystemConfigKey.EpisodeFormatRuleTable, ep_rules)
    else:
        sys_oper.set(SystemConfigKey.EpisodeFormatRuleTable, [])


def _snapshot_db(root_posix: str) -> Dict[str, Any]:
    from app.db import SessionFactory
    from app.db.models.downloadhistory import DownloadFiles, DownloadHistory
    from app.db.models.transferhistory import TransferHistory

    with SessionFactory() as db:
        th_ids = sorted(int(r.id) for r in db.query(TransferHistory.id).all())
        dh_ids = sorted(int(r.id) for r in db.query(DownloadHistory.id).all())
        active_df = sorted(
            _normalize_root(str(r.fullpath or ""), root_posix)
            for r in db.query(DownloadFiles).filter(DownloadFiles.state == 1).all()
        )
    return {
        "transfer_history_ids": th_ids,
        "download_history_ids": dh_ids,
        "active_download_files": active_df,
    }


def _run_scenarios(
    fastapi_app: Any,
    jwt_token: str,
    api_token: str,
    scenarios: List[Dict[str, Any]],
) -> Dict[str, Any]:
    from fastapi.testclient import TestClient

    from app.chain.media import MediaChain
    from app.chain.transfer import TransferChain
    from app.core.event import eventmanager
    from app.core.metainfo import MetaInfoPath

    client = TestClient(fastapi_app, raise_server_exceptions=False)
    results: Dict[str, Any] = {}

    orig_send_event = eventmanager.send_event
    orig_recognize_media = MediaChain.recognize_media
    orig_recognize_by_path = MediaChain.recognize_by_path
    orig_obtain_images = TransferChain.obtain_images
    orig_cwd = os.getcwd()

    for scenario in scenarios:
        parent_tmp = Path(tempfile.mkdtemp(prefix="mp-v2-files-case-"))
        fs_root = parent_tmp / "root"
        fs_root.mkdir(parents=True, exist_ok=True)
        root_posix = fs_root.as_posix()

        try:
            # CRITICAL SAFETY: chdir into disposable fs_root so V2's unjailed
            # LocalStorage (e.g. POST /storage/delete with path=".") can NEVER
            # delete or mutate files in the host repository working directory!
            os.chdir(fs_root)

            outside_spec = scenario.get("seed_outside_files") or {}
            outside_names: List[str] = []
            for rel, content in outside_spec.items():
                p = parent_tmp / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(str(content), encoding="utf-8")
                outside_names.append(rel)

            now_ts = time.time()
            for idx, rel_dir in enumerate(scenario.get("seed_dirs") or []):
                d = fs_root / rel_dir
                d.mkdir(parents=True, exist_ok=True)
                ts = now_ts - 1000.0 - float(idx * 30)
                os.utime(d, (ts, ts))

            for rel_file, spec in (scenario.get("seed_files") or {}).items():
                full = fs_root / rel_file
                full.parent.mkdir(parents=True, exist_ok=True)
                if isinstance(spec, dict):
                    raw_b64 = spec.get("content_base64")
                    if raw_b64:
                        full.write_bytes(base64.b64decode(raw_b64))
                    else:
                        full.write_text(str(spec.get("content", "")), encoding="utf-8")
                    offset = spec.get("mtime_offset_sec")
                    if offset is not None:
                        ts = now_ts + float(offset)
                        os.utime(full, (ts, ts))
                else:
                    full.write_text(str(spec), encoding="utf-8")

            # Re-apply deterministic directory mtimes after creating child files
            # (creating files inside a dir updates the dir's mtime to now).
            for idx, rel_dir in enumerate(scenario.get("seed_dirs") or []):
                d = fs_root / rel_dir
                if d.exists():
                    ts = now_ts - 1000.0 - float(idx * 30)
                    os.utime(d, (ts, ts))

            _reset_and_seed_db(scenario, root_posix)

            try:
                tc = TransferChain()
                if hasattr(tc, "jobview") and hasattr(tc.jobview, "_TransferJobView__jobs"):
                    tc.jobview._TransferJobView__jobs.clear()
            except Exception:
                pass

            if scenario.get("enable_stub_metadata"):

                def _stub_recognize_media(
                    _self: Any,
                    meta: Any = None,
                    mtype: Any = None,
                    tmdbid: Optional[int] = None,
                    **_kwargs: Any,
                ) -> Any:
                    title = getattr(meta, "name", "") or getattr(meta, "title", "") if meta else ""
                    mtype_val = getattr(mtype, "value", str(mtype)) if mtype else None
                    return _make_stub_mediainfo(tmdbid, title, mtype_val)

                def _stub_recognize_by_path(
                    _self: Any,
                    path: Any,
                    episode_group: Optional[str] = None,
                    obtain_images: bool = True,
                ) -> Any:
                    from app.core.context import Context

                    p = Path(path)
                    meta = MetaInfoPath(p)
                    mediainfo = _make_stub_mediainfo(None, meta.name or meta.title or p.name, None)
                    return Context(meta_info=meta, media_info=mediainfo)

                def _stub_obtain_images(_self: Any, mediainfo: Any = None) -> Any:
                    return mediainfo

                MediaChain.recognize_media = _stub_recognize_media
                MediaChain.recognize_by_path = _stub_recognize_by_path
                TransferChain.obtain_images = _stub_obtain_images
            else:
                MediaChain.recognize_media = orig_recognize_media
                MediaChain.recognize_by_path = orig_recognize_by_path
                TransferChain.obtain_images = orig_obtain_images

            for req in scenario.get("requests") or []:
                req_id = req["id"]
                method = str(req.get("method") or "GET").upper()
                raw_path = str(req.get("path") or "/")
                path = (
                    raw_path.replace("{{ROOT}}", root_posix)
                    .replace("{{STORAGE_ROOT}}", root_posix)
                    .replace("{{API_TOKEN}}", api_token)
                )

                headers = dict(req.get("headers") or {})
                auth_mode = str(req.get("auth") or "jwt")
                if auth_mode == "jwt" and "Authorization" not in headers:
                    headers["Authorization"] = f"Bearer {jwt_token}"
                elif auth_mode == "api_key" and "X-API-KEY" not in headers:
                    headers["X-API-KEY"] = api_token

                body_bytes: Optional[bytes] = None
                if "body_json" in req and req["body_json"] is not None:
                    sub_body = _substitute_root(req["body_json"], root_posix)
                    body_bytes = json.dumps(sub_body, ensure_ascii=False).encode("utf-8")
                    headers.setdefault("Content-Type", "application/json")
                elif req.get("body_base64"):
                    body_bytes = base64.b64decode(req["body_base64"])

                captured_events: List[Dict[str, Any]] = []

                def _capturing_send_event(etype: Any, data: Any = None, *a: Any, **kw: Any) -> None:
                    et_str = etype.value if hasattr(etype, "value") else str(etype)
                    safe_data: Dict[str, Any] = {}
                    if isinstance(data, dict):
                        for k, v in data.items():
                            if isinstance(v, (str, int, float, bool)) or v is None:
                                safe_data[str(k)] = _normalize_root(v, root_posix)
                            else:
                                safe_data[str(k)] = _normalize_root(str(v), root_posix)
                    captured_events.append(
                        {
                            "type": et_str,
                            "data": safe_data,
                        }
                    )
                    return orig_send_event(etype, data, *a, **kw)

                eventmanager.send_event = _capturing_send_event
                try:
                    resp = client.request(method, path, headers=headers, content=body_bytes)
                finally:
                    eventmanager.send_event = orig_send_event

                content_type = resp.headers.get("content-type", "")
                raw_bytes = resp.content or b""
                body_text = resp.text
                parsed_json: Any = None
                is_json = False
                if body_text.strip() and (
                    "json" in content_type.lower() or body_text.lstrip().startswith(("{", "["))
                ):
                    try:
                        parsed_json = _normalize_root(resp.json(), root_posix)
                        is_json = True
                    except Exception:
                        is_json = False

                results[req_id] = {
                    "status_code": int(resp.status_code),
                    "content_type": content_type,
                    "body_text": _normalize_root(body_text, root_posix),
                    "body_base64": base64.b64encode(raw_bytes).decode("ascii") if len(raw_bytes) <= 65536 else "",
                    "is_json": is_json,
                    "json": parsed_json,
                    "fs": _snapshot_fs(fs_root, parent_tmp, outside_names),
                    "db": _snapshot_db(root_posix),
                    "events": captured_events,
                }
        finally:
            try:
                os.chdir(orig_cwd)
            except OSError:
                pass
            MediaChain.recognize_media = orig_recognize_media
            MediaChain.recognize_by_path = orig_recognize_by_path
            TransferChain.obtain_images = orig_obtain_images
            eventmanager.send_event = orig_send_event
            shutil.rmtree(parent_tmp, ignore_errors=True)

    return results


def main() -> int:
    parser = argparse.ArgumentParser(
        description="MoviePilot V2 File-Mutating HTTP API differential parity probe"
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

        api_token = str(payload.get("api_token") or "parity-files-api-token")
        v2_version, tmp_cfg, jwt_token = _bootstrap_v2_env(v2_root, api_token)
        fastapi_app, router_mode = _build_v2_fastapi_app()
        results = _run_scenarios(
            fastapi_app,
            jwt_token,
            api_token,
            payload.get("scenarios") or [],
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

    real_stdout.write(json.dumps(response, ensure_ascii=False, default=str))
    real_stdout.flush()
    return 0 if response.get("ok") else 1


if __name__ == "__main__":
    raise SystemExit(main())

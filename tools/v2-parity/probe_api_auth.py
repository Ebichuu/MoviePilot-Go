#!/usr/bin/env python3
"""
MoviePilot V2 All-Endpoint Auth-Tier Extractor (tools/v2-parity/probe_api_auth.py)

Statically inspects MoviePilot V2's FastAPI router definitions
(`app/api/apiv1.py`, `app/api/endpoints/*.py`, `app/api/servarr.py`,
`app/api/servcookie.py`) via Python's standard-library `ast` module without
starting a server or importing optional third-party runtime packages.

Emits a deterministic JSON inventory on stdout containing every V2 HTTP endpoint,
its source module, normalized path, exact FastAPI auth dependency tier, inline
auth checks, and transparent out-of-scope classification per README.md.
"""

from __future__ import annotations

import argparse
import ast
import json
import re
import sys
import traceback
from collections import Counter
from pathlib import Path
from typing import Any, Dict, List, Optional, Tuple

HTTP_DECORATORS = {
    "get",
    "post",
    "put",
    "delete",
    "patch",
    "options",
    "head",
    "api_route",
}

DB_DEPS = {"get_db", "get_async_db"}

# Out-of-scope modules explicitly excluded by MoviePilot Go's README.md design boundary.
EXCLUDED_MODULES: Dict[str, str] = {
    "agent": "ai_llm_agent_mcp",
    "llm": "ai_llm_agent_mcp",
    "mcp": "ai_llm_agent_mcp",
    "openai": "ai_llm_agent_mcp",
    "anthropic": "ai_llm_agent_mcp",
    "notification": "third_party_notification_channel",
}

# Individual routes in otherwise in-scope modules that belong to explicitly excluded features.
EXCLUDED_ROUTES: Dict[Tuple[str, str], str] = {
    ("POST", "/api/v1/history/transfer/ai-redo"): "ai_feature_route",
    ("POST", "/api/v1/history/transfer/{param}/ai-redo"): "ai_feature_route",
    ("POST", "/api/v1/search/recommend"): "ai_feature_route",
    ("GET", "/api/v1/plugin/history/{param}"): "python_plugin_market",
    ("GET", "/api/v1/plugin/releases/{param}"): "python_plugin_market",
    ("GET", "/api/v1/plugin/rating"): "python_plugin_market",
    ("GET", "/api/v1/plugin/rating/{param}"): "python_plugin_market",
    ("POST", "/api/v1/plugin/rating/{param}"): "python_plugin_market",
    ("POST", "/api/v1/plugin/clone/{param}"): "python_plugin_market",
}

# Dependency priority (higher number = stricter auth tier when multiple appear).
AUTH_DEP_TO_TIER: Dict[str, Tuple[str, int]] = {
    "get_current_active_superuser": ("get_current_active_superuser", 90),
    "get_current_active_superuser_async": ("get_current_active_superuser", 90),
    "_verify_log_resource_superuser": ("verify_resource_superuser", 85),
    "get_current_active_manage_user": ("get_current_active_manage_user", 80),
    "get_current_active_manage_user_async": ("get_current_active_manage_user", 80),
    "get_current_active_user": ("get_current_active_user", 70),
    "get_current_active_user_async": ("get_current_active_user", 70),
    "verify_token": ("verify_token", 60),
    "verify_apikey": ("verify_apikey", 55),
    "verify_apitoken": ("verify_apitoken", 50),
    "_verify_plugin_static_file_access": ("verify_plugin_static_file", 45),
    "verify_resource_token": ("verify_resource_token", 40),
    "verify_update_auth": ("cookiecloud_update_auth", 35),
    "openai_bearer_scheme": ("openai_bearer", 30),
    "anthropic_api_key_header": ("anthropic_api_key", 30),
    "verify_server_enabled": ("public", 10),
}

PARAM_RE = re.compile(r"\{([^}]+)\}")


def _normalize_path(raw_path: str) -> str:
    """Normalize FastAPI path for cross-router comparison (strip trailing slash, canonicalize params)."""
    path = raw_path.strip()
    if not path.startswith("/"):
        path = "/" + path
    while "//" in path:
        path = path.replace("//", "/")
    if len(path) > 1 and path.endswith("/"):
        path = path[:-1]

    def _replace_param(match: re.Match[str]) -> str:
        inner = match.group(1)
        if ":" in inner:
            _, conv = inner.split(":", 1)
            if conv.strip() == "path":
                return "{path}"
        return "{param}"

    return PARAM_RE.sub(_replace_param, path)


def _extract_depends_targets(node: ast.AST) -> List[str]:
    """Extract callable names passed to FastAPI Depends(...) or Security(...)."""
    deps: List[str] = []
    for child in ast.walk(node):
        if not isinstance(child, ast.Call):
            continue
        func_name: Optional[str] = None
        if isinstance(child.func, ast.Name) and child.func.id in ("Depends", "Security"):
            if child.args:
                func_name = ast.unparse(child.args[0])
        elif isinstance(child.func, ast.Attribute) and child.func.attr in ("Depends", "Security"):
            if child.args:
                func_name = ast.unparse(child.args[0])
        if func_name:
            # Strip module prefix if written as security.verify_token
            short = func_name.split(".")[-1]
            if short not in DB_DEPS:
                deps.append(short)
    return deps


def _parse_apiv1_prefixes(v2_root: Path) -> Dict[str, str]:
    """Read module -> /api/v1/<prefix> mappings from app/api/apiv1.py."""
    apiv1_path = v2_root / "app" / "api" / "apiv1.py"
    if not apiv1_path.is_file():
        raise FileNotFoundError(f"V2 apiv1.py not found: {apiv1_path}")

    tree = ast.parse(apiv1_path.read_text(encoding="utf-8"), filename=str(apiv1_path))
    prefixes: Dict[str, str] = {}
    for node in ast.walk(tree):
        if (
            isinstance(node, ast.Call)
            and isinstance(node.func, ast.Attribute)
            and node.func.attr == "include_router"
            and node.args
            and isinstance(node.args[0], ast.Attribute)
            and isinstance(node.args[0].value, ast.Name)
        ):
            mod = node.args[0].value.id
            pref = ""
            for kw in node.keywords:
                if kw.arg == "prefix" and isinstance(kw.value, ast.Constant):
                    pref = str(kw.value.value)
            prefixes[mod] = "/api/v1" + pref
    return prefixes


def _classify_auth_tier(
    raw_deps: List[str],
    body_source: str,
    normalized_path: str,
) -> Tuple[str, List[str]]:
    """Resolve canonical V2 auth tier and record notable inline auth checks."""
    inline_notes: List[str] = []

    best_tier = "public"
    best_prio = 0
    for dep in raw_deps:
        mapped = AUTH_DEP_TO_TIER.get(dep)
        if mapped is not None:
            tier, prio = mapped
            if prio > best_prio:
                best_tier = tier
                best_prio = prio
        else:
            inline_notes.append(f"unknown_dep:{dep}")

    # Detect inline token/auth checks on routes that do not use a FastAPI Security/Depends gate.
    if best_tier == "public":
        if 'token != "moviepilot"' in body_source or "token != 'moviepilot'" in body_source:
            best_tier = "public_static_token"
            inline_notes.append("static_query_token:moviepilot")
        elif "authorization != settings.API_TOKEN" in body_source:
            best_tier = "seerr_apitoken"
            inline_notes.append("inline_header_authorization_api_token")

    # Detect inline role / ownership checks inside authenticated handlers.
    if "is_superuser" in body_source and best_tier in (
        "verify_token",
        "get_current_active_user",
    ):
        inline_notes.append("inline_is_superuser_check")
    if "get_accessible_subscribe" in body_source:
        inline_notes.append("inline_owner_or_superuser_check")
    if "permissions" in body_source and best_tier in (
        "verify_token",
        "get_current_active_user",
    ):
        inline_notes.append("inline_permissions_check")
    if normalized_path == "/api/v1/plugin/file/{param}/{path}":
        inline_notes.append("auth_remote_anonymous_else_resource_token")

    return best_tier, sorted(set(inline_notes))


def _classify_exclusion(module_name: str, method: str, normalized_path: str) -> Tuple[bool, str]:
    """Determine if a V2 endpoint is explicitly out of scope per README.md."""
    if module_name in EXCLUDED_MODULES:
        return True, EXCLUDED_MODULES[module_name]
    reason = EXCLUDED_ROUTES.get((method, normalized_path))
    if reason:
        return True, reason
    return False, ""


def _scan_router_file(
    v2_root: Path,
    file_path: Path,
    module_name: str,
    base_prefix: str,
) -> List[Dict[str, Any]]:
    source = file_path.read_text(encoding="utf-8")
    tree = ast.parse(source, filename=str(file_path))
    rel_file = file_path.relative_to(v2_root).as_posix()

    # Collect router-level dependencies (e.g. APIRouter(dependencies=[Depends(...)]))
    router_deps: List[str] = []
    for node in tree.body:
        if isinstance(node, ast.Assign):
            if any(isinstance(t, ast.Name) and "router" in t.id for t in node.targets):
                router_deps.extend(_extract_depends_targets(node.value))

    records: List[Dict[str, Any]] = []
    for node in tree.body:
        if not isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
            continue
        body_source = ast.get_source_segment(source, node) or ""
        param_deps = _extract_depends_targets(node.args)

        for dec in node.decorator_list:
            if not (isinstance(dec, ast.Call) and isinstance(dec.func, ast.Attribute)):
                continue
            attr = dec.func.attr
            if attr not in HTTP_DECORATORS:
                continue

            subpath = ""
            if dec.args and isinstance(dec.args[0], ast.Constant):
                subpath = str(dec.args[0].value)

            methods = [attr.upper()]
            if attr == "api_route":
                for kw in dec.keywords:
                    if kw.arg == "methods" and isinstance(kw.value, (ast.List, ast.Tuple)):
                        parsed = [
                            str(elt.value).upper()
                            for elt in kw.value.elts
                            if isinstance(elt, ast.Constant)
                        ]
                        if parsed:
                            methods = parsed

            dec_deps: List[str] = []
            for kw in dec.keywords:
                if kw.arg == "dependencies":
                    dec_deps.extend(_extract_depends_targets(kw.value))

            raw_deps = sorted(set(router_deps + dec_deps + param_deps))
            raw_path = base_prefix + subpath
            norm_path = _normalize_path(raw_path)
            auth_tier, inline_notes = _classify_auth_tier(raw_deps, body_source, norm_path)

            for method in methods:
                excluded, exclude_reason = _classify_exclusion(module_name, method, norm_path)
                records.append(
                    {
                        "method": method,
                        "path": raw_path,
                        "normalized_path": norm_path,
                        "module": module_name,
                        "handler": node.name,
                        "source_file": rel_file,
                        "line": int(node.lineno),
                        "raw_dependencies": raw_deps,
                        "auth_tier": auth_tier,
                        "inline_auth_notes": inline_notes,
                        "excluded": excluded,
                        "exclude_reason": exclude_reason,
                    }
                )

    return records


def _read_v2_version(v2_root: Path) -> str:
    version_py = v2_root / "version.py"
    if not version_py.is_file():
        return ""
    ns: Dict[str, Any] = {}
    try:
        exec(version_py.read_text(encoding="utf-8"), ns)
        return str(ns.get("APP_VERSION", ""))
    except Exception:
        return ""


def extract_v2_auth_inventory(v2_root: Path) -> Dict[str, Any]:
    if not v2_root.is_dir():
        raise FileNotFoundError(f"v2 root directory not found: {v2_root}")

    prefixes = _parse_apiv1_prefixes(v2_root)
    endpoints: List[Dict[str, Any]] = []

    for mod_name, base_prefix in sorted(prefixes.items()):
        ep_file = v2_root / "app" / "api" / "endpoints" / f"{mod_name}.py"
        if not ep_file.is_file():
            raise FileNotFoundError(f"V2 endpoint module missing: {ep_file}")
        endpoints.extend(_scan_router_file(v2_root, ep_file, mod_name, base_prefix))

    servarr_py = v2_root / "app" / "api" / "servarr.py"
    if servarr_py.is_file():
        endpoints.extend(_scan_router_file(v2_root, servarr_py, "servarr", "/api/v3"))

    servcookie_py = v2_root / "app" / "api" / "servcookie.py"
    if servcookie_py.is_file():
        endpoints.extend(_scan_router_file(v2_root, servcookie_py, "servcookie", "/cookiecloud"))

    endpoints.sort(key=lambda e: (e["module"], e["normalized_path"], e["method"], e["line"]))

    excluded_by_reason = Counter(e["exclude_reason"] for e in endpoints if e["excluded"])
    by_auth_tier = Counter(e["auth_tier"] for e in endpoints)
    in_scope_by_auth_tier = Counter(e["auth_tier"] for e in endpoints if not e["excluded"])

    total = len(endpoints)
    excluded_count = sum(1 for e in endpoints if e["excluded"])
    in_scope_count = total - excluded_count

    return {
        "ok": True,
        "v2_version": _read_v2_version(v2_root),
        "python_version": sys.version.split()[0],
        "summary": {
            "total": total,
            "in_scope": in_scope_count,
            "excluded": excluded_count,
            "excluded_by_reason": dict(sorted(excluded_by_reason.items())),
            "by_auth_tier": dict(sorted(by_auth_tier.items())),
            "in_scope_by_auth_tier": dict(sorted(in_scope_by_auth_tier.items())),
        },
        "endpoints": endpoints,
    }


def main() -> int:
    parser = argparse.ArgumentParser(
        description="MoviePilot V2 all-endpoint auth-tier extractor"
    )
    parser.add_argument("--v2-root", required=True, help="Path to local moviepilot_v2 checkout")
    args = parser.parse_args()

    try:
        output = extract_v2_auth_inventory(Path(args.v2_root))
    except Exception as exc:
        output = {
            "ok": False,
            "error": f"{type(exc).__name__}: {exc}",
            "traceback": traceback.format_exc(),
        }

    sys.stdout.write(json.dumps(output, ensure_ascii=False))
    sys.stdout.flush()
    return 0 if output.get("ok") else 1


if __name__ == "__main__":
    raise SystemExit(main())

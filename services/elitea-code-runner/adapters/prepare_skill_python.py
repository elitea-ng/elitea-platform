#!/usr/bin/env python3
"""Zero-execution 3-tier static dependency discovery and binary-wheel preparation for skill scripts.

NEVER executes user skill Python code. Uses bounded ast.parse + tomllib + pip --only-binary=:all:.
"""

from __future__ import annotations

import argparse
import ast
import hashlib
import html
import html.parser
import http.client
import http.server
import importlib.machinery
import io
import json
import os
from pathlib import Path, PurePosixPath
import platform as sys_platform
import re
import shutil
import ssl
import stat
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import tomllib
from typing import Any
import urllib.parse
import zipfile

MAX_FILE_BYTES = 256 * 1024
MAX_AST_NODES_PER_FILE = 40_000
MAX_REQUIREMENTS = 128
MAX_REQUIREMENT_LEN = 256
MAX_BUNDLE_FILES = 4096
MAX_BUNDLE_UNPACKED_BYTES = 256 * 1024 * 1024
MAX_TAR_BYTES = 128 * 1024 * 1024
MAX_BUNDLE_JSON_BYTES = 4 * 1024 * 1024
MAX_JOB_BYTES = 1024 * 1024
MAX_MARKER_BYTES = 256 * 1024
MAX_POLICY_SIDECAR_BYTES = 4096
MAX_WHEEL_METADATA_BYTES = 64 * 1024
MAX_MIRROR_INDEX_BYTES = 16 * 1024 * 1024
MAX_MIRROR_REDIRECTS = 3
MAX_SKILL_FILES = 256
MAX_ALLOWLIST_ENTRIES = 256
MAX_AUTHOR_LOCK_ENTRIES = 2048
MAX_REGISTRY_URL_BYTES = 256
BUNDLE_JSON_NAME = "bundle.json"
LOCK_FILE_NAME = "elitea-python-lock.json"
WHEELS_TAR_NAME = "skill-wheels.tar"
POLICY_SIDECAR_NAME = ".elitea-python-preparation-policy.json"
SKILL_WHEELS_RUNTIME = "cpython-3.12-skill-wheels"
JOB_REQUIRED_FIELDS = (
    "revision",
    "language",
    "source",
    "preparer_image_digest",
    "policy_revision",
    "timeout_seconds",
)
JOB_OPTIONAL_FIELDS = ("platform", "packages", "registries", "author_lock")
MARKER_FIELDS = (
    "revision",
    "status",
    "source_sha256",
    "preparer_image_digest",
    "policy_revision",
    "timeout_seconds",
    "started_unix_ms",
    "deadline_unix_ms",
    "bundle",
)
_SKIP_IMPORTS = frozenset({"micropip", "elitea_platform"})

IMPORT_TO_PYPI_ALIASES: dict[str, str] = {
    "PIL": "Pillow",
    "yaml": "PyYAML",
    "bs4": "beautifulsoup4",
    "docx": "python-docx",
    "pptx": "python-pptx",
    "fitz": "PyMuPDF",
    "cv2": "opencv-python-headless",
    "sklearn": "scikit-learn",
    "dateutil": "python-dateutil",
    "dotenv": "python-dotenv",
    "jwt": "PyJWT",
    "Crypto": "pycryptodome",
    "magic": "python-magic",
}

_PEP723_RE = re.compile(
    r"(?m)^# /// (?P<type>[a-zA-Z0-9-]+)\s*$\n(?P<body>(?:^#(?: .*|)\n)*?)^# ///\s*$"
)
_REQ_SPEC_RE = re.compile(
    r"^[A-Za-z0-9][A-Za-z0-9._-]*"
    r"(?:\[[A-Za-z0-9._,-]+\])?"
    r"(?:\s*(?:===|==|!=|<=|>=|~=|<|>)\s*[A-Za-z0-9._+!*~-]+"
    r"(?:\s*,\s*(?:===|==|!=|<=|>=|~=|<|>)\s*[A-Za-z0-9._+!*~-]+)*)?$"
)
_REQ_NAME_RE = re.compile(r"^([A-Za-z0-9][A-Za-z0-9._-]*)")
_HEX64_RE = re.compile(r"^[a-f0-9]{64}$")
_SAFE_IDENT_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")
_POLICY_REV_RE = re.compile(r"^[A-Za-z0-9._-]{1,128}$")
_IMAGE_DIGEST_RE = re.compile(r"^sha256:[a-f0-9]{64}$")
_DNS_LABEL_RE = re.compile(r"^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$")
_URL_SEGMENT_RE = re.compile(r"^[A-Za-z0-9._~-]+$")
_PRINTABLE_NO_SPACE_RE = re.compile(r"^[\x21-\x7e]+$")
_ALLOW_PART_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,213}$")
_WHEEL_FILENAME_RE = re.compile(
    r"^(?P<name>[A-Za-z0-9](?:[A-Za-z0-9._]*[A-Za-z0-9])?)"
    r"-(?P<version>[A-Za-z0-9.+!_]+)"
    r"(?:-[0-9][A-Za-z0-9.]*)?-[^-]+-[^-]+-[^-]+\.whl$"
)


class SkillPreparationError(Exception):
    """Typed failure during static discovery, wheel preparation, or verification."""

    def __init__(self, code: str, detail: str = "") -> None:
        self.code = code
        self.detail = detail
        super().__init__(f"{code}: {detail}" if detail else code)


def normalize_package_name(name: str) -> str:
    """Normalize package distribution name per PEP 503."""
    return re.sub(r"[-_.]+", "-", name).lower().strip("-")


def validate_rel_path(rel_path: str) -> str:
    """Validate a relative POSIX path inside a skill or bundle without traversal or controls."""
    if not isinstance(rel_path, str) or not rel_path or len(rel_path) > 512:
        raise SkillPreparationError("invalid_path", "path length invalid")
    if "\x00" in rel_path or "\\" in rel_path or rel_path.startswith("/"):
        raise SkillPreparationError("invalid_path", "forbidden character in path")
    if any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in rel_path):
        raise SkillPreparationError("invalid_path", "control character in path")
    parts = rel_path.split("/")
    if any(part in ("", ".", "..") for part in parts):
        raise SkillPreparationError("invalid_path", "path traversal segment")
    return PurePosixPath(*parts).as_posix()


def validate_requirement(raw: str) -> str:
    """Validate one PEP 508 name/version specifier, rejecting URLs, VCS, paths, options, and controls."""
    if not isinstance(raw, str):
        raise SkillPreparationError("invalid_requirement", "requirement must be a string")
    if "\x00" in raw or any(ord(ch) < 0x20 or ord(ch) > 0x7E for ch in raw):
        raise SkillPreparationError("invalid_requirement", "invalid characters in requirement")
    spec = raw.strip()
    if not spec or len(spec) > MAX_REQUIREMENT_LEN:
        raise SkillPreparationError("invalid_requirement", "requirement empty or too long")
    if spec.startswith("-") or any(bad in spec for bad in (":", "/", "@", ";", "\\", "..")):
        raise SkillPreparationError("invalid_requirement", "forbidden URL, path, option, or marker")
    if not _REQ_SPEC_RE.fullmatch(spec):
        raise SkillPreparationError("invalid_requirement", "malformed requirement specifier")
    return spec


def _requirement_pkg_key(spec: str) -> str:
    match = _REQ_NAME_RE.match(spec)
    if not match:
        raise SkillPreparationError("invalid_requirement", "missing package name")
    return normalize_package_name(match.group(1))


def _split_requirement_name_spec(spec: str) -> tuple[str, str | None]:
    match = _REQ_NAME_RE.match(spec)
    if not match:
        raise SkillPreparationError("invalid_requirement", "missing package name")
    name = match.group(1)
    rest = spec[len(name) :].strip()
    return normalize_package_name(name), rest or None


def _registry_host(url: Any) -> str | None:
    if not isinstance(url, str) or len(url) > MAX_REGISTRY_URL_BYTES or not url.endswith("/"):
        return None
    if not url.startswith("https://"):
        return None
    rest = url[len("https://") :]
    slash = rest.find("/")
    if slash <= 0:
        return None
    host = rest[:slash]
    path = rest[slash + 1 :]
    if len(host) > 253:
        return None
    labels = host.split(".")
    if not all(_DNS_LABEL_RE.fullmatch(label) for label in labels):
        return None
    if labels[-1].isdigit():
        return None
    if path:
        for segment in path[:-1].split("/"):
            if not segment or segment in (".", "..") or not _URL_SEGMENT_RE.fullmatch(segment):
                return None
    return host


def validate_platform(value: Any) -> dict[str, str]:
    """Validate target platform triple matching Rust NativePlatform."""
    if not isinstance(value, dict) or set(value.keys()) != {"os", "arch", "abi"}:
        raise SkillPreparationError("invalid_preparation", "invalid platform fields")
    os_name, arch, abi = value["os"], value["arch"], value["abi"]
    if os_name != "linux" or arch not in ("amd64", "arm64") or abi != "gnu":
        raise SkillPreparationError("invalid_preparation", "unsupported platform triple")
    return {"os": os_name, "arch": arch, "abi": abi}


def detect_runtime_platform() -> dict[str, str]:
    """Detect the current runtime platform triple for Wave 7C lock metadata."""
    os_name = "linux" if sys.platform.startswith("linux") else sys_platform.system().lower() or "unknown"
    machine = sys_platform.machine().lower()
    if machine in ("x86_64", "amd64"):
        arch = "amd64"
    elif machine in ("aarch64", "arm64"):
        arch = "arm64"
    else:
        arch = machine or "unknown"
    abi = "gnu" if os_name == "linux" else "none"
    return {"os": os_name, "arch": arch, "abi": abi}


def _validate_resolved_packages(value: Any) -> list[dict[str, str]]:
    if not isinstance(value, list) or len(value) > MAX_BUNDLE_FILES:
        raise SkillPreparationError("invalid_bundle_json", "invalid resolved_packages")
    prev: tuple[str, str, str] | None = None
    cleaned: list[dict[str, str]] = []
    for item in value:
        if not isinstance(item, dict) or set(item.keys()) != {"name", "version", "wheel_sha256"}:
            raise SkillPreparationError("invalid_bundle_json", "invalid resolved package entry")
        name, version, sha = item["name"], item["version"], item["wheel_sha256"]
        if (
            not isinstance(name, str)
            or not name
            or len(name) > 256
            or not _PRINTABLE_NO_SPACE_RE.fullmatch(name)
            or not isinstance(version, str)
            or not version
            or len(version) > 128
            or not _PRINTABLE_NO_SPACE_RE.fullmatch(version)
            or not isinstance(sha, str)
            or not _HEX64_RE.fullmatch(sha)
        ):
            raise SkillPreparationError("invalid_bundle_json", "invalid resolved package fields")
        key = (name, version, sha)
        if prev is not None and key <= prev:
            raise SkillPreparationError("invalid_bundle_json", "unsorted or duplicate resolved_packages")
        prev = key
        cleaned.append({"name": name, "version": version, "wheel_sha256": sha})
    return cleaned


def _validate_bundle_platform(value: Any) -> dict[str, str]:
    if not isinstance(value, dict) or set(value.keys()) != {"os", "arch", "abi"}:
        raise SkillPreparationError("invalid_bundle_json", "invalid bundle platform")
    out: dict[str, str] = {}
    for key in ("os", "arch", "abi"):
        part = value[key]
        if (
            not isinstance(part, str)
            or not part
            or len(part) > 64
            or not _PRINTABLE_NO_SPACE_RE.fullmatch(part)
        ):
            raise SkillPreparationError("invalid_bundle_json", "invalid bundle platform field")
        out[key] = part
    return out


def parse_allowlist(packages: Any) -> list[tuple[str, str, str | None]] | None:
    """Parse canonical Code package allowlist entries matching code_packages.mjs."""
    if packages is None:
        return None
    if not isinstance(packages, list) or len(packages) > MAX_ALLOWLIST_ENTRIES:
        raise SkillPreparationError("invalid_preparation", "invalid packages allowlist")
    parsed: list[tuple[str, str, str | None]] = []
    for entry in packages:
        if not isinstance(entry, str) or not entry or len(entry) > 256 or entry.strip() != entry:
            raise SkillPreparationError("invalid_preparation", "invalid allowlist entry")
        if ":" not in entry:
            raise SkillPreparationError("invalid_preparation", "missing ecosystem prefix")
        ecosystem, rest = entry.split(":", 1)
        if ecosystem not in ("npm", "jsr", "pypi", "crates"):
            raise SkillPreparationError("invalid_preparation", "unsupported ecosystem")
        at_idx = rest.find("@", 1 if rest.startswith("@") else 0)
        if at_idx >= 0:
            name, spec = rest[:at_idx], rest[at_idx + 1 :]
            if not spec or any(ord(ch) < 0x20 or ord(ch) > 0x7E for ch in spec):
                raise SkillPreparationError("invalid_preparation", "invalid allowlist spec")
        else:
            name, spec = rest, None
        if ecosystem in ("pypi", "crates"):
            if not _ALLOW_PART_RE.fullmatch(name):
                raise SkillPreparationError("invalid_preparation", "invalid allowlist package name")
        elif not name or len(name) > 256:
            raise SkillPreparationError("invalid_preparation", "invalid allowlist package name")
        if ecosystem == "pypi":
            name = normalize_package_name(name)
        elif ecosystem == "crates":
            name = name.lower().replace("-", "_")
        parsed.append((ecosystem, name, spec))
    return parsed


def parse_python_registries(registries: Any) -> dict[str, str] | None:
    """Validate native CPython mirror registries (`pypi` required; `pyodide` optional)."""
    if registries is None:
        return None
    if not isinstance(registries, dict):
        raise SkillPreparationError("invalid_preparation", "registries must be an object")
    keys = set(registries.keys())
    if not keys or not keys.issubset({"pypi", "pyodide"}):
        raise SkillPreparationError("invalid_preparation", "unexpected registry keys")
    if "pypi" not in registries:
        raise SkillPreparationError("missing_pypi_registry", "mirror mode requires pypi registry")
    parsed: dict[str, str] = {}
    for key in ("pypi", "pyodide"):
        if key in registries:
            url = registries[key]
            if _registry_host(url) is None:
                raise SkillPreparationError("invalid_preparation", f"invalid {key} registry URL")
            parsed[key] = url
    return parsed


def validate_author_lock(author_lock: Any) -> dict[str, str] | None:
    """Validate author package lock matching code_packages.mjs authorLockShape."""
    if author_lock is None:
        return None
    if not isinstance(author_lock, dict) or not 1 <= len(author_lock) <= MAX_AUTHOR_LOCK_ENTRIES:
        raise SkillPreparationError("invalid_preparation", "invalid author_lock bounds")
    keys = list(author_lock.keys())
    if keys != sorted(keys):
        raise SkillPreparationError("invalid_preparation", "author_lock keys must be sorted")
    out: dict[str, str] = {}
    for key, value in author_lock.items():
        if (
            not isinstance(key, str)
            or not 1 <= len(key) <= 512
            or not _PRINTABLE_NO_SPACE_RE.fullmatch(key)
            or not (key.startswith("https://") or "@" in key[1:])
        ):
            raise SkillPreparationError("invalid_preparation", "invalid author_lock key")
        if (
            not isinstance(value, str)
            or not 1 <= len(value) <= 256
            or not _PRINTABLE_NO_SPACE_RE.fullmatch(value)
        ):
            raise SkillPreparationError("invalid_preparation", "invalid author_lock value")
        out[key] = value
    return out


def admit_requirements(
    allowlist: list[tuple[str, str, str | None]] | None,
    requirements: list[str],
) -> None:
    """Pre-check declared requirements against the package allowlist before download."""
    if allowlist is None:
        return
    for req in requirements:
        name, spec = _split_requirement_name_spec(req)
        admitted = any(
            eco == "pypi" and entry_name == name and (entry_spec is None or entry_spec == spec)
            for eco, entry_name, entry_spec in allowlist
        )
        if not admitted:
            raise SkillPreparationError("package_not_allowed", f"pypi:{name}")


def admit_resolved_packages(
    allowlist: list[tuple[str, str, str | None]] | None,
    resolved_packages: list[dict[str, str]],
) -> None:
    """Post-check all resolved direct and transitive wheels against the allowlist by name.

    A version on an entry applies to the declared requirement only, as in the Deno and
    Cargo checks and the documented rule: the resolved version is not compared.
    """
    if allowlist is None:
        return
    allowed_names = {entry_name for eco, entry_name, _ in allowlist if eco == "pypi"}
    for pkg in resolved_packages:
        if pkg["name"] not in allowed_names:
            raise SkillPreparationError("package_not_allowed", f"pypi:{pkg['name']}")


def check_author_lock(
    resolved_packages: list[dict[str, str]],
    author_lock: dict[str, str] | None,
) -> None:
    """Verify every pinned author_lock entry matches a resolved wheel SHA-256."""
    if author_lock is None:
        return
    resolved_map = {
        f"{normalize_package_name(pkg['name'])}@{pkg['version']}": pkg["wheel_sha256"].lower()
        for pkg in resolved_packages
    }
    for key, expected in author_lock.items():
        at = key.rfind("@")
        pinned = f"{normalize_package_name(key[:at])}@{key[at + 1 :]}" if at > 0 else key
        actual = resolved_map.get(pinned)
        if actual is None or actual != expected.lower():
            raise SkillPreparationError("author_lock_mismatch", pinned)


def _decode_utf8_bounded(raw: bytes | str, label: str) -> str:
    if isinstance(raw, str):
        encoded = raw.encode("utf-8")
        if len(encoded) > MAX_FILE_BYTES:
            raise SkillPreparationError("file_too_large", f"{label} exceeds {MAX_FILE_BYTES} bytes")
        if "\x00" in raw:
            raise SkillPreparationError("invalid_source", f"NUL byte in {label}")
        return raw
    if len(raw) > MAX_FILE_BYTES:
        raise SkillPreparationError("file_too_large", f"{label} exceeds {MAX_FILE_BYTES} bytes")
    if b"\x00" in raw:
        raise SkillPreparationError("invalid_source", f"NUL byte in {label}")
    try:
        return raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise SkillPreparationError("invalid_source", f"invalid UTF-8 in {label}") from exc


def parse_requirements_txt(content: str) -> list[str]:
    """Parse Tier 1 requirements.txt lines cleanly, rejecting editable/URL/include flags."""
    requirements: list[str] = []
    for raw_line in content.splitlines():
        line = re.split(r"(?:^|\s)#", raw_line, maxsplit=1)[0].strip()
        if not line:
            continue
        requirements.append(validate_requirement(line))
    return requirements


def parse_pyproject_toml(content: str) -> list[str]:
    """Parse Tier 1 [project.dependencies] from pyproject.toml."""
    try:
        data = tomllib.loads(content)
    except tomllib.TOMLDecodeError as exc:
        raise SkillPreparationError("invalid_pyproject", "malformed pyproject.toml") from exc
    if not isinstance(data, dict):
        raise SkillPreparationError("invalid_pyproject", "pyproject.toml must be a table")
    project = data.get("project")
    if project is None:
        return []
    if not isinstance(project, dict):
        raise SkillPreparationError("invalid_pyproject", "pyproject [project] must be a table")
    deps = project.get("dependencies")
    if deps is None:
        return []
    if not isinstance(deps, list):
        raise SkillPreparationError("invalid_pyproject", "project.dependencies must be a list")
    return [validate_requirement(item) for item in deps]


def parse_pep723_dependencies(content: str) -> list[str]:
    """Parse Tier 2 PEP 723 `# /// script` inline metadata blocks without code execution."""
    requirements: list[str] = []
    for match in _PEP723_RE.finditer(content):
        if match.group("type") != "script":
            continue
        lines: list[str] = []
        for raw_line in match.group("body").splitlines():
            if raw_line.startswith("# "):
                lines.append(raw_line[2:])
            elif raw_line == "#":
                lines.append("")
            else:
                raise SkillPreparationError("invalid_pep723", "malformed PEP 723 comment prefix")
        try:
            data = tomllib.loads("\n".join(lines))
        except tomllib.TOMLDecodeError as exc:
            raise SkillPreparationError("invalid_pep723", "malformed PEP 723 TOML") from exc
        if not isinstance(data, dict):
            raise SkillPreparationError("invalid_pep723", "PEP 723 metadata must be a table")
        deps = data.get("dependencies")
        if deps is None:
            continue
        if not isinstance(deps, list):
            raise SkillPreparationError("invalid_pep723", "PEP 723 dependencies must be a list")
        requirements.extend(validate_requirement(item) for item in deps)
    return requirements


def _extract_literal_specs_from_node(node: ast.AST) -> list[str]:
    if isinstance(node, ast.Constant) and isinstance(node.value, str):
        return [validate_requirement(node.value)]
    if isinstance(node, (ast.List, ast.Tuple)):
        specs: list[str] = []
        for elem in node.elts:
            if not (isinstance(elem, ast.Constant) and isinstance(elem.value, str)):
                raise SkillPreparationError(
                    "invalid_micropip_spec",
                    "micropip.install requires literal string requirements",
                )
            specs.append(validate_requirement(elem.value))
        return specs
    raise SkillPreparationError(
        "invalid_micropip_spec",
        "micropip.install requires literal string or list/tuple requirements",
    )


def extract_ast_imports_and_micropip(content: str, filename: str) -> tuple[list[str], list[str]]:
    """Parse Python source once (bounded AST nodes) returning import roots and micropip specs."""
    try:
        tree = ast.parse(content, filename=filename, type_comments=False)
    except (SyntaxError, RecursionError, ValueError) as exc:
        raise SkillPreparationError("invalid_python_ast", f"failed to parse {filename}") from exc

    node_count = 0
    roots: list[str] = []
    seen_roots: set[str] = set()
    micropip_modules: set[str] = {"micropip"}
    micropip_installs: set[str] = set()
    micropip_specs: list[str] = []

    for node in ast.walk(tree):
        node_count += 1
        if node_count > MAX_AST_NODES_PER_FILE:
            raise SkillPreparationError(
                "ast_node_limit_exceeded",
                f"{filename} exceeds {MAX_AST_NODES_PER_FILE} AST nodes",
            )
        if isinstance(node, ast.Import):
            for alias in node.names:
                root = alias.name.split(".", 1)[0]
                if root == "micropip":
                    micropip_modules.add(alias.asname or root)
                if (
                    root
                    and root not in _SKIP_IMPORTS
                    and _SAFE_IDENT_RE.fullmatch(root)
                    and root not in seen_roots
                ):
                    seen_roots.add(root)
                    roots.append(root)
        elif isinstance(node, ast.ImportFrom):
            if node.level == 0 and node.module:
                root = node.module.split(".", 1)[0]
                if root == "micropip":
                    for alias in node.names:
                        if alias.name == "install":
                            micropip_installs.add(alias.asname or "install")
                if (
                    root
                    and root not in _SKIP_IMPORTS
                    and _SAFE_IDENT_RE.fullmatch(root)
                    and root not in seen_roots
                ):
                    seen_roots.add(root)
                    roots.append(root)

    for node in ast.walk(tree):
        if not isinstance(node, ast.Call):
            continue
        is_install = (
            isinstance(node.func, ast.Attribute)
            and node.func.attr == "install"
            and isinstance(node.func.value, ast.Name)
            and node.func.value.id in micropip_modules
        ) or (
            isinstance(node.func, ast.Name)
            and node.func.id in micropip_installs
        )
        if not is_install:
            continue
        for kw in node.keywords:
            if kw.arg is None:
                raise SkillPreparationError(
                    "invalid_micropip_spec",
                    "micropip.install **kwargs unpacking is forbidden",
                )
            if kw.arg == "index_urls":
                raise SkillPreparationError(
                    "invalid_micropip_spec",
                    "micropip.install index_urls is forbidden; registry policy owns indexes",
                )
        if node.args:
            if len(node.args) != 1:
                raise SkillPreparationError(
                    "invalid_micropip_spec",
                    "micropip.install accepts one requirements argument",
                )
            micropip_specs.extend(_extract_literal_specs_from_node(node.args[0]))
        else:
            req_kw = next((kw.value for kw in node.keywords if kw.arg == "requirements"), None)
            if req_kw is None:
                raise SkillPreparationError(
                    "invalid_micropip_spec",
                    "micropip.install missing literal requirements argument",
                )
            micropip_specs.extend(_extract_literal_specs_from_node(req_kw))

    return roots, micropip_specs


def extract_ast_imports(content: str, filename: str) -> list[str]:
    """Statically parse Python source with bounded AST node count and extract level-0 import roots."""
    roots, _ = extract_ast_imports_and_micropip(content, filename)
    return roots


def _add_unique_requirement(
    requirements: list[str],
    seen_specs: set[str],
    declared_pkgs: set[str],
    spec: str,
    limit_label: str,
    *,
    is_ast_fallback: bool = False,
) -> None:
    key, ver_spec = _split_requirement_name_spec(spec)
    if is_ast_fallback and key in declared_pkgs:
        return
    canon = f"{key}{re.sub(r'[ \t\r\n]+', '', ver_spec or '')}"
    if canon in seen_specs:
        return
    seen_specs.add(canon)
    declared_pkgs.add(key)
    requirements.append(spec)
    if len(requirements) > MAX_REQUIREMENTS:
        raise SkillPreparationError(
            "requirements_limit_exceeded",
            f"{limit_label} exceeds {MAX_REQUIREMENTS} requirements",
        )


def discover_code_requirements(
    source: str,
    *,
    excluded_sys_paths: set[str] | None = None,
) -> list[str]:
    """Discover requirements for a single-script Python Code node (PEP 723, micropip, AST)."""
    text = _decode_utf8_bounded(source, "<code_node>")
    requirements: list[str] = []
    seen_specs: set[str] = set()
    declared_pkgs: set[str] = set()

    for req in parse_pep723_dependencies(text):
        _add_unique_requirement(requirements, seen_specs, declared_pkgs, req, "script")

    roots, micropip_specs = extract_ast_imports_and_micropip(text, "<code_node>")
    for req in micropip_specs:
        _add_unique_requirement(requirements, seen_specs, declared_pkgs, req, "script")

    for root_mod in roots:
        if _is_preinstalled_module(root_mod, excluded_sys_paths):
            continue
        mapped = IMPORT_TO_PYPI_ALIASES.get(root_mod, root_mod)
        req = validate_requirement(mapped)
        if normalize_package_name(root_mod) in declared_pkgs:
            continue
        _add_unique_requirement(
            requirements,
            seen_specs,
            declared_pkgs,
            req,
            "script",
            is_ast_fallback=True,
        )

    return requirements


def _collect_local_script_stems(file_paths: list[str]) -> set[str]:
    stems: set[str] = set()
    for path in file_paths:
        if not path.startswith("scripts/"):
            continue
        sub = path[len("scripts/"):]
        parts = sub.split("/")
        if len(parts) == 1 and parts[0].endswith(".py"):
            stem = parts[0][:-3]
            if stem and stem != "__init__":
                stems.add(stem)
        elif len(parts) >= 2 and parts[1] == "__init__.py":
            stems.add(parts[0])
    return stems


def _is_preinstalled_module(module_name: str, excluded_paths: set[str] | None = None) -> bool:
    if module_name in sys.stdlib_module_names or module_name in sys.builtin_module_names:
        return True
    excluded = excluded_paths or set()
    search_path = [
        entry
        for entry in sys.path
        if entry and os.path.abspath(entry) not in excluded
    ]
    return importlib.machinery.PathFinder.find_spec(module_name, search_path) is not None


def discover_skill_requirements_from_files(
    files: dict[str, bytes | str],
    script_path: str | None = None,
    *,
    excluded_sys_paths: set[str] | None = None,
) -> list[str]:
    """Run 3-tier static dependency discovery across normalized skill manifest files."""
    if len(files) > MAX_SKILL_FILES:
        raise SkillPreparationError("too_many_skill_files", "skill manifest exceeds file limit")

    normalized_files: dict[str, bytes | str] = {}
    for raw_path, raw_content in files.items():
        clean_path = validate_rel_path(raw_path)
        if clean_path in normalized_files:
            raise SkillPreparationError("duplicate_skill_file", f"duplicate path {clean_path}")
        normalized_files[clean_path] = raw_content

    if script_path is not None:
        script_path = validate_rel_path(script_path)

    requirements: list[str] = []
    seen_specs: set[str] = set()
    declared_pkgs: set[str] = set()

    def add_req(spec: str, *, is_ast_fallback: bool = False) -> None:
        _add_unique_requirement(
            requirements,
            seen_specs,
            declared_pkgs,
            spec,
            "skill",
            is_ast_fallback=is_ast_fallback,
        )

    # Tier 1: requirements.txt and pyproject.toml
    if "requirements.txt" in normalized_files:
        req_text = _decode_utf8_bounded(normalized_files["requirements.txt"], "requirements.txt")
        for req in parse_requirements_txt(req_text):
            add_req(req)

    if "pyproject.toml" in normalized_files:
        pyproj_text = _decode_utf8_bounded(normalized_files["pyproject.toml"], "pyproject.toml")
        for req in parse_pyproject_toml(pyproj_text):
            add_req(req)

    # Collect scripts/*.py in deterministic order (target script first if specified)
    script_paths = sorted(
        path
        for path in normalized_files
        if path.startswith("scripts/") and path.endswith(".py")
    )
    if script_path and script_path in script_paths:
        script_paths = [script_path] + [p for p in script_paths if p != script_path]

    decoded_scripts: list[tuple[str, str]] = []
    for path in script_paths:
        decoded_scripts.append((path, _decode_utf8_bounded(normalized_files[path], path)))

    # Tier 2: PEP 723 inline script metadata
    for _, text in decoded_scripts:
        for req in parse_pep723_dependencies(text):
            add_req(req)

    # Tier 3: Bounded static AST micropip.install specs + import scraping + alias mapping
    local_stems = _collect_local_script_stems(list(normalized_files.keys()))
    parsed_scripts = [
        (path, *extract_ast_imports_and_micropip(text, path))
        for path, text in decoded_scripts
    ]
    for _, _, micropip_specs in parsed_scripts:
        for req in micropip_specs:
            add_req(req)
    for _, roots, _ in parsed_scripts:
        for root_mod in roots:
            if root_mod in local_stems:
                continue
            if _is_preinstalled_module(root_mod, excluded_sys_paths):
                continue
            mapped = IMPORT_TO_PYPI_ALIASES.get(root_mod, root_mod)
            req = validate_requirement(mapped)
            # Also avoid duplicating if unaliased or aliased name is already declared by Tier 1/2
            if normalize_package_name(root_mod) in declared_pkgs:
                continue
            add_req(req, is_ast_fallback=True)

    return requirements


def read_skill_directory_files(skill_dir: Path) -> dict[str, bytes]:
    """Safely read bounded skill manifest files (no symlinks) for CLI/test invocation."""
    if not skill_dir.is_dir() or skill_dir.is_symlink():
        raise SkillPreparationError("invalid_skill_dir", "skill directory invalid")

    collected: dict[str, bytes] = {}
    root_real = skill_dir.resolve()
    for current_root, dirs, filenames in os.walk(skill_dir, followlinks=False):
        dirs.sort()
        filenames.sort()
        cur_path = Path(current_root)
        for dirname in list(dirs):
            candidate_dir = cur_path / dirname
            if candidate_dir.is_symlink():
                raise SkillPreparationError("invalid_skill_dir", "symlink directory not allowed")
        for filename in filenames:
            candidate = cur_path / filename
            if candidate.is_symlink():
                raise SkillPreparationError("invalid_skill_dir", "symlink file not allowed")
            st = candidate.lstat()
            if not stat.S_ISREG(st.st_mode):
                raise SkillPreparationError("invalid_skill_dir", "non-regular file not allowed")
            rel = validate_rel_path(candidate.relative_to(skill_dir).as_posix())
            if not (
                rel in ("requirements.txt", "pyproject.toml")
                or (rel.startswith("scripts/") and rel.endswith(".py"))
            ):
                continue
            if candidate.resolve().parent != root_real and root_real not in candidate.resolve().parents:
                raise SkillPreparationError("invalid_skill_dir", "path escapes skill directory")
            if st.st_size > MAX_FILE_BYTES:
                raise SkillPreparationError("file_too_large", f"{rel} exceeds {MAX_FILE_BYTES} bytes")
            collected[rel] = candidate.read_bytes()
            if len(collected) > MAX_SKILL_FILES:
                raise SkillPreparationError("too_many_skill_files", "skill exceeds file limit")
    return collected


def discover_skill_requirements_from_dir(
    skill_dir: Path,
    script_path: str | None = None,
) -> list[str]:
    """Run 3-tier static dependency discovery on a skill directory."""
    files = read_skill_directory_files(skill_dir)
    excluded = {
        os.path.abspath(str(skill_dir)),
        os.path.abspath(str(skill_dir / "scripts")),
    }
    return discover_skill_requirements_from_files(
        files,
        script_path=script_path,
        excluded_sys_paths=excluded,
    )


def _sha256_file(path: Path) -> tuple[int, str]:
    hasher = hashlib.sha256()
    total = 0
    with path.open("rb") as handle:
        while True:
            chunk = handle.read(65536)
            if not chunk:
                break
            total += len(chunk)
            hasher.update(chunk)
    return total, hasher.hexdigest()


def compute_wheels_bundle_digest(requirements: list[str], files: list[dict[str, Any]]) -> str:
    """Compute canonical dependency_bundle_sha256 for unpacked wheels manifest."""
    payload = {
        "files": files,
        "requirements": requirements,
        "revision": 1,
        "runtime": SKILL_WHEELS_RUNTIME,
    }
    encoded = json.dumps(payload, separators=(",", ":"), sort_keys=True, ensure_ascii=False).encode("utf-8")
    return hashlib.sha256(encoded).hexdigest()


def write_wheels_bundle_manifest(
    wheels_dir: Path,
    requirements: list[str],
    *,
    target_platform: dict[str, str] | None = None,
    resolved_packages: list[dict[str, str]] | None = None,
) -> dict[str, Any]:
    """Walk unpacked wheels_dir, enforce bounds, hash every file, and write bundle.json."""
    if not wheels_dir.is_dir() or wheels_dir.is_symlink():
        raise SkillPreparationError("invalid_wheels_dir", "wheels directory invalid")

    clean_reqs = [validate_requirement(req) for req in requirements]
    if len(clean_reqs) > MAX_REQUIREMENTS:
        raise SkillPreparationError("requirements_limit_exceeded", "too many requirements")

    entries: list[dict[str, Any]] = []
    total_bytes = 0
    for current_root, dirs, filenames in os.walk(wheels_dir, followlinks=False):
        dirs.sort()
        filenames.sort()
        cur_path = Path(current_root)
        for dirname in dirs:
            if (cur_path / dirname).is_symlink():
                raise SkillPreparationError("invalid_wheels_dir", "symlink directory in wheels")
        for filename in filenames:
            candidate = cur_path / filename
            if candidate.is_symlink():
                raise SkillPreparationError("invalid_wheels_dir", "symlink file in wheels")
            st = candidate.lstat()
            if not stat.S_ISREG(st.st_mode):
                raise SkillPreparationError("invalid_wheels_dir", "non-regular file in wheels")
            rel = validate_rel_path(candidate.relative_to(wheels_dir).as_posix())
            if rel == BUNDLE_JSON_NAME:
                continue
            size, digest = _sha256_file(candidate)
            total_bytes += size
            if len(entries) >= MAX_BUNDLE_FILES:
                raise SkillPreparationError("bundle_file_limit_exceeded", "too many files in wheels bundle")
            if total_bytes > MAX_BUNDLE_UNPACKED_BYTES:
                raise SkillPreparationError("bundle_size_limit_exceeded", "wheels bundle exceeds 256 MiB")
            entries.append({"bytes": size, "path": rel, "sha256": digest})

    entries.sort(key=lambda item: item["path"])
    bundle_sha = compute_wheels_bundle_digest(clean_reqs, entries)
    manifest: dict[str, Any] = {
        "dependency_bundle_sha256": bundle_sha,
        "files": entries,
        "requirements": clean_reqs,
        "revision": 1,
        "runtime": SKILL_WHEELS_RUNTIME,
    }
    if target_platform is not None:
        manifest["platform"] = _validate_bundle_platform(target_platform)
    if resolved_packages is not None:
        manifest["resolved_packages"] = _validate_resolved_packages(resolved_packages)
    manifest_bytes = (
        json.dumps(manifest, separators=(",", ":"), sort_keys=True, ensure_ascii=True)
        + "\n"
    ).encode("utf-8")
    if len(manifest_bytes) > MAX_BUNDLE_JSON_BYTES:
        raise SkillPreparationError("bundle_json_too_large", "bundle.json exceeds limit")

    bundle_path = wheels_dir / BUNDLE_JSON_NAME
    tmp_path = wheels_dir / f".{BUNDLE_JSON_NAME}.tmp"
    with tmp_path.open("wb") as handle:
        handle.write(manifest_bytes)
        handle.flush()
        os.fsync(handle.fileno())
    os.replace(tmp_path, bundle_path)
    os.chmod(bundle_path, 0o644)
    return manifest


def verify_wheels_dir(wheels_dir: Path, expected_digest: str) -> dict[str, Any]:
    """Fail-closed verification of bundle.json, file bounds, symlinks, unexpected files, and SHA-256."""
    if not isinstance(expected_digest, str) or not _HEX64_RE.fullmatch(expected_digest):
        raise SkillPreparationError("invalid_digest", "expected digest must be 64 hex chars")
    if not wheels_dir.is_dir() or wheels_dir.is_symlink():
        raise SkillPreparationError("invalid_wheels_dir", "wheels directory missing or symlink")

    bundle_path = wheels_dir / BUNDLE_JSON_NAME
    if bundle_path.is_symlink() or not bundle_path.exists():
        raise SkillPreparationError("missing_bundle_json", "bundle.json missing or symlink")
    bundle_stat = bundle_path.lstat()
    if not stat.S_ISREG(bundle_stat.st_mode) or bundle_stat.st_size > MAX_BUNDLE_JSON_BYTES:
        raise SkillPreparationError("invalid_bundle_json", "bundle.json invalid or oversized")

    try:
        manifest = json.loads(bundle_path.read_bytes().decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise SkillPreparationError("invalid_bundle_json", "malformed bundle.json") from exc

    required_keys = {"dependency_bundle_sha256", "files", "requirements", "revision", "runtime"}
    allowed_keys = required_keys | {"platform", "resolved_packages"}
    if (
        not isinstance(manifest, dict)
        or not required_keys.issubset(manifest.keys())
        or not set(manifest.keys()).issubset(allowed_keys)
    ):
        raise SkillPreparationError("invalid_bundle_json", "unexpected keys in bundle.json")
    if "platform" in manifest:
        _validate_bundle_platform(manifest["platform"])
    if "resolved_packages" in manifest:
        _validate_resolved_packages(manifest["resolved_packages"])
    if manifest["revision"] != 1 or manifest["runtime"] != SKILL_WHEELS_RUNTIME:
        raise SkillPreparationError("invalid_bundle_json", "invalid bundle revision/runtime")

    reqs = manifest["requirements"]
    if not isinstance(reqs, list) or len(reqs) > MAX_REQUIREMENTS:
        raise SkillPreparationError("invalid_bundle_json", "invalid requirements list")
    validated_reqs = [validate_requirement(req) for req in reqs]
    if validated_reqs != reqs:
        raise SkillPreparationError("invalid_bundle_json", "unnormalized requirements in bundle.json")

    files = manifest["files"]
    if not isinstance(files, list) or len(files) > MAX_BUNDLE_FILES:
        raise SkillPreparationError("invalid_bundle_json", "invalid files list")

    expected_map: dict[str, tuple[int, str]] = {}
    total_declared = 0
    prev_path = ""
    for entry in files:
        if not isinstance(entry, dict) or set(entry.keys()) != {"bytes", "path", "sha256"}:
            raise SkillPreparationError("invalid_bundle_json", "invalid file entry shape")
        rel = validate_rel_path(entry["path"])
        if rel == BUNDLE_JSON_NAME or rel <= prev_path:
            raise SkillPreparationError("invalid_bundle_json", "unsorted or duplicate file entry")
        prev_path = rel
        size = entry["bytes"]
        sha = entry["sha256"]
        if (
            not isinstance(size, int)
            or isinstance(size, bool)
            or size < 0
            or not isinstance(sha, str)
            or not _HEX64_RE.fullmatch(sha)
        ):
            raise SkillPreparationError("invalid_bundle_json", "invalid file size or sha256")
        total_declared += size
        if total_declared > MAX_BUNDLE_UNPACKED_BYTES:
            raise SkillPreparationError("bundle_size_limit_exceeded", "declared bundle exceeds 256 MiB")
        expected_map[rel] = (size, sha)

    computed_digest = compute_wheels_bundle_digest(reqs, files)
    if manifest["dependency_bundle_sha256"] != expected_digest or computed_digest != expected_digest:
        raise SkillPreparationError("digest_mismatch", "bundle digest mismatch")

    seen_files: set[str] = set()
    for current_root, dirs, filenames in os.walk(wheels_dir, followlinks=False):
        dirs.sort()
        filenames.sort()
        cur_path = Path(current_root)
        for dirname in dirs:
            if (cur_path / dirname).is_symlink():
                raise SkillPreparationError("invalid_wheels_dir", "symlink directory detected")
        for filename in filenames:
            candidate = cur_path / filename
            if candidate.is_symlink():
                raise SkillPreparationError("invalid_wheels_dir", "symlink file detected")
            st = candidate.lstat()
            if not stat.S_ISREG(st.st_mode):
                raise SkillPreparationError("invalid_wheels_dir", "non-regular file detected")
            rel = validate_rel_path(candidate.relative_to(wheels_dir).as_posix())
            if rel == BUNDLE_JSON_NAME:
                continue
            if rel not in expected_map:
                raise SkillPreparationError("unexpected_file", f"unexpected file {rel} in wheels dir")
            exp_size, exp_sha = expected_map[rel]
            actual_size, actual_sha = _sha256_file(candidate)
            if actual_size != exp_size or actual_sha != exp_sha:
                raise SkillPreparationError("tampered_file", f"file checksum mismatch for {rel}")
            seen_files.add(rel)

    if len(seen_files) != len(expected_map):
        raise SkillPreparationError("missing_file", "missing declared file in wheels dir")
    return manifest


def _canonical_pep440_version(version: str) -> str:
    try:
        from packaging.version import InvalidVersion, Version
    except ImportError:
        return version.replace("-", "_").lower()
    try:
        return str(Version(version))
    except InvalidVersion as exc:
        raise SkillPreparationError("invalid_wheel", f"invalid wheel version {version}") from exc


def _validate_wheel_zip_members(zf: zipfile.ZipFile) -> list[str]:
    """Validate ZIP central directory bounds, symlinks, paths, and duplicates before unpack."""
    infos = zf.infolist()
    if len(infos) > MAX_BUNDLE_FILES:
        raise SkillPreparationError("bundle_file_limit_exceeded", "wheel has too many entries")
    total_uncompressed = 0
    seen_members: set[str] = set()
    meta_names: list[str] = []
    for info in infos:
        member = info.filename
        if (
            not member
            or "\x00" in member
            or "\\" in member
            or member.startswith("/")
            or re.match(r"^[A-Za-z]:", member) is not None
        ):
            raise SkillPreparationError("invalid_wheel", "unsafe member path in wheel")
        mode = info.external_attr >> 16
        if stat.S_IFMT(mode) not in (0, stat.S_IFREG, stat.S_IFDIR):
            raise SkillPreparationError("invalid_wheel", "unsupported entry type in wheel")
        is_dir = member.endswith("/")
        trimmed = member.rstrip("/")
        if not trimmed:
            continue
        parts = trimmed.split("/")
        if any(part in ("", ".", "..") for part in parts):
            raise SkillPreparationError("invalid_wheel", "path traversal entry in wheel")
        canonical = PurePosixPath(*parts).as_posix().lower()
        if not is_dir:
            if canonical in seen_members:
                raise SkillPreparationError("invalid_wheel", "duplicate member path in wheel")
            seen_members.add(canonical)
        total_uncompressed += info.file_size
        if info.file_size < 0 or total_uncompressed > MAX_BUNDLE_UNPACKED_BYTES:
            raise SkillPreparationError("bundle_size_limit_exceeded", "wheel uncompressed size exceeded")
        if not is_dir and len(parts) == 2 and parts[0].endswith(".dist-info") and parts[1] == "METADATA":
            meta_names.append(member)
    return meta_names


def _extract_wheel_identity(wheel_path: Path) -> tuple[str, str, str]:
    """Extract normalized (name, version, wheel_sha256) and strictly validate wheel ZIP/METADATA."""
    match = _WHEEL_FILENAME_RE.fullmatch(wheel_path.name)
    if not match:
        raise SkillPreparationError("invalid_wheel", f"unexpected wheel filename {wheel_path.name}")
    fname_name = normalize_package_name(match.group("name"))
    fname_ver = match.group("version")
    size, wheel_sha = _sha256_file(wheel_path)
    if size > MAX_BUNDLE_UNPACKED_BYTES:
        raise SkillPreparationError("bundle_size_limit_exceeded", "wheel exceeds 256 MiB")
    try:
        with zipfile.ZipFile(wheel_path, "r") as zf:
            meta_names = _validate_wheel_zip_members(zf)
            if len(meta_names) != 1:
                raise SkillPreparationError("invalid_wheel", "wheel must contain exactly one dist-info/METADATA")
            with zf.open(meta_names[0], "r") as handle:
                raw_meta = handle.read(MAX_WHEEL_METADATA_BYTES + 1)
            if len(raw_meta) > MAX_WHEEL_METADATA_BYTES:
                raise SkillPreparationError("invalid_wheel", "wheel METADATA exceeds 64 KiB")
            try:
                meta_text = raw_meta.decode("utf-8")
            except UnicodeDecodeError as exc:
                raise SkillPreparationError("invalid_wheel", "wheel METADATA is not valid UTF-8") from exc
            meta_name: str | None = None
            meta_ver: str | None = None
            for line in meta_text.splitlines():
                if not line:
                    break
                if line.startswith("Name:") and meta_name is None:
                    meta_name = normalize_package_name(line[5:].strip())
                elif line.startswith("Version:") and meta_ver is None:
                    meta_ver = line[8:].strip()
            if not meta_name or not meta_ver:
                raise SkillPreparationError("invalid_wheel", "wheel METADATA missing Name or Version")
            if meta_name != fname_name:
                raise SkillPreparationError("invalid_wheel", "wheel METADATA name mismatch")
            if _canonical_pep440_version(meta_ver) != _canonical_pep440_version(fname_ver):
                raise SkillPreparationError("invalid_wheel", "wheel METADATA version mismatch")
    except zipfile.BadZipFile as exc:
        raise SkillPreparationError("invalid_wheel", f"corrupt wheel {wheel_path.name}") from exc
    return fname_name, fname_ver, wheel_sha


_ALLOWED_WHEEL_MEDIA_TYPES = frozenset(
    {
        "application/octet-stream",
        "application/zip",
        "application/x-wheel+zip",
        "binary/octet-stream",
        "application/python-wheel",
        "application/x-python-wheel",
    }
)
_INDEX_HTML_MEDIA_TYPES = frozenset({"text/html", "application/vnd.pypi.simple.v1+html"})
_INDEX_JSON_MEDIA_TYPES = frozenset({"application/vnd.pypi.simple.v1+json"})
_HTML_URL_ATTRS = frozenset({"href", "src", "action", "formaction", "poster", "data"})


class _SafeIndexHTMLParser(html.parser.HTMLParser):
    """Parse PyPI Simple HTML, reject unsafe tags/URLs, and rewrite every link locally."""

    def __init__(self, proxy: _MirrorProxy, current_url: str) -> None:
        super().__init__(convert_charrefs=True)
        self._proxy = proxy
        self._current_url = current_url
        self._base_url = current_url
        self.parts: list[str] = []
        self.error_status: int | None = None

    def _fail(self, status: int = 403) -> None:
        self._proxy.blocked_redirect = True
        if self.error_status is None:
            self.error_status = status

    def _handle_tag(self, tag: str, attrs: list[tuple[str, str | None]], *, self_closing: bool) -> None:
        tag_l = tag.lower()
        if tag_l == "script":
            self._fail(403)
            return
        if tag_l == "meta":
            for k, v in attrs:
                if k.lower() == "http-equiv" and (v or "").strip().lower() == "refresh":
                    self._fail(403)
                    return
        out_attrs: list[str] = []
        for raw_name, raw_val in attrs:
            name_l = raw_name.lower()
            if raw_val is None:
                out_attrs.append(raw_name)
                continue
            if name_l in _HTML_URL_ATTRS:
                if tag_l == "base" and name_l == "href":
                    rewritten = self._proxy._rewrite_index_url(self._current_url, raw_val)
                    if rewritten is None:
                        self._fail(403)
                        return
                    self._base_url = urllib.parse.urljoin(self._current_url, raw_val)
                    out_attrs.append(f'{raw_name}="{html.escape(rewritten, quote=True)}"')
                else:
                    rewritten = self._proxy._rewrite_index_url(self._base_url, raw_val)
                    if rewritten is None:
                        self._fail(403)
                        return
                    out_attrs.append(f'{raw_name}="{html.escape(rewritten, quote=True)}"')
            else:
                out_attrs.append(f'{raw_name}="{html.escape(raw_val, quote=True)}"')
        attr_str = (" " + " ".join(out_attrs)) if out_attrs else ""
        suffix = " />" if self_closing else ">"
        self.parts.append(f"<{tag}{attr_str}{suffix}")

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        self._handle_tag(tag, attrs, self_closing=False)

    def handle_startendtag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        self._handle_tag(tag, attrs, self_closing=True)

    def handle_endtag(self, tag: str) -> None:
        self.parts.append(f"</{tag}>")

    def handle_data(self, data: str) -> None:
        self.parts.append(html.escape(data, quote=False))


class _MirrorProxy:
    """Loopback HTTPS-only forwarder that blocks off-host and path-escaping redirects/links."""

    def __init__(
        self,
        index_url: str,
        *,
        timeout_seconds: int = 60,
        connection_factory: Any | None = None,
    ) -> None:
        parsed = urllib.parse.urlsplit(index_url)
        if (
            parsed.scheme != "https"
            or not parsed.hostname
            or parsed.port not in (None, 443)
            or parsed.username is not None
            or parsed.password is not None
            or "@" in parsed.netloc
            or parsed.query
            or parsed.fragment
        ):
            raise SkillPreparationError("invalid_preparation", "invalid pypi mirror URL")
        self.allowed_host = parsed.hostname.lower()
        prefix = parsed.path if parsed.path.endswith("/") else parsed.path + "/"
        if self._validate_path(prefix, prefix) is None:
            raise SkillPreparationError("invalid_preparation", "invalid pypi mirror path")
        self.allowed_prefix = prefix
        self.timeout_seconds = max(1, timeout_seconds)
        self.connection_factory = connection_factory
        self.blocked_redirect = False
        self._server: http.server.ThreadingHTTPServer | None = None
        self._thread: threading.Thread | None = None
        self.port = 0

    @property
    def local_index_url(self) -> str:
        return f"http://127.0.0.1:{self.port}{self.allowed_prefix}"

    @staticmethod
    def _validate_path(raw_path: str, allowed_prefix: str) -> str | None:
        if not raw_path or not raw_path.startswith("/") or not raw_path.startswith(allowed_prefix):
            return None
        lower_raw = raw_path.lower()
        if (
            "\\" in raw_path
            or "\x00" in raw_path
            or "\r" in raw_path
            or "\n" in raw_path
            or "%2f" in lower_raw
            or "%5c" in lower_raw
            or "%00" in lower_raw
        ):
            return None
        cur = raw_path
        for _ in range(4):
            nxt = urllib.parse.unquote(cur)
            if nxt == cur:
                break
            cur = nxt
        else:
            if urllib.parse.unquote(cur) != cur:
                return None
        if (
            "\\" in cur
            or "\x00" in cur
            or "\r" in cur
            or "\n" in cur
            or not cur.startswith(allowed_prefix)
            or any(seg in (".", "..") for seg in cur.split("/"))
        ):
            return None
        return raw_path

    def _open_conn(self, host: str) -> http.client.HTTPSConnection:
        if self.connection_factory is not None:
            return self.connection_factory(host, 443, self.timeout_seconds)
        return http.client.HTTPSConnection(
            host,
            443,
            timeout=self.timeout_seconds,
            context=ssl.create_default_context(),
        )

    @staticmethod
    def _clean_suffix(value: str) -> bool:
        return not any(ord(ch) < 0x20 or ord(ch) == 0x7f or ch == "\\" for ch in value)

    def _parse_allowed_parts(self, raw_url: str) -> tuple[str, str, str] | None:
        if not raw_url or any(ord(ch) < 0x20 or ord(ch) == 0x7f or ch == "\\" for ch in raw_url):
            return None
        parts = urllib.parse.urlsplit(raw_url)
        if (
            parts.scheme != "https"
            or (parts.hostname or "").lower() != self.allowed_host
            or parts.port not in (None, 443)
            or parts.username is not None
            or parts.password is not None
            or "@" in parts.netloc
        ):
            return None
        valid_path = self._validate_path(parts.path, self.allowed_prefix)
        if valid_path is None or not self._clean_suffix(parts.query) or not self._clean_suffix(parts.fragment):
            return None
        return valid_path, parts.query, parts.fragment

    def _is_allowed_target(self, raw_url: str) -> str | None:
        parsed = self._parse_allowed_parts(raw_url)
        if parsed is None:
            return None
        path, query, _fragment = parsed
        return path + (f"?{query}" if query else "")

    def _rewrite_index_url(self, base_url: str, raw_href: str) -> str | None:
        stripped = raw_href.strip()
        if not stripped or any(ord(ch) < 0x20 or ord(ch) == 0x7f or ch == "\\" for ch in stripped):
            return None
        resolved = urllib.parse.urljoin(base_url, stripped)
        parsed = self._parse_allowed_parts(resolved)
        if parsed is None:
            return None
        path, query, fragment = parsed
        out = f"http://127.0.0.1:{self.port}{path}"
        if query:
            out += f"?{query}"
        if fragment:
            out += f"#{fragment}"
        return out

    def _rewrite_json_index(self, body: bytes, current_url: str) -> tuple[int, bytes]:
        try:
            doc = json.loads(body.decode("utf-8"), object_pairs_hook=_no_dup_object_pairs_hook)
        except (UnicodeDecodeError, json.JSONDecodeError, SkillPreparationError):
            self.blocked_redirect = True
            return 502, b""
        if not isinstance(doc, dict):
            self.blocked_redirect = True
            return 502, b""
        files = doc.get("files")
        if files is not None:
            if not isinstance(files, list):
                self.blocked_redirect = True
                return 502, b""
            for entry in files:
                if not isinstance(entry, dict):
                    self.blocked_redirect = True
                    return 502, b""
                for field in ("url", "provenance"):
                    if field in entry and entry[field] is not None:
                        if not isinstance(entry[field], str):
                            self.blocked_redirect = True
                            return 403, b""
                        rewritten = self._rewrite_index_url(current_url, entry[field])
                        if rewritten is None:
                            self.blocked_redirect = True
                            return 403, b""
                        entry[field] = rewritten
        return 200, json.dumps(doc, separators=(",", ":"), ensure_ascii=True).encode("utf-8")

    def _rewrite_html_index(self, body: bytes, current_url: str) -> tuple[int, bytes]:
        try:
            text = body.decode("utf-8")
        except UnicodeDecodeError:
            self.blocked_redirect = True
            return 502, b""
        parser = _SafeIndexHTMLParser(self, current_url)
        try:
            parser.feed(text)
            parser.close()
        except Exception:
            self.blocked_redirect = True
            return 502, b""
        if parser.error_status is not None:
            return parser.error_status, b""
        return 200, "".join(parser.parts).encode("utf-8")

    def __enter__(self) -> _MirrorProxy:
        proxy = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
                del format, args

            def _send_empty(self, status: int) -> None:
                self.send_response(status)
                self.send_header("Content-Length", "0")
                self.send_header("Connection", "close")
                self.end_headers()

            def _forward(self, method: str) -> None:
                if not self.path.startswith("/") or "#" in self.path:
                    proxy.blocked_redirect = True
                    self._send_empty(403)
                    return
                req_parts = urllib.parse.urlsplit(self.path)
                if (
                    req_parts.scheme
                    or req_parts.netloc
                    or proxy._validate_path(req_parts.path, proxy.allowed_prefix) is None
                    or not proxy._clean_suffix(req_parts.query)
                ):
                    proxy.blocked_redirect = True
                    self._send_empty(403)
                    return
                current_url = f"https://{proxy.allowed_host}{self.path}"
                for _ in range(MAX_MIRROR_REDIRECTS + 1):
                    target_path = proxy._is_allowed_target(current_url)
                    if target_path is None:
                        proxy.blocked_redirect = True
                        self._send_empty(403)
                        return
                    conn = proxy._open_conn(proxy.allowed_host)
                    try:
                        headers = {
                            "Host": proxy.allowed_host,
                            "Connection": "close",
                            "Accept-Encoding": "identity",
                        }
                        accept = self.headers.get("Accept")
                        if accept:
                            headers["Accept"] = accept
                        conn.request(method, target_path, headers=headers)
                        resp = conn.getresponse()
                        if resp.status in (301, 302, 303, 307, 308):
                            location = resp.getheader("Location")
                            resp.read(1024)
                            if not location:
                                proxy.blocked_redirect = True
                                self._send_empty(403)
                                return
                            next_url = urllib.parse.urljoin(current_url, location)
                            if proxy._is_allowed_target(next_url) is None:
                                proxy.blocked_redirect = True
                                self._send_empty(403)
                                return
                            current_url = next_url
                            continue
                        content_encoding = (resp.getheader("Content-Encoding") or "").strip().lower()
                        if content_encoding not in ("", "identity"):
                            proxy.blocked_redirect = True
                            self._send_empty(502)
                            return
                        if resp.status == 404:
                            self._send_empty(404)
                            return
                        content_type = resp.getheader("Content-Type", "")
                        media_type = content_type.split(";", 1)[0].strip().lower()
                        is_json_index = media_type in _INDEX_JSON_MEDIA_TYPES
                        is_html_index = media_type in _INDEX_HTML_MEDIA_TYPES
                        if is_json_index or is_html_index:
                            if method == "HEAD":
                                self.send_response(resp.status)
                                self.send_header("Content-Type", media_type)
                                self.send_header("Content-Length", "0")
                                self.send_header("Connection", "close")
                                self.end_headers()
                                return
                            body = resp.read(MAX_MIRROR_INDEX_BYTES + 1)
                            if len(body) > MAX_MIRROR_INDEX_BYTES:
                                self._send_empty(502)
                                return
                            if is_json_index:
                                status, rewritten = proxy._rewrite_json_index(body, current_url)
                                out_ct = "application/vnd.pypi.simple.v1+json"
                            else:
                                status, rewritten = proxy._rewrite_html_index(body, current_url)
                                out_ct = "text/html; charset=utf-8"
                            if status != 200:
                                self._send_empty(status)
                                return
                            self.send_response(resp.status)
                            self.send_header("Content-Type", out_ct)
                            self.send_header("Content-Length", str(len(rewritten)))
                            self.send_header("Connection", "close")
                            self.end_headers()
                            self.wfile.write(rewritten)
                            return
                        req_path_only = urllib.parse.urlsplit(current_url).path
                        if not req_path_only.endswith(".whl") or media_type not in _ALLOWED_WHEEL_MEDIA_TYPES:
                            proxy.blocked_redirect = True
                            self._send_empty(502)
                            return
                        self.send_response(resp.status)
                        self.send_header("Content-Type", media_type)
                        cl = resp.getheader("Content-Length")
                        if cl is not None and cl.isdigit():
                            self.send_header("Content-Length", cl)
                        self.send_header("Connection", "close")
                        self.end_headers()
                        if method == "HEAD":
                            return
                        total = 0
                        while True:
                            chunk = resp.read(65536)
                            if not chunk:
                                break
                            total += len(chunk)
                            if total > MAX_BUNDLE_UNPACKED_BYTES:
                                return
                            self.wfile.write(chunk)
                        return
                    finally:
                        conn.close()
                proxy.blocked_redirect = True
                self._send_empty(403)

            def do_GET(self) -> None:  # noqa: N802
                self._forward("GET")

            def do_HEAD(self) -> None:  # noqa: N802
                self._forward("HEAD")

        self._server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.port = self._server.server_address[1]
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
        self._thread.start()
        return self

    def __exit__(self, *args: Any) -> None:
        del args
        if self._server is not None:
            self._server.shutdown()
            self._server.server_close()
            self._server = None
        if self._thread is not None:
            self._thread.join(timeout=2.0)
            self._thread = None


def _run_pip(cmd: list[str], scratch_dir: str, timeout_seconds: int, error_code: str) -> None:
    env = {
        "PATH": os.environ.get("PATH", "/usr/local/bin:/usr/bin:/bin"),
        "HOME": scratch_dir,
        "TMPDIR": scratch_dir,
        "PIP_DISABLE_PIP_VERSION_CHECK": "1",
        "PYTHONDONTWRITEBYTECODE": "1",
    }
    try:
        proc = subprocess.run(
            cmd,
            env=env,
            capture_output=True,
            text=True,
            timeout=timeout_seconds,
            check=False,
        )
    except subprocess.TimeoutExpired as exc:
        raise SkillPreparationError("deadline_exceeded", "pip timed out") from exc
    if proc.returncode != 0:
        raise SkillPreparationError(error_code, f"pip exited with status {proc.returncode}")


def install_wheels(
    requirements: list[str],
    wheels_dir: Path,
    *,
    python_bin: str = sys.executable,
    pip_runner: Any | None = None,
    timeout_seconds: int = 120,
    allowlist: list[tuple[str, str, str | None]] | None = None,
    registries: dict[str, str] | None = None,
    author_lock: dict[str, str] | None = None,
    target_platform: dict[str, str] | None = None,
) -> dict[str, Any]:
    """Two-step verified install: download -> allowlist, zip bounds & author_lock -> offline install."""
    clean_reqs = [validate_requirement(req) for req in requirements]
    if len(clean_reqs) > MAX_REQUIREMENTS:
        raise SkillPreparationError("requirements_limit_exceeded", "too many requirements")
    admit_requirements(allowlist, clean_reqs)

    parsed_registries = parse_python_registries(registries) if registries is not None else None
    pypi_url = parsed_registries["pypi"] if parsed_registries is not None else None
    effective_platform = target_platform if target_platform is not None else detect_runtime_platform()
    resolved_packages: list[dict[str, str]] = []

    wheels_dir.mkdir(parents=True, exist_ok=True)
    if clean_reqs:
        with tempfile.TemporaryDirectory(prefix="elitea-pip-") as scratch_dir:
            dl_dir = Path(scratch_dir) / "downloads"
            dl_dir.mkdir(mode=0o700)
            base_dl_cmd = [
                python_bin,
                "-m",
                "pip",
                "download",
                "--isolated",
                "--only-binary=:all:",
                "--no-cache-dir",
                "--disable-pip-version-check",
                "--no-input",
                "--dest",
                str(dl_dir),
            ]
            if pip_runner is not None:
                dl_cmd = [*base_dl_cmd]
                if pypi_url is not None:
                    dl_cmd.extend(["--index-url", pypi_url])
                dl_cmd.extend(clean_reqs)
                pip_runner(dl_cmd, dl_dir)
            elif pypi_url is not None:
                with _MirrorProxy(pypi_url, timeout_seconds=timeout_seconds) as proxy:
                    dl_cmd = [
                        *base_dl_cmd,
                        "--index-url",
                        proxy.local_index_url,
                        "--trusted-host",
                        "127.0.0.1",
                        *clean_reqs,
                    ]
                    try:
                        _run_pip(dl_cmd, scratch_dir, timeout_seconds, "pip_download_failed")
                    finally:
                        if proxy.blocked_redirect:
                            raise SkillPreparationError(
                                "mirror_redirect_blocked",
                                "mirror redirected outside allowed host or path",
                            )
            else:
                _run_pip([*base_dl_cmd, *clean_reqs], scratch_dir, timeout_seconds, "pip_download_failed")

            wheel_paths: list[Path] = []
            for entry in sorted(dl_dir.iterdir(), key=lambda p: p.name):
                if entry.is_symlink() or not stat.S_ISREG(entry.lstat().st_mode):
                    raise SkillPreparationError("invalid_wheel", "non-regular entry in downloads")
                if not entry.name.endswith(".whl"):
                    raise SkillPreparationError("invalid_wheel", f"unexpected download {entry.name}")
                name, version, wheel_sha = _extract_wheel_identity(entry)
                resolved_packages.append(
                    {"name": name, "version": version, "wheel_sha256": wheel_sha}
                )
                wheel_paths.append(entry)
            resolved_packages.sort(key=lambda item: (item["name"], item["version"], item["wheel_sha256"]))
            if not wheel_paths:
                raise SkillPreparationError("pip_download_failed", "no wheels downloaded")

            # Enforce allowlist on direct + transitive resolved wheels and verify author_lock.
            admit_resolved_packages(allowlist, resolved_packages)
            check_author_lock(resolved_packages, author_lock)

            inst_cmd = [
                python_bin,
                "-m",
                "pip",
                "install",
                "--isolated",
                "--no-index",
                "--find-links",
                str(dl_dir),
                "--no-deps",
                "--no-compile",
                "--no-cache-dir",
                "--disable-pip-version-check",
                "--no-input",
                "--target",
                str(wheels_dir),
                *(str(p) for p in wheel_paths),
            ]
            if pip_runner is not None:
                pip_runner(inst_cmd, wheels_dir)
            else:
                _run_pip(inst_cmd, scratch_dir, timeout_seconds, "pip_install_failed")
    else:
        check_author_lock(resolved_packages, author_lock)

    manifest = write_wheels_bundle_manifest(
        wheels_dir,
        clean_reqs,
        target_platform=effective_platform,
        resolved_packages=resolved_packages,
    )
    verify_wheels_dir(wheels_dir, manifest["dependency_bundle_sha256"])
    return manifest


def _pack_wheels_tar(wheels_dir: Path, tar_path: Path) -> tuple[int, str]:
    """Create deterministic tar of wheels_dir bounded by MAX_TAR_BYTES."""
    files_to_pack: list[tuple[str, Path]] = []
    for current_root, dirs, filenames in os.walk(wheels_dir, followlinks=False):
        dirs.sort()
        filenames.sort()
        cur_path = Path(current_root)
        for dirname in dirs:
            if (cur_path / dirname).is_symlink():
                raise SkillPreparationError("invalid_wheels_dir", "symlink directory detected")
        for filename in filenames:
            candidate = cur_path / filename
            if candidate.is_symlink():
                raise SkillPreparationError("invalid_wheels_dir", "symlink file detected")
            rel = validate_rel_path(candidate.relative_to(wheels_dir).as_posix())
            files_to_pack.append((rel, candidate))
    files_to_pack.sort(key=lambda item: item[0])

    tmp_tar = tar_path.parent / f".{tar_path.name}.tmp"
    with tarfile.open(tmp_tar, "w") as tf:
        for rel, full_path in files_to_pack:
            st = full_path.lstat()
            if not stat.S_ISREG(st.st_mode):
                raise SkillPreparationError("invalid_wheels_dir", "non-regular file detected")
            info = tarfile.TarInfo(name=rel)
            info.size = st.st_size
            info.mode = 0o755 if (st.st_mode & 0o111) else 0o644
            info.uid = 0
            info.gid = 0
            info.uname = ""
            info.gname = ""
            info.mtime = 0
            with full_path.open("rb") as handle:
                tf.addfile(info, handle)

    tar_size, tar_sha = _sha256_file(tmp_tar)
    if tar_size > MAX_TAR_BYTES:
        tmp_tar.unlink(missing_ok=True)
        raise SkillPreparationError("bundle_size_limit_exceeded", "wheels tar exceeds 128 MiB")
    os.replace(tmp_tar, tar_path)
    os.chmod(tar_path, 0o600)
    return tar_size, tar_sha


def _no_dup_object_pairs_hook(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    result: dict[str, Any] = {}
    for key, value in pairs:
        if key in result:
            raise SkillPreparationError("invalid_preparation", "duplicate JSON key")
        result[key] = value
    return result


def _decode_job_json(raw_bytes: bytes) -> dict[str, Any]:
    if len(raw_bytes) > MAX_JOB_BYTES:
        raise SkillPreparationError("invalid_preparation", "job file exceeds 1 MiB")
    try:
        text = raw_bytes.decode("utf-8")
        if text.startswith("\ufeff"):
            raise SkillPreparationError("invalid_preparation", "unexpected BOM")
        job = json.loads(text, object_pairs_hook=_no_dup_object_pairs_hook)
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise SkillPreparationError("invalid_preparation", "malformed job JSON") from exc
    if not isinstance(job, dict):
        raise SkillPreparationError("invalid_preparation", "job must be a JSON object")
    required = set(JOB_REQUIRED_FIELDS)
    allowed = required | set(JOB_OPTIONAL_FIELDS)
    keys = set(job.keys())
    if not required.issubset(keys) or not keys.issubset(allowed):
        raise SkillPreparationError("invalid_preparation", "unexpected job fields")
    if type(job["revision"]) is not int or job["revision"] != 3 or job["language"] != "python":
        raise SkillPreparationError("invalid_preparation", "unsupported preparation revision/language")
    timeout = job["timeout_seconds"]
    if type(timeout) is not int or timeout < 1 or timeout > 600:
        raise SkillPreparationError("invalid_preparation", "invalid timeout_seconds")
    if (
        not isinstance(job["source"], str)
        or not job["source"].strip()
        or "\x00" in job["source"]
        or len(job["source"].encode("utf-8")) > 768 * 1024
    ):
        raise SkillPreparationError("invalid_preparation", "invalid source")
    if not isinstance(job["preparer_image_digest"], str) or not _IMAGE_DIGEST_RE.fullmatch(
        job["preparer_image_digest"]
    ):
        raise SkillPreparationError("invalid_preparation", "invalid preparer_image_digest")
    if not isinstance(job["policy_revision"], str) or not _POLICY_REV_RE.fullmatch(
        job["policy_revision"]
    ):
        raise SkillPreparationError("invalid_preparation", "invalid policy_revision")
    if "platform" in job:
        job["platform"] = validate_platform(job["platform"])
    if "packages" in job:
        parse_allowlist(job["packages"])
    if "registries" in job:
        parse_python_registries(job["registries"])
    if "author_lock" in job:
        validate_author_lock(job["author_lock"])
    return job


def _discover_job_requirements(source: str) -> list[str]:
    """Support both skill multi-file JSON manifests and single-script Python Code source."""
    source_payload: Any = None
    try:
        candidate = json.loads(source, object_pairs_hook=_no_dup_object_pairs_hook)
        if (
            isinstance(candidate, dict)
            and set(candidate.keys()) == {"files", "script_path"}
            and isinstance(candidate.get("files"), dict)
            and isinstance(candidate.get("script_path"), str)
            and candidate["script_path"].startswith("scripts/")
            and candidate["script_path"].endswith(".py")
            and candidate["script_path"] in candidate["files"]
        ):
            source_payload = candidate
    except (json.JSONDecodeError, SkillPreparationError):
        source_payload = None

    if source_payload is None:
        return discover_code_requirements(source)

    script_path = source_payload.get("script_path")
    if script_path is not None and not isinstance(script_path, str):
        raise SkillPreparationError("invalid_preparation", "invalid script_path")
    raw_files: dict[str, bytes | str] = {}
    for k, v in source_payload["files"].items():
        if not isinstance(k, str) or not isinstance(v, str):
            raise SkillPreparationError("invalid_preparation", "skill files must be strings")
        raw_files[k] = v
    return discover_skill_requirements_from_files(raw_files, script_path=script_path)


def _validate_transport_bundle(bundle: Any) -> dict[str, Any]:
    if not isinstance(bundle, dict) or set(bundle.keys()) != {
        "revision",
        "runtime",
        "requirements",
        "files",
        "digest",
    }:
        raise SkillPreparationError("invalid_bundle", "unexpected transport bundle fields")
    if (
        type(bundle["revision"]) is not int
        or bundle["revision"] != 1
        or bundle["runtime"] != SKILL_WHEELS_RUNTIME
        or not isinstance(bundle["digest"], str)
        or not _HEX64_RE.fullmatch(bundle["digest"])
    ):
        raise SkillPreparationError("invalid_bundle", "invalid transport bundle header")
    reqs = bundle["requirements"]
    if not isinstance(reqs, list) or len(reqs) > MAX_REQUIREMENTS:
        raise SkillPreparationError("invalid_bundle", "invalid transport requirements")
    for req in reqs:
        validate_requirement(req)
    files = bundle["files"]
    if not isinstance(files, list) or not files or len(files) > 2:
        raise SkillPreparationError("invalid_bundle", "invalid transport files")
    prev_name = ""
    for entry in files:
        if not isinstance(entry, dict) or set(entry.keys()) != {"name", "bytes", "sha256"}:
            raise SkillPreparationError("invalid_bundle", "invalid transport file entry")
        name, size, sha = entry["name"], entry["bytes"], entry["sha256"]
        if (
            name not in (LOCK_FILE_NAME, WHEELS_TAR_NAME)
            or name <= prev_name
            or type(size) is not int
            or size < 0
            or (name == LOCK_FILE_NAME and size > MAX_BUNDLE_JSON_BYTES)
            or (name == WHEELS_TAR_NAME and size > MAX_TAR_BYTES)
            or not isinstance(sha, str)
            or not _HEX64_RE.fullmatch(sha)
        ):
            raise SkillPreparationError("invalid_bundle", "invalid transport file bounds")
        prev_name = name
    if len(files) != 2 or {entry["name"] for entry in files} != {LOCK_FILE_NAME, WHEELS_TAR_NAME}:
        raise SkillPreparationError("invalid_bundle", "transport bundle must contain lock and tar")
    if _compute_transport_bundle_digest(reqs, files) != bundle["digest"]:
        raise SkillPreparationError("invalid_bundle", "transport bundle digest mismatch")
    return bundle


def _compute_policy_binding(job: dict[str, Any]) -> str:
    """Compute canonical SHA-256 over optional policy inputs for private local reuse binding."""
    payload = {
        "author_lock": job.get("author_lock"),
        "packages": job.get("packages"),
        "platform": job.get("platform"),
        "registries": job.get("registries"),
    }
    encoded = json.dumps(payload, separators=(",", ":"), sort_keys=True, ensure_ascii=True).encode("utf-8")
    return hashlib.sha256(encoded).hexdigest()


def _validate_reuse_marker(
    workspace: Path,
    deps_dir: Path,
    marker_path: Path,
    tmp_marker: Path,
    sidecar_path: Path,
    job: dict[str, Any],
    source_sha: str,
    started_ms: int,
) -> dict[str, Any]:
    if not deps_dir.is_dir() or deps_dir.is_symlink() or tmp_marker.exists() or tmp_marker.is_symlink():
        raise SkillPreparationError("invalid_reuse", "invalid reuse directory state")
    if (deps_dir.lstat().st_mode & 0o077) != 0:
        raise SkillPreparationError("invalid_reuse", "dependencies directory must be mode 0700")
    try:
        sfd = os.open(sidecar_path, os.O_RDONLY | os.O_NOFOLLOW)
    except OSError as exc:
        raise SkillPreparationError("invalid_reuse", "missing preparation policy sidecar") from exc
    try:
        with os.fdopen(sfd, "rb") as handle:
            sstat = os.fstat(handle.fileno())
            if (
                not stat.S_ISREG(sstat.st_mode)
                or (sstat.st_mode & 0o077) != 0
                or sstat.st_size > MAX_POLICY_SIDECAR_BYTES
            ):
                raise SkillPreparationError("invalid_reuse", "invalid preparation policy sidecar")
            raw_sidecar = handle.read(MAX_POLICY_SIDECAR_BYTES + 1)
    except OSError as exc:
        raise SkillPreparationError("invalid_reuse", "unreadable preparation policy sidecar") from exc
    if len(raw_sidecar) > MAX_POLICY_SIDECAR_BYTES:
        raise SkillPreparationError("invalid_reuse", "policy sidecar exceeds bound")
    try:
        sidecar = json.loads(raw_sidecar.decode("utf-8"), object_pairs_hook=_no_dup_object_pairs_hook)
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise SkillPreparationError("invalid_reuse", "malformed preparation policy sidecar") from exc
    expected_policy_sha = _compute_policy_binding(job)
    if (
        not isinstance(sidecar, dict)
        or set(sidecar.keys()) != {"revision", "policy_sha256"}
        or type(sidecar["revision"]) is not int
        or sidecar["revision"] != 1
        or sidecar["policy_sha256"] != expected_policy_sha
    ):
        raise SkillPreparationError("invalid_reuse", "preparation policy binding mismatch")
    if marker_path.is_symlink() or not marker_path.is_file():
        raise SkillPreparationError("invalid_reuse", "invalid marker file")
    mstat = marker_path.lstat()
    if mstat.st_size > MAX_MARKER_BYTES:
        raise SkillPreparationError("invalid_reuse", "marker exceeds 256 KiB")
    text = marker_path.read_bytes().decode("utf-8")
    marker = json.loads(text, object_pairs_hook=_no_dup_object_pairs_hook)
    if (
        not isinstance(marker, dict)
        or tuple(marker.keys()) != MARKER_FIELDS
        or json.dumps(marker, separators=(",", ":"), ensure_ascii=True) != text
        or type(marker["revision"]) is not int
        or marker["revision"] != 1
        or marker["status"] != "resolved"
        or marker["source_sha256"] != source_sha
        or marker["preparer_image_digest"] != job["preparer_image_digest"]
        or marker["policy_revision"] != job["policy_revision"]
        or type(marker["timeout_seconds"]) is not int
        or marker["timeout_seconds"] != job["timeout_seconds"]
        or type(marker["started_unix_ms"]) is not int
        or marker["started_unix_ms"] <= 0
        or marker["started_unix_ms"] > started_ms
        or type(marker["deadline_unix_ms"]) is not int
        or marker["deadline_unix_ms"] - marker["started_unix_ms"] != job["timeout_seconds"] * 1000
    ):
        raise SkillPreparationError("invalid_reuse", "marker metadata mismatch")
    bundle = _validate_transport_bundle(marker["bundle"])
    for entry in bundle["files"]:
        path = deps_dir / entry["name"]
        if path.is_symlink() or not path.is_file():
            raise SkillPreparationError("invalid_reuse", "missing prepared artifact")
        actual_size, actual_sha = _sha256_file(path)
        if actual_size != entry["bytes"] or actual_sha != entry["sha256"]:
            raise SkillPreparationError("invalid_reuse", "prepared artifact digest mismatch")
    return marker


def _compute_transport_bundle_digest(
    requirements: list[str],
    files: list[dict[str, Any]],
) -> str:
    content = {
        "revision": 1,
        "runtime": SKILL_WHEELS_RUNTIME,
        "requirements": requirements,
        "files": files,
    }
    encoded = json.dumps(content, separators=(",", ":"), ensure_ascii=True).encode("utf-8")
    return hashlib.sha256(encoded).hexdigest()


def run_preparation_job(
    workspace: Path = Path("/workspace"),
    *,
    pip_runner: Any | None = None,
) -> dict[str, Any]:
    """Container holding-preparer entrypoint reading /workspace/.elitea-code.json and emitting marker."""
    started_ms = int(time.time() * 1000)
    mono_start = time.monotonic()
    if not workspace.is_dir() or workspace.is_symlink():
        raise SkillPreparationError("invalid_preparation_file", "workspace invalid")
    job_path = workspace / ".elitea-code.json"
    if job_path.is_symlink() or not job_path.is_file():
        raise SkillPreparationError("invalid_preparation_file", "missing .elitea-code.json")
    job = _decode_job_json(job_path.read_bytes())

    timeout_ms = job["timeout_seconds"] * 1000
    deadline_mono = mono_start + job["timeout_seconds"]

    def check_deadline() -> float:
        remaining_secs = deadline_mono - time.monotonic()
        if remaining_secs <= 0:
            raise SkillPreparationError("deadline_exceeded", "preparation timed out")
        return remaining_secs

    deps_dir = workspace / "python-dependencies"
    marker_path = workspace / ".elitea-python-preparation.json"
    tmp_marker = workspace / ".elitea-python-preparation.json.tmp"
    sidecar_path = workspace / POLICY_SIDECAR_NAME
    tmp_sidecar = workspace / f"{POLICY_SIDECAR_NAME}.tmp"
    release_path = workspace / ".elitea-python-preparation-release"
    staging_dir = workspace / "wheels-staging"
    source_sha = hashlib.sha256(job["source"].encode("utf-8")).hexdigest()

    if marker_path.exists() or marker_path.is_symlink():
        marker = _validate_reuse_marker(
            workspace, deps_dir, marker_path, tmp_marker, sidecar_path, job, source_sha, started_ms
        )
        deadline_mono = min(deadline_mono, mono_start + (marker["deadline_unix_ms"] - started_ms) / 1000.0)
        check_deadline()
    else:
        if (
            deps_dir.exists()
            or staging_dir.exists()
            or tmp_marker.exists()
            or sidecar_path.exists()
            or tmp_sidecar.exists()
            or release_path.exists()
        ):
            raise SkillPreparationError("invalid_reuse", "unexpected leftover preparation state")
        requirements = _discover_job_requirements(job["source"])
        check_deadline()

        allowlist = parse_allowlist(job["packages"]) if "packages" in job else None
        registries = parse_python_registries(job["registries"]) if "registries" in job else None
        author_lock = validate_author_lock(job["author_lock"]) if "author_lock" in job else None
        target_platform = job.get("platform")

        deps_dir.mkdir(mode=0o700, exist_ok=False)
        staging_dir.mkdir(mode=0o700, exist_ok=False)
        try:
            rem = max(1, int(check_deadline()))
            manifest = install_wheels(
                requirements,
                staging_dir,
                pip_runner=pip_runner,
                timeout_seconds=rem,
                allowlist=allowlist,
                registries=registries,
                author_lock=author_lock,
                target_platform=target_platform,
            )
            lock_bytes = (
                json.dumps(manifest, separators=(",", ":"), sort_keys=True, ensure_ascii=True) + "\n"
            ).encode("utf-8")
            lock_path = deps_dir / LOCK_FILE_NAME
            with lock_path.open("wb") as handle:
                handle.write(lock_bytes)
                handle.flush()
                os.fsync(handle.fileno())
            os.chmod(lock_path, 0o600)
            lock_size, lock_sha = _sha256_file(lock_path)

            tar_path = deps_dir / WHEELS_TAR_NAME
            tar_size, tar_sha = _pack_wheels_tar(staging_dir, tar_path)
        finally:
            shutil.rmtree(staging_dir, ignore_errors=True)

        transport_files = sorted(
            [
                {"name": LOCK_FILE_NAME, "bytes": lock_size, "sha256": lock_sha},
                {"name": WHEELS_TAR_NAME, "bytes": tar_size, "sha256": tar_sha},
            ],
            key=lambda item: item["name"],
        )
        bundle_digest = _compute_transport_bundle_digest(requirements, transport_files)
        marker_bundle = {
            "revision": 1,
            "runtime": SKILL_WHEELS_RUNTIME,
            "requirements": requirements,
            "files": transport_files,
            "digest": bundle_digest,
        }
        marker = {
            "revision": 1,
            "status": "resolved",
            "source_sha256": source_sha,
            "preparer_image_digest": job["preparer_image_digest"],
            "policy_revision": job["policy_revision"],
            "timeout_seconds": job["timeout_seconds"],
            "started_unix_ms": started_ms,
            "deadline_unix_ms": started_ms + timeout_ms,
            "bundle": marker_bundle,
        }
        marker_bytes = json.dumps(marker, separators=(",", ":"), ensure_ascii=True).encode("utf-8")
        if len(marker_bytes) > MAX_MARKER_BYTES:
            raise SkillPreparationError("invalid_bundle", "marker exceeds 256 KiB")

        sidecar_bytes = json.dumps(
            {"revision": 1, "policy_sha256": _compute_policy_binding(job)},
            separators=(",", ":"),
            sort_keys=True,
            ensure_ascii=True,
        ).encode("utf-8")
        with os.fdopen(os.open(tmp_sidecar, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "wb") as handle:
            handle.write(sidecar_bytes)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp_sidecar, sidecar_path)

        with os.fdopen(os.open(tmp_marker, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "wb") as handle:
            handle.write(marker_bytes)
            handle.flush()
            os.fsync(handle.fileno())
        check_deadline()
        os.replace(tmp_marker, marker_path)

    while True:
        rem = check_deadline()
        if release_path.exists():
            st = release_path.lstat()
            if release_path.is_symlink() or not stat.S_ISREG(st.st_mode) or st.st_size != 0:
                raise SkillPreparationError("invalid_release", "invalid preparation release marker")
            check_deadline()
            return marker
        time.sleep(min(0.1, rem))


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Air-gapped Python skill wheel preparer")
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument("--discover-dir", type=Path, help="Statically discover requirements for skill dir")
    group.add_argument("--prepare-dir", type=Path, help="Prepare wheels dir for skill dir")
    group.add_argument("--verify", nargs=2, metavar=("DIR", "DIGEST"), help="Verify wheels dir against SHA-256")
    group.add_argument("--preparation-job", action="store_true", help="Run container holding preparation job")
    parser.add_argument("--wheels-dir", type=Path, help="Output directory for --prepare-dir")
    parser.add_argument("--script", type=str, default=None, help="Target script path (e.g. scripts/run.py)")
    args = parser.parse_args(argv)

    try:
        if args.discover_dir is not None:
            reqs = discover_skill_requirements_from_dir(args.discover_dir, script_path=args.script)
            print(json.dumps({"requirements": reqs}, separators=(",", ":"), sort_keys=True))
            return 0
        if args.prepare_dir is not None:
            if args.wheels_dir is None:
                raise SkillPreparationError("invalid_args", "--wheels-dir is required with --prepare-dir")
            reqs = discover_skill_requirements_from_dir(args.prepare_dir, script_path=args.script)
            manifest = install_wheels(reqs, args.wheels_dir)
            print(json.dumps(manifest, separators=(",", ":"), sort_keys=True))
            return 0
        if args.verify is not None:
            manifest = verify_wheels_dir(Path(args.verify[0]), args.verify[1])
            print(json.dumps({"verified": manifest["dependency_bundle_sha256"]}, separators=(",", ":")))
            return 0
        if args.preparation_job:
            run_preparation_job()
            return 0
    except SkillPreparationError as exc:
        if args.preparation_job:
            failure = {"revision": 1, "status": "failed", "error": exc.code}
            sys.stderr.write(json.dumps(failure, separators=(",", ":")) + "\n")
            return 124 if exc.code == "deadline_exceeded" else 1
        sys.stderr.write(f"{exc.code}: {exc.detail}\n" if exc.detail else f"{exc.code}\n")
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

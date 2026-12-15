#!/usr/bin/env python3
"""Zero-execution 3-tier static dependency discovery and binary-wheel preparation for skill scripts.

NEVER executes user skill Python code. Uses bounded ast.parse + tomllib + pip --only-binary=:all:.
"""

from __future__ import annotations

import argparse
import ast
import hashlib
import importlib.machinery
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
import tomllib
from typing import Any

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
MAX_SKILL_FILES = 256
BUNDLE_JSON_NAME = "bundle.json"
LOCK_FILE_NAME = "elitea-python-lock.json"
WHEELS_TAR_NAME = "skill-wheels.tar"
SKILL_WHEELS_RUNTIME = "cpython-3.12-skill-wheels"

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


class SkillPreparationError(Exception):
    """Typed failure during static discovery, wheel preparation, or verification."""

    def __init__(self, code: str, detail: str = "") -> None:
        self.code = code
        self.detail = detail
        super().__init__(f"{code}: {detail}" if detail else code)


def normalize_package_name(name: str) -> str:
    """Normalize package distribution name per PEP 503."""
    return re.sub(r"[-_.]+", "-", name).lower()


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


def extract_ast_imports(content: str, filename: str) -> list[str]:
    """Statically parse Python source with bounded AST node count and extract level-0 import roots."""
    try:
        tree = ast.parse(content, filename=filename, type_comments=False)
    except (SyntaxError, RecursionError, ValueError) as exc:
        raise SkillPreparationError("invalid_python_ast", f"failed to parse {filename}") from exc

    node_count = 0
    roots: list[str] = []
    seen: set[str] = set()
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
                if root and _SAFE_IDENT_RE.fullmatch(root) and root not in seen:
                    seen.add(root)
                    roots.append(root)
        elif isinstance(node, ast.ImportFrom):
            if node.level == 0 and node.module:
                root = node.module.split(".", 1)[0]
                if root and _SAFE_IDENT_RE.fullmatch(root) and root not in seen:
                    seen.add(root)
                    roots.append(root)
    return roots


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
    declared_pkgs: set[str] = set()

    def add_req(spec: str) -> None:
        key = _requirement_pkg_key(spec)
        if key not in declared_pkgs:
            declared_pkgs.add(key)
            requirements.append(spec)
            if len(requirements) > MAX_REQUIREMENTS:
                raise SkillPreparationError(
                    "requirements_limit_exceeded",
                    f"skill exceeds {MAX_REQUIREMENTS} requirements",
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

    # Tier 3: Bounded static AST import scraping + alias mapping
    local_stems = _collect_local_script_stems(list(normalized_files.keys()))
    for path, text in decoded_scripts:
        for root_mod in extract_ast_imports(text, path):
            if root_mod in local_stems:
                continue
            if _is_preinstalled_module(root_mod, excluded_sys_paths):
                continue
            mapped = IMPORT_TO_PYPI_ALIASES.get(root_mod, root_mod)
            req = validate_requirement(mapped)
            # Also avoid duplicating if unaliased or aliased name is already declared by Tier 1/2
            if normalize_package_name(root_mod) in declared_pkgs:
                continue
            add_req(req)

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


def write_wheels_bundle_manifest(wheels_dir: Path, requirements: list[str]) -> dict[str, Any]:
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
    if not isinstance(manifest, dict) or set(manifest.keys()) != required_keys:
        raise SkillPreparationError("invalid_bundle_json", "unexpected keys in bundle.json")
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


def install_wheels(
    requirements: list[str],
    wheels_dir: Path,
    *,
    python_bin: str = sys.executable,
    pip_runner: Any | None = None,
    timeout_seconds: int = 120,
) -> dict[str, Any]:
    """Install binary-only wheels (`--only-binary=:all: --no-compile`) into wheels_dir and write bundle.json."""
    clean_reqs = [validate_requirement(req) for req in requirements]
    if len(clean_reqs) > MAX_REQUIREMENTS:
        raise SkillPreparationError("requirements_limit_exceeded", "too many requirements")
    wheels_dir.mkdir(parents=True, exist_ok=True)
    if clean_reqs:
        with tempfile.TemporaryDirectory(prefix="elitea-pip-") as scratch_dir:
            cmd = [
                python_bin,
                "-m",
                "pip",
                "install",
                "--only-binary=:all:",
                "--no-compile",
                "--no-cache-dir",
                "--disable-pip-version-check",
                "--no-input",
                "--target",
                str(wheels_dir),
                *clean_reqs,
            ]
            if pip_runner is not None:
                pip_runner(cmd, wheels_dir)
            else:
                env = {
                    "PATH": os.environ.get("PATH", "/usr/local/bin:/usr/bin:/bin"),
                    "HOME": scratch_dir,
                    "TMPDIR": scratch_dir,
                    "PIP_DISABLE_PIP_VERSION_CHECK": "1",
                    "PYTHONDONTWRITEBYTECODE": "1",
                }
                proc = subprocess.run(
                    cmd,
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=timeout_seconds,
                    check=False,
                )
                if proc.returncode != 0:
                    raise SkillPreparationError(
                        "pip_install_failed",
                        f"pip exited with status {proc.returncode}",
                    )
    manifest = write_wheels_bundle_manifest(wheels_dir, clean_reqs)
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
    required = {
        "revision",
        "language",
        "source",
        "preparer_image_digest",
        "policy_revision",
        "timeout_seconds",
    }
    if not isinstance(job, dict) or set(job.keys()) != required:
        raise SkillPreparationError("invalid_preparation", "unexpected job fields")
    if job["revision"] != 3 or job["language"] != "python":
        raise SkillPreparationError("invalid_preparation", "unsupported preparation revision/language")
    timeout = job["timeout_seconds"]
    if not isinstance(timeout, int) or isinstance(timeout, bool) or timeout < 1 or timeout > 600:
        raise SkillPreparationError("invalid_preparation", "invalid timeout_seconds")
    for field in ("source", "preparer_image_digest", "policy_revision"):
        if not isinstance(job[field], str) or not job[field]:
            raise SkillPreparationError("invalid_preparation", f"invalid {field}")
    return job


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


def run_preparation_job(workspace: Path = Path("/workspace")) -> dict[str, Any]:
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

    try:
        source_payload = json.loads(job["source"], object_pairs_hook=_no_dup_object_pairs_hook)
    except json.JSONDecodeError as exc:
        raise SkillPreparationError("invalid_preparation", "malformed skill source payload") from exc
    if (
        not isinstance(source_payload, dict)
        or not isinstance(source_payload.get("files"), dict)
    ):
        raise SkillPreparationError("invalid_preparation", "invalid skill source payload")
    script_path = source_payload.get("script_path")
    if script_path is not None and not isinstance(script_path, str):
        raise SkillPreparationError("invalid_preparation", "invalid script_path")

    raw_files: dict[str, bytes | str] = {}
    for k, v in source_payload["files"].items():
        if not isinstance(k, str) or not isinstance(v, str):
            raise SkillPreparationError("invalid_preparation", "skill files must be strings")
        raw_files[k] = v

    requirements = discover_skill_requirements_from_files(raw_files, script_path=script_path)
    check_deadline()

    deps_dir = workspace / "python-dependencies"
    marker_path = workspace / ".elitea-python-preparation.json"
    release_path = workspace / ".elitea-python-preparation-release"
    staging_dir = workspace / "wheels-staging"
    source_sha = hashlib.sha256(job["source"].encode("utf-8")).hexdigest()

    if marker_path.exists():
        raise SkillPreparationError("invalid_reuse", "marker reuse unsupported for skill python job")

    deps_dir.mkdir(mode=0o700, exist_ok=False)
    staging_dir.mkdir(mode=0o700, exist_ok=False)
    try:
        rem = max(1, int(check_deadline()))
        manifest = install_wheels(requirements, staging_dir, timeout_seconds=rem)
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

    tmp_marker = workspace / ".elitea-python-preparation.json.tmp"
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

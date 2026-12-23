#!/usr/bin/env python3
"""Native CPython 3.12 Code execution adapter (`python-native-v1`).

Runs inside the resource-limited Code container with a cleared environment and
read-only dependencies mounted at /workspace/wheels. The adapter itself holds no
credentials. It is not a sandbox: unlike the Pyodide runtime it has no permission
layer, so file, process and network limits come from the container and the cluster.
"""

from __future__ import annotations

import ast
import asyncio
import importlib.machinery
import inspect
import io
import json
import os
from pathlib import Path
import re
import stat
import struct
import sys
import tokenize
import traceback
import types
from typing import Any

MAX_REQUEST_BYTES = 1024 * 1024
MAX_SOURCE_BYTES = 256 * 1024
MAX_RESULT_BYTES = 256 * 1024
MAX_PLATFORM_CLIENT_BYTES = 128 * 1024
MAX_REPLY_HEADER = 2_097_152
MAX_REQUEST_HEADER = 262_144
MAX_CHUNK = 65_536
DEFAULT_REQUEST_PATH = "/workspace/.elitea-code.json"
DEFAULT_RESULT_PATH = "/workspace/.elitea-code-result"
DEFAULT_PLATFORM_CLIENT_PATH = "/opt/elitea-code/platform_client.py"

_HEX64_RE = re.compile(r"^[a-f0-9]{64}$")
_HEX_COMMIT_RE = re.compile(r"^(?:[a-f0-9]{40}|[a-f0-9]{64})$")
_REPO_ID_RE = re.compile(r"^[\x21-\x7e]{1,128}$")
_WS_PART_RE = re.compile(r"^[A-Za-z0-9._+@-]+$")
_RESULT_SENTINEL = "__elitea_native_result__"
_ALLOWED_REQUEST_KEYS = frozenset(
    {
        "revision",
        "language",
        "source",
        "input",
        "image_digest",
        "policy_revision",
        "timeout_seconds",
        "dependency_bundle_sha256",
        "workspace",
        "platform_client",
    }
)


class NativeExecutionError(Exception):
    """Typed failure during request validation or result encoding."""


class UserCodeError(Exception):
    """The author's own code raised; the message is its traceback, as python.mjs printed."""


def _user_traceback(exc: BaseException) -> str:
    """Format only the author's own frames and the error line, as python.mjs showed."""
    if isinstance(exc, SyntaxError):
        return "".join(traceback.format_exception_only(type(exc), exc)).rstrip("\n")
    kept = [
        item
        for item in traceback.extract_tb(exc.__traceback__)
        if item.filename == "<code_node>"
    ]
    text = ""
    if kept:
        text = "Traceback (most recent call last):\n" + "".join(traceback.format_list(kept))
    text += "".join(traceback.format_exception_only(type(exc), exc))
    return text.rstrip("\n")


def _is_hex(value: Any, pattern: re.Pattern[str]) -> bool:
    return isinstance(value, str) and pattern.fullmatch(value) is not None


def _is_exact_int(value: Any, low: int, high: int) -> bool:
    return type(value) is int and low <= value <= high


def _validate_workspace(value: Any) -> None:
    if (
        not isinstance(value, dict)
        or set(value.keys()) != {"revision", "selection", "manifest_sha256", "policy_sha256"}
        or value["revision"] != 1
        or type(value["revision"]) is not int
        or not _is_hex(value["manifest_sha256"], _HEX64_RE)
        or not _is_hex(value["policy_sha256"], _HEX64_RE)
    ):
        raise NativeExecutionError("Invalid Code workspace binding")
    sel = value["selection"]
    if (
        not isinstance(sel, dict)
        or set(sel.keys())
        != {
            "toolkit_id",
            "toolkit_reference_sha256",
            "repository_id",
            "commit",
            "mode",
            "include",
        }
        or not _is_exact_int(sel["toolkit_id"], 1, 2_147_483_647)
        or not _is_hex(sel["toolkit_reference_sha256"], _HEX64_RE)
        or not isinstance(sel["repository_id"], str)
        or not _REPO_ID_RE.fullmatch(sel["repository_id"])
        or "/" in sel["repository_id"]
        or "\\" in sel["repository_id"]
        or not _is_hex(sel["commit"], _HEX_COMMIT_RE)
        or sel["mode"] not in ("read", "readwrite")
        or not isinstance(sel["include"], list)
        or not 1 <= len(sel["include"]) <= 128
    ):
        raise NativeExecutionError("Invalid Code workspace selection")
    include = sel["include"]
    for index, path in enumerate(include):
        if not isinstance(path, str) or not 1 <= len(path) <= 1024:
            raise NativeExecutionError("Invalid Code workspace path")
        parts = path.split("/")
        if len(parts) > 64 or any(
            not part
            or part in (".", "..")
            or part.lower() == ".git"
            or part.lower().startswith(".elitea")
            or not _WS_PART_RE.fullmatch(part)
            for part in parts
        ):
            raise NativeExecutionError("Invalid Code workspace path")
        if index > 0 and path <= include[index - 1]:
            raise NativeExecutionError("Invalid Code workspace path ordering")
        if any(path.startswith(earlier + "/") for earlier in include[:index]):
            raise NativeExecutionError("Overlapping Code workspace path")


def _validate_request(request: Any) -> dict[str, Any] | None:
    if not isinstance(request, dict):
        raise NativeExecutionError("Code request must be a JSON object")
    if not set(request.keys()).issubset(_ALLOWED_REQUEST_KEYS):
        raise NativeExecutionError("Code request contains unknown fields")
    revision = request.get("revision")
    if type(revision) is not int or revision not in (1, 2, 4, 5):
        raise NativeExecutionError("Code request revision is invalid for Python")
    if "native_dependencies" in request or "skill_script" in request:
        raise NativeExecutionError("Code request contains unsupported extensions")

    has_workspace = "workspace" in request
    has_broker = "platform_client" in request
    has_bundle = "dependency_bundle_sha256" in request

    if has_workspace:
        _validate_workspace(request["workspace"])

    broker: dict[str, Any] | None = None
    if has_broker:
        if revision != 5:
            raise NativeExecutionError("Invalid Code broker revision")
        raw_broker = request["platform_client"]
        if (
            not isinstance(raw_broker, dict)
            or set(raw_broker.keys())
            != {"revision", "policy_sha256", "max_calls", "max_total_bytes"}
            or type(raw_broker["revision"]) is not int
            or raw_broker["revision"] != 1
            or not _is_hex(raw_broker["policy_sha256"], _HEX64_RE)
            or not _is_exact_int(raw_broker["max_calls"], 1, 4096)
            or not _is_exact_int(raw_broker["max_total_bytes"], 1, 64 * 1024 * 1024)
        ):
            raise NativeExecutionError("Invalid Code broker binding")
        broker = raw_broker
        base_revision = 2 if has_bundle else 1
    elif has_workspace:
        if revision != 4:
            raise NativeExecutionError("Invalid Code workspace revision")
        base_revision = 2 if has_bundle else 1
    else:
        base_revision = revision

    if base_revision == 1 and has_bundle:
        raise NativeExecutionError("Unexpected dependency bundle on revision 1")
    if base_revision == 2 and (
        not has_bundle or not _is_hex(request["dependency_bundle_sha256"], _HEX64_RE)
    ):
        raise NativeExecutionError("Invalid Python dependency bundle digest")
    if request.get("language") != "python":
        raise NativeExecutionError("Code request is invalid for the Python runtime")
    source = request.get("source")
    if (
        not isinstance(source, str)
        or "\x00" in source
        or len(source.encode("utf-8")) > MAX_SOURCE_BYTES
    ):
        raise NativeExecutionError("Code source is invalid or exceeds 256 KiB")
    req_input = request.get("input")
    if not isinstance(req_input, dict):
        raise NativeExecutionError("Code input must be a JSON object")
    return broker


def _read_exact(stream: Any, length: int) -> bytes:
    buf = bytearray()
    while len(buf) < length:
        chunk = stream.read(length - len(buf))
        if not chunk:
            raise NativeExecutionError("observation_unknown")
        buf.extend(chunk)
    return bytes(buf)


def _write_exact(stream: Any, data: bytes) -> None:
    view = memoryview(data)
    offset = 0
    while offset < len(data):
        written = stream.write(view[offset:])
        if written is None or written < 1:
            raise NativeExecutionError("observation_unknown")
        offset += written
    stream.flush()


def _make_pipe_exchange(reader: Any, writer: Any) -> Any:
    """Create a strict single-in-flight binary pipe exchanger matching platform_pipe.mjs."""
    busy = False
    unknown = False

    async def exchange(frame: bytes) -> bytes:
        nonlocal busy, unknown
        if busy or unknown:
            raise NativeExecutionError("observation_unknown")
        if not isinstance(frame, (bytes, bytearray)) or len(frame) < 8:
            unknown = True
            raise NativeExecutionError("observation_unknown")
        head_len, body_len = struct.unpack(">II", frame[:8])
        if head_len == 0 or head_len > MAX_REQUEST_HEADER or body_len > MAX_CHUNK:
            unknown = True
            raise NativeExecutionError("observation_unknown")
        if len(frame) != 8 + head_len + body_len:
            unknown = True
            raise NativeExecutionError("observation_unknown")
        busy = True
        try:
            req_header = json.loads(frame[8 : 8 + head_len].decode("utf-8"))
            if not isinstance(req_header, dict):
                raise NativeExecutionError("observation_unknown")
            seq = req_header.get("sequence")
            _write_exact(writer, bytes(frame))
            prefix = _read_exact(reader, 8)
            reply_head, reply_body = struct.unpack(">II", prefix)
            if reply_head == 0 or reply_head > MAX_REPLY_HEADER or reply_body > MAX_CHUNK:
                raise NativeExecutionError("observation_unknown")
            payload = _read_exact(reader, reply_head + reply_body)
            reply_header = json.loads(payload[:reply_head].decode("utf-8"))
            if not isinstance(reply_header, dict) or reply_header.get("sequence") != seq:
                raise NativeExecutionError("observation_unknown")
            return prefix + payload
        except BaseException:
            unknown = True
            raise
        finally:
            busy = False

    return exchange


def _install_micropip_shim() -> types.ModuleType:
    """Install a safe offline no-op micropip module (never performs network I/O)."""
    shim = types.ModuleType("micropip")
    shim.__spec__ = importlib.machinery.ModuleSpec("micropip", loader=None)

    async def install(*args: Any, **kwargs: Any) -> None:
        del args, kwargs
        return None

    shim.install = install  # type: ignore[attr-defined]
    sys.modules["micropip"] = shim
    return shim


def _load_platform_client(
    platform_client_path: Path,
    exchange: Any,
    max_calls: int,
) -> Any:
    st = platform_client_path.lstat()
    if not stat.S_ISREG(st.st_mode) or st.st_size > MAX_PLATFORM_CLIENT_BYTES:
        raise NativeExecutionError("Code client image asset exceeds its bound")
    client_source = platform_client_path.read_text(encoding="utf-8")
    mod = types.ModuleType("elitea_platform")
    mod.__spec__ = importlib.machinery.ModuleSpec("elitea_platform", loader=None)
    exec(compile(client_source, "<elitea-image-platform-client>", "exec"), mod.__dict__)  # noqa: S102
    sys.modules["elitea_platform"] = mod
    return mod.SandboxClient(exchange, max_calls)


def _ends_with_semicolon(source: str) -> bool:
    """True when the last real token is a `;`, the rule Pyodide uses to hide a result.

    Comments, blank lines and indentation changes after it are ignored; a semicolon
    inside a string or comment is not a token of its own and does not count.
    """
    ignored = {
        tokenize.COMMENT,
        tokenize.NL,
        tokenize.NEWLINE,
        tokenize.INDENT,
        tokenize.DEDENT,
        tokenize.ENDMARKER,
    }
    try:
        tokens = list(tokenize.generate_tokens(io.StringIO(source).readline))
    except (tokenize.TokenError, IndentationError, SyntaxError):
        return False
    for token in reversed(tokens):
        if token.type in ignored:
            continue
        return token.type == tokenize.OP and token.string == ";"
    return False


def _compile_source(source: str) -> tuple[Any, bool]:
    """Compile source with top-level await and track whether a result expression exists.

    A last expression that ends with a semicolon gives no result, as in Pyodide.
    """
    tree = ast.parse(source, filename="<code_node>", mode="exec")
    has_tail = bool(
        tree.body
        and isinstance(tree.body[-1], ast.Expr)
        and not _ends_with_semicolon(source)
    )
    if has_tail:
        tail = tree.body[-1]
        assign = ast.Assign(
            targets=[ast.Name(id=_RESULT_SENTINEL, ctx=ast.Store())],
            value=tail.value,  # type: ignore[attr-defined]
        )
        ast.copy_location(assign, tail)
        tree.body[-1] = assign
        ast.fix_missing_locations(tree)
    code_obj = compile(
        tree,
        filename="<code_node>",
        mode="exec",
        flags=ast.PyCF_ALLOW_TOP_LEVEL_AWAIT,
    )
    return code_obj, has_tail


def _serialize_result(result: Any) -> str:
    try:
        encoded = json.dumps(result, allow_nan=False, separators=(",", ":"))
    except (TypeError, ValueError) as exc:
        raise NativeExecutionError("Code result must be valid finite JSON") from exc
    if len(encoded.encode("utf-8")) > MAX_RESULT_BYTES:
        raise NativeExecutionError("Code result exceeds the 256 KiB structured result limit")
    return encoded


def _write_result_file(result_path: Path, result_json: str) -> None:
    """Atomically write rev-5 broker result with mode 0o600 without overwriting existing output."""
    if result_path.exists() or result_path.is_symlink():
        raise NativeExecutionError("Code result file already exists")
    # The size limit was applied once to the result in `_serialize_result`; the
    # envelope around it is fixed and small and is not counted again.
    envelope = (f'{{"revision":1,"result":{result_json}}}').encode("utf-8")
    tmp_path = result_path.parent / f".{result_path.name}.tmp"
    fd = os.open(tmp_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        with os.fdopen(fd, "wb") as handle:
            handle.write(envelope)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp_path, result_path)
        os.chmod(result_path, 0o600)
    except BaseException:
        tmp_path.unlink(missing_ok=True)
        raise


def _read_request_file(path: Path) -> dict[str, Any]:
    st = path.lstat()
    if not stat.S_ISREG(st.st_mode) or st.st_size > MAX_REQUEST_BYTES:
        raise NativeExecutionError("Code request file is invalid or exceeds 1 MiB")
    raw = path.read_bytes()
    if len(raw) > MAX_REQUEST_BYTES:
        raise NativeExecutionError("Code request file exceeds 1 MiB")
    parsed = json.loads(raw.decode("utf-8"))
    if not isinstance(parsed, dict):
        raise NativeExecutionError("Code request must be a JSON object")
    return parsed


def execute_python(
    source: str,
    request_input: dict[str, Any],
    *,
    broker: dict[str, Any] | None = None,
    platform_client_path: Path = Path(DEFAULT_PLATFORM_CLIENT_PATH),
    pipe_reader: Any | None = None,
    pipe_writer: Any | None = None,
) -> str:
    """Execute user Python source in a fresh namespace and return strict compact JSON result."""
    if not isinstance(request_input, dict):
        raise NativeExecutionError("Code input must be a JSON object")
    # Deep-copy through JSON so user mutations never affect caller-owned dicts.
    elitea_state = json.loads(json.dumps(request_input))
    namespace: dict[str, Any] = {
        "__name__": "__main__",
        "elitea_state": elitea_state,
        "alita_state": elitea_state.copy(),
    }

    old_stdout = sys.stdout
    old_dunder_stdout = sys.__stdout__
    old_stdin = sys.stdin
    old_dunder_stdin = sys.__stdin__
    old_micropip = sys.modules.get("micropip")
    old_platform = sys.modules.get("elitea_platform")
    try:
        sys.stdout = sys.stderr
        sys.__stdout__ = sys.stderr
        sys.stdin = io.StringIO("")
        sys.__stdin__ = None  # type: ignore[assignment]
        _install_micropip_shim()
        if broker is not None:
            reader = pipe_reader if pipe_reader is not None else old_stdin.buffer
            writer = pipe_writer if pipe_writer is not None else old_stdout.buffer
            exchange = _make_pipe_exchange(reader, writer)
            client = _load_platform_client(platform_client_path, exchange, broker["max_calls"])
            namespace["elitea_client"] = client
            namespace["alita_client"] = client

        try:
            code_obj, has_tail = _compile_source(source)
            outcome = eval(code_obj, namespace, namespace)  # noqa: S307
            if inspect.iscoroutine(outcome):
                asyncio.run(outcome)
        except (NativeExecutionError, SystemExit):
            raise
        except Exception as exc:  # includes SyntaxError from compiling the source
            raise UserCodeError(_user_traceback(exc)) from None
        result = namespace.pop(_RESULT_SENTINEL, None) if has_tail else None
        return _serialize_result(result)
    finally:
        sys.stdout = old_stdout
        sys.__stdout__ = old_dunder_stdout
        sys.stdin = old_stdin
        sys.__stdin__ = old_dunder_stdin
        if old_micropip is None:
            sys.modules.pop("micropip", None)
        else:
            sys.modules["micropip"] = old_micropip
        if old_platform is None:
            sys.modules.pop("elitea_platform", None)
        else:
            sys.modules["elitea_platform"] = old_platform


def execute_python_request(
    request: dict[str, Any],
    *,
    platform_client_path: Path = Path(DEFAULT_PLATFORM_CLIENT_PATH),
    pipe_reader: Any | None = None,
    pipe_writer: Any | None = None,
) -> tuple[str, bool]:
    """Validate and execute one Code request, returning `(result_json, is_brokered)`."""
    broker = _validate_request(request)
    result_json = execute_python(
        request["source"],
        request["input"],
        broker=broker,
        platform_client_path=platform_client_path,
        pipe_reader=pipe_reader,
        pipe_writer=pipe_writer,
    )
    return result_json, broker is not None


def main(argv: list[str] | None = None) -> int:
    args = sys.argv[1:] if argv is None else argv
    if len(args) != 1 or args[0] != DEFAULT_REQUEST_PATH:
        sys.stderr.write("Code launcher accepts only the fixed prepared request path\n")
        return 2
    sys.stdout.flush()
    sys.stderr.flush()
    saved_out_fd = -1
    saved_in_fd = -1
    devnull_fd = -1
    private_out: Any = None
    private_in: Any = None
    try:
        saved_out_fd = os.dup(1)
        saved_in_fd = os.dup(0)
        os.set_inheritable(saved_out_fd, False)
        os.set_inheritable(saved_in_fd, False)
        private_out = os.fdopen(saved_out_fd, "wb", buffering=0, closefd=False)
        private_in = os.fdopen(saved_in_fd, "rb", buffering=0, closefd=False)
        devnull_fd = os.open(os.devnull, os.O_RDONLY | os.O_CLOEXEC)
        # Point OS fd 1 at stderr and fd 0 at /dev/null so ordinary prints and reads
        # (os.write(1, ...), sys.__stdout__) cannot disturb the envelope or the frames.
        # This guards against accident only: the saved pipes are open file descriptors in
        # this process, and the container is the isolation boundary, not this adapter.
        os.dup2(2, 1)
        os.dup2(devnull_fd, 0)
        os.close(devnull_fd)
        devnull_fd = -1
        request = _read_request_file(Path(args[0]))
        result_json, is_brokered = execute_python_request(
            request,
            pipe_reader=private_in,
            pipe_writer=private_out,
        )
        if is_brokered:
            _write_result_file(Path(DEFAULT_RESULT_PATH), result_json)
        else:
            _write_exact(private_out, f'{{"revision":1,"result":{result_json}}}\n'.encode("utf-8"))
        return 0
    except NativeExecutionError as exc:
        sys.stderr.write(f"{exc}\n")
        return 1
    except UserCodeError as exc:
        sys.stderr.write(f"{exc}\n")
        return 1
    except SystemExit:
        # Code that calls exit() ends without a result, which is a failure.
        sys.stderr.write("Code exited without returning a result\n")
        return 1
    except Exception:
        sys.stderr.write("Native Python execution failed\n")
        return 1
    finally:
        if devnull_fd >= 0:
            os.close(devnull_fd)
        if saved_out_fd >= 0:
            try:
                os.dup2(saved_out_fd, 1)
            except OSError:
                pass
        if saved_in_fd >= 0:
            try:
                os.dup2(saved_in_fd, 0)
            except OSError:
                pass
        if private_out is not None:
            private_out.close()
        if private_in is not None:
            private_in.close()
        if saved_out_fd >= 0:
            os.close(saved_out_fd)
        if saved_in_fd >= 0:
            os.close(saved_in_fd)


if __name__ == "__main__":
    raise SystemExit(main())

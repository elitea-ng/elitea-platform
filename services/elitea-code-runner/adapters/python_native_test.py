#!/usr/bin/env python3
"""Unit tests for python_native.py."""

from __future__ import annotations

import io
import json
import os
from pathlib import Path
import struct
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import platform_client as pc  # noqa: E402
import python_native as pn  # noqa: E402


class PythonNativeTests(unittest.TestCase):
    def test_trailing_expression_and_state_bindings(self) -> None:
        raw, brokered = pn.execute_python_request(
            {
                "revision": 1,
                "language": "python",
                "source": (
                    "assert elitea_state == alita_state\n"
                    "alita_state['extra'] = 1\n"
                    "assert 'extra' not in elitea_state\n"
                    "x = elitea_state['value'] * 2\n"
                    "{'doubled': x, 'name': elitea_state['name']}\n"
                ),
                "input": {"value": 21, "name": "ok"},
            }
        )
        self.assertFalse(brokered)
        self.assertEqual(json.loads(raw), {"doubled": 42, "name": "ok"})

    def test_no_trailing_expression_returns_null(self) -> None:
        raw, _ = pn.execute_python_request(
            {
                "revision": 1,
                "language": "python",
                "source": "x = elitea_state['a'] + 1\n",
                "input": {"a": 5},
            }
        )
        self.assertEqual(raw, "null")

    def test_top_level_await_and_trailing_await_expression(self) -> None:
        raw, _ = pn.execute_python_request(
            {
                "revision": 1,
                "language": "python",
                "source": (
                    "import asyncio\n"
                    "async def double(v):\n"
                    "    await asyncio.sleep(0)\n"
                    "    return v * 2\n"
                    "base = await double(elitea_state['n'])\n"
                    "await double(base)\n"
                ),
                "input": {"n": 7},
            }
        )
        self.assertEqual(json.loads(raw), 28)

    def test_stdout_redirected_to_stderr_reserves_stdout_for_envelope(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            req_path = Path(tmp) / ".elitea-code.json"
            req_path.write_text(
                json.dumps(
                    {
                        "revision": 1,
                        "language": "python",
                        "source": "print('noise-on-print')\n{'ok': True}\n",
                        "input": {},
                    }
                ),
                encoding="utf-8",
            )
            script = (
                "import sys; sys.path.insert(0, "
                + repr(str(Path(__file__).resolve().parent))
                + "); import python_native as pn; "
                "pn.DEFAULT_REQUEST_PATH = "
                + repr(str(req_path))
                + "; raise SystemExit(pn.main(["
                + repr(str(req_path))
                + "]))"
            )
            proc = subprocess.run(
                [sys.executable, "-c", script],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertEqual(proc.stdout, '{"revision":1,"result":{"ok":true}}\n')
            self.assertIn("noise-on-print", proc.stderr)

    def test_256_kib_result_cap_and_nan_rejection(self) -> None:
        exact_payload = "a" * (pn.MAX_RESULT_BYTES - 2)
        raw, _ = pn.execute_python_request(
            {
                "revision": 1,
                "language": "python",
                "source": "elitea_state['s']\n",
                "input": {"s": exact_payload},
            }
        )
        self.assertEqual(len(raw.encode("utf-8")), pn.MAX_RESULT_BYTES)

        with self.assertRaises(pn.NativeExecutionError):
            pn.execute_python_request(
                {
                    "revision": 1,
                    "language": "python",
                    "source": "elitea_state['s']\n",
                    "input": {"s": exact_payload + "x"},
                }
            )

        for bad_expr in ("float('nan')", "float('inf')", "{'x': float('-inf')}"):
            with self.assertRaises(pn.NativeExecutionError):
                pn.execute_python_request(
                    {
                        "revision": 1,
                        "language": "python",
                        "source": bad_expr + "\n",
                        "input": {},
                    }
                )

    def test_micropip_noop_shim_never_performs_network_io(self) -> None:
        raw, _ = pn.execute_python_request(
            {
                "revision": 1,
                "language": "python",
                "source": (
                    "import micropip\n"
                    "res = await micropip.install('demo==1.0.0')\n"
                    "{'res': res}\n"
                ),
                "input": {},
            }
        )
        self.assertEqual(json.loads(raw), {"res": None})

    def test_rev5_platform_bridge_and_atomic_0600_result_file(self) -> None:
        class FakePipeWriter(io.BytesIO):
            def __init__(self, reader: io.BytesIO) -> None:
                super().__init__()
                self.reader = reader
                self.requests: list[dict[str, object]] = []

            def write(self, data: bytes | bytearray | memoryview) -> int:  # type: ignore[override]
                raw = bytes(data)
                head_len, body_len = struct.unpack(">II", raw[:8])
                req_header = json.loads(raw[8 : 8 + head_len].decode("utf-8"))
                self.requests.append(req_header)
                self.assert_body_len = body_len
                reply_frame = pc.encode_frame(
                    {
                        "revision": 1,
                        "sequence": req_header["sequence"],
                        "status": "ok",
                        "result": {"login": "tester"},
                        "receipt": {
                            "effect_id": "a" * 64,
                            "call_sha256": "b" * 64,
                            "state": "committed",
                        },
                    },
                    reply=True,
                )
                pos = self.reader.tell()
                self.reader.seek(0, io.SEEK_END)
                self.reader.write(reply_frame)
                self.reader.seek(pos)
                return len(raw)

        reader = io.BytesIO()
        writer = FakePipeWriter(reader)
        client_path = Path(__file__).resolve().parent / "platform_client.py"
        request = {
            "revision": 5,
            "language": "python",
            "source": (
                "assert elitea_client is alita_client\n"
                "user = await elitea_client.get_user_data()\n"
                "{'user': user}\n"
            ),
            "input": {},
            "platform_client": {
                "revision": 1,
                "policy_sha256": "c" * 64,
                "max_calls": 4,
                "max_total_bytes": 1024 * 1024,
            },
        }
        result_json, is_brokered = pn.execute_python_request(
            request,
            platform_client_path=client_path,
            pipe_reader=reader,
            pipe_writer=writer,
        )
        self.assertTrue(is_brokered)
        self.assertEqual(json.loads(result_json), {"user": {"login": "tester"}})
        self.assertEqual(len(writer.requests), 1)
        self.assertEqual(writer.requests[0]["operation"], "user_get")

        with tempfile.TemporaryDirectory() as tmp:
            res_path = Path(tmp) / ".elitea-code-result"
            pn._write_result_file(res_path, result_json)
            self.assertEqual(res_path.lstat().st_mode & 0o777, 0o600)
            self.assertEqual(
                json.loads(res_path.read_text(encoding="utf-8")),
                {"revision": 1, "result": {"user": {"login": "tester"}}},
            )
            with self.assertRaises(pn.NativeExecutionError):
                pn._write_result_file(res_path, result_json)

    def test_validation_rejects_downgrades_and_invalid_revisions(self) -> None:
        digest = "d" * 64
        for bad in (
            {"revision": 1, "language": "python", "source": "1", "input": {}, "dependency_bundle_sha256": digest},
            {"revision": 2, "language": "python", "source": "1", "input": {}},
            {"revision": 3, "language": "python", "source": "1", "input": {}},
            {"revision": 6, "language": "python", "source": "1", "input": {}},
            {"revision": 1, "language": "javascript", "source": "1", "input": {}},
            {"revision": 1, "language": "python", "source": "a\x00b", "input": {}},
            {"revision": 1, "language": "python", "source": "1", "input": [1, 2]},
        ):
            with self.assertRaises(pn.NativeExecutionError):
                pn.execute_python_request(bad)

        # Valid rev 2 and rev 4 requests pass validation.
        raw, _ = pn.execute_python_request(
            {
                "revision": 2,
                "language": "python",
                "source": "elitea_state['v'] + 1\n",
                "input": {"v": 9},
                "dependency_bundle_sha256": digest,
            }
        )
        self.assertEqual(json.loads(raw), 10)
        raw4, _ = pn.execute_python_request(
            {
                "revision": 4,
                "language": "python",
                "source": "{'ok': True}\n",
                "input": {},
                "workspace": {
                    "revision": 1,
                    "selection": {
                        "toolkit_id": 7,
                        "toolkit_reference_sha256": "a" * 64,
                        "repository_id": "repo",
                        "commit": "b" * 40,
                        "mode": "read",
                        "include": ["src"],
                    },
                    "manifest_sha256": "c" * 64,
                    "policy_sha256": "d" * 64,
                },
            }
        )
        self.assertEqual(json.loads(raw4), {"ok": True})

    def test_os_fd1_and_dunder_stdout_isolation(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            req_path = Path(tmp) / ".elitea-code.json"
            req_path.write_text(
                json.dumps(
                    {
                        "revision": 1,
                        "language": "python",
                        "source": (
                            "import os, sys\n"
                            "os.write(1, b'{\"revision\":1,\"result\":\"forged\"}\\n')\n"
                            "sys.__stdout__.write('dunder-noise\\n')\n"
                            "'real'\n"
                        ),
                        "input": {},
                    }
                ),
                encoding="utf-8",
            )
            script = (
                "import sys; sys.path.insert(0, "
                + repr(str(Path(__file__).resolve().parent))
                + "); import python_native as pn; "
                "pn.DEFAULT_REQUEST_PATH = "
                + repr(str(req_path))
                + "; raise SystemExit(pn.main(["
                + repr(str(req_path))
                + "]))"
            )
            proc = subprocess.run(
                [sys.executable, "-c", script],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertEqual(proc.stdout, '{"revision":1,"result":"real"}\n')
            self.assertIn("forged", proc.stderr)
            self.assertIn("dunder-noise", proc.stderr)

    def test_unknown_request_key_tail_sentinel_and_pipe_busy_latch(self) -> None:
        with self.assertRaises(pn.NativeExecutionError):
            pn.execute_python_request(
                {
                    "revision": 1,
                    "language": "python",
                    "source": "1",
                    "input": {},
                    "unexpected_key": True,
                }
            )

        # Without a trailing expression, mutating __elitea_native_result__ must not leak a return value.
        raw, _ = pn.execute_python_request(
            {
                "revision": 1,
                "language": "python",
                "source": "globals()['__elitea_native_result__'] = 'spoof'\n",
                "input": {},
            }
        )
        self.assertEqual(raw, "null")

        # Malformed request header in pipe exchange still latches `unknown = True`.
        exchange = pn._make_pipe_exchange(io.BytesIO(), io.BytesIO())
        bad_header = b"{not-json"
        bad_frame = struct.pack(">II", len(bad_header), 0) + bad_header
        ok_header = b'{"revision":1}'
        ok_frame = struct.pack(">II", len(ok_header), 0) + ok_header
        import asyncio

        with self.assertRaises(ValueError):
            asyncio.run(exchange(bad_frame))
        with self.assertRaises(pn.NativeExecutionError) as ctx:
            asyncio.run(exchange(ok_frame))
        self.assertIn("observation_unknown", str(ctx.exception))


    def _run_main(self, source: str) -> subprocess.CompletedProcess[str]:
        with tempfile.TemporaryDirectory() as tmp:
            req_path = Path(tmp) / ".elitea-code.json"
            req_path.write_text(
                json.dumps(
                    {"revision": 1, "language": "python", "source": source, "input": {}}
                ),
                encoding="utf-8",
            )
            script = (
                "import sys; sys.path.insert(0, "
                + repr(str(Path(__file__).resolve().parent))
                + "); import python_native as pn; "
                "pn.DEFAULT_REQUEST_PATH = "
                + repr(str(req_path))
                + "; raise SystemExit(pn.main(["
                + repr(str(req_path))
                + "]))"
            )
            return subprocess.run(
                [sys.executable, "-c", script],
                capture_output=True,
                text=True,
                check=False,
            )

    def _result(self, source: str) -> object:
        raw, _ = pn.execute_python_request(
            {"revision": 1, "language": "python", "source": source, "input": {}}
        )
        return json.loads(raw)

    def test_last_expression_ending_with_semicolon_gives_no_result(self) -> None:
        self.assertIsNone(self._result("x = 5\nx;\n"))
        self.assertIsNone(self._result("x = 5\nx ;  # note\n\n# more\n\n"))
        self.assertIsNone(self._result("x = 1; x;"))
        # Without the semicolon, or with it only inside a string or comment, the value returns.
        self.assertEqual(self._result("x = 5\nx\n"), 5)
        self.assertEqual(self._result("'a;'\n"), "a;")
        self.assertEqual(self._result("x = 7\nx  # done;\n"), 7)
        self.assertEqual(self._result("x = 3; x\n"), 3)

    def test_sys_exit_is_a_failure_without_a_result(self) -> None:
        for source in ("import sys\nsys.exit(0)\n", "exit()\n"):
            proc = self._run_main(source)
            self.assertEqual(proc.returncode, 1, proc.stderr)
            self.assertEqual(proc.stdout, "")
            self.assertIn("exited without returning a result", proc.stderr)

    def test_author_sees_the_traceback_of_their_own_error(self) -> None:
        proc = self._run_main("def f():\n    raise ValueError('boom')\nf()\n")
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(proc.stdout, "")
        self.assertIn("ValueError: boom", proc.stderr)
        self.assertIn("<code_node>", proc.stderr)
        # Frames of the adapter itself are not part of what the author sees.
        self.assertNotIn("python_native.py", proc.stderr)

    def test_syntax_error_is_shown_to_the_author(self) -> None:
        proc = self._run_main("x = (\n")
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(proc.stdout, "")
        self.assertIn("SyntaxError", proc.stderr)
        self.assertNotIn("python_native.py", proc.stderr)

    def test_awaiting_node_error_shows_only_code_node_frames(self) -> None:
        proc = self._run_main("import asyncio\nasync def f():\n    raise ValueError('boom')\nawait f()\n")
        self.assertEqual(proc.returncode, 1)
        self.assertIn("ValueError: boom", proc.stderr)
        self.assertIn("<code_node>", proc.stderr)
        self.assertNotIn("asyncio", proc.stderr.replace("import asyncio", ""))
        self.assertNotIn("runners.py", proc.stderr)

    def test_size_limit_applies_to_the_result_not_its_envelope(self) -> None:
        payload = json.dumps("a" * (pn.MAX_RESULT_BYTES - 2))
        self.assertEqual(len(payload.encode("utf-8")), pn.MAX_RESULT_BYTES)
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / ".elitea-code-result"
            pn._write_result_file(target, payload)
            self.assertEqual(target.read_text(encoding="utf-8"), '{"revision":1,"result":' + payload + "}")


if __name__ == "__main__":
    unittest.main()

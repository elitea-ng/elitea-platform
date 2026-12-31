"""Load mode of the mock model (ADR-0074 S0a): off by default, a paced stream when on.

The server runs for real on a loopback port, so the tests read what a client
reads: SSE chunks, their pacing and `/__stats`. The mode is a module constant
(read once from the environment at start), so a test switches it by patching
the constant, not by setting a variable after import.
"""
import http.client
import json
import os
import subprocess
import sys
import threading
import time
import unittest
from http.server import ThreadingHTTPServer
from unittest import mock

import server

TOOLS = [{"type": "function", "function": {"name": "mock_tool_status", "parameters": {"type": "object"}}}]


def _body(user: str = "hello", tools=None, extra=None, stream=True) -> dict:
    body = {"model": "vllm/LOAD", "stream": stream, "messages": [{"role": "user", "content": user}]}
    if tools:
        body["tools"] = tools
    if extra:
        body["messages"] = body["messages"] + extra
    return body


class _Running:
    """The mock on an ephemeral loopback port, in a thread."""

    def __enter__(self):
        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), server.Handler)
        self.httpd.daemon_threads = True
        # A client that leaves mid-stream ends its connection with a reset; the
        # default prints a traceback for it, which is noise in a test log.
        self.httpd.handle_error = lambda request, client_address: None
        self.port = self.httpd.server_address[1]
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()
        return self

    def __exit__(self, *exc):
        self.httpd.shutdown()
        self.httpd.server_close()

    def call(self, method: str, path: str, body=None):
        connection = http.client.HTTPConnection("127.0.0.1", self.port, timeout=30)
        data = json.dumps(body).encode() if body is not None else None
        connection.request(method, path, data, {"Content-Type": "application/json"} if data else {})
        response = connection.getresponse()
        raw = response.read()
        connection.close()
        return response.status, json.loads(raw)

    def stream(self, body: dict):
        """(chunks, seconds): every decoded `data:` event, and the time the stream took."""
        connection = http.client.HTTPConnection("127.0.0.1", self.port, timeout=30)
        started = time.monotonic()
        connection.request("POST", "/v1/chat/completions", json.dumps(body).encode(),
                           {"Content-Type": "application/json"})
        response = connection.getresponse()
        events = []
        for line in response:
            line = line.decode().strip()
            if line.startswith("data:") and line != "data: [DONE]":
                events.append(json.loads(line[5:]))
        elapsed = time.monotonic() - started
        connection.close()
        return events, elapsed


def _content_chunks(events):
    return [e for e in events if e.get("choices") and e["choices"][0]["delta"].get("content")]


class LoadModeOffTest(unittest.TestCase):
    def test_off_unless_the_variable_is_exactly_one(self):
        # A fresh interpreter per value: the constant is read once at import.
        here = os.path.dirname(os.path.abspath(__file__))

        def load_mode(value):
            env = {k: v for k, v in os.environ.items() if not k.startswith("MOCK_LLM_")}
            if value is not None:
                env["MOCK_LLM_LOAD"] = value
            return subprocess.run([sys.executable, "-c", "import server; print(server.LOAD_MODE)"], env=env,
                                  capture_output=True, text=True, cwd=here, check=True).stdout.strip()

        for value in (None, "", "0", "true", "yes"):
            self.assertEqual(load_mode(value), "False", f"MOCK_LLM_LOAD={value!r}")
        self.assertEqual(load_mode("1"), "True")

    def test_with_it_off_the_echo_and_the_journal_are_what_they_were(self):
        server._JOURNAL.clear()
        with mock.patch.object(server, "LOAD_MODE", False), _Running() as running:
            events, _ = running.stream(_body("hello there"))
            text = "".join(e["choices"][0]["delta"].get("content", "") for e in events if e.get("choices"))
            self.assertEqual(text.strip(), "MOCK: hello there")
            status, journal = running.call("GET", "/__journal")
            self.assertEqual(status, 200)
            self.assertEqual(journal["count"], 1)
            self.assertEqual(journal["data"][0]["mode"], "echo")
            _, stats = running.call("GET", "/__stats")
            self.assertFalse(stats["load_mode"])
            self.assertEqual(stats["requests"], 0)
            self.assertEqual(stats["peak_open_streams"], 0)


class LoadModeOnTest(unittest.TestCase):
    def setUp(self):
        server._JOURNAL.clear()
        server._load_reset()
        patches = [
            mock.patch.object(server, "LOAD_MODE", True),
            mock.patch.object(server, "LOAD_TOKENS_PER_SECOND", 100.0),
            mock.patch.object(server, "LOAD_TURN_SECONDS", 1.0),
            mock.patch.object(server, "LOAD_TOOL_EVERY", 3),
        ]
        for patch in patches:
            patch.start()
            self.addCleanup(patch.stop)

    def test_one_stream_holds_the_stated_rate_and_length(self):
        with _Running() as running:
            events, elapsed = running.stream(_body())
        chunks = _content_chunks(events)
        # One SSE chunk per token, 100 tokens a second for 1 second.
        self.assertEqual(len(chunks), 100)
        # Pacing never runs ahead of the promise; a busy machine may be late,
        # so the upper bound is generous.
        self.assertGreaterEqual(elapsed, 0.95, msg=f"the turn took {elapsed:.2f}s")
        self.assertLessEqual(elapsed, 2.0, msg=f"the turn took {elapsed:.2f}s")
        self.assertEqual(events[-1]["choices"][0]["finish_reason"], "stop")
        self.assertEqual(events[-1]["usage"]["completion_tokens"], 100)

    def test_every_third_new_turn_is_a_tool_call_and_then_text(self):
        with mock.patch.object(server, "LOAD_TURN_SECONDS", 0.1), _Running() as running:
            kinds = []
            for _ in range(6):
                events, _ = running.stream(_body(tools=TOOLS))
                call = [e for e in events if e.get("choices") and e["choices"][0]["delta"].get("tool_calls")]
                kinds.append("tool" if call else "text")
                if call:
                    self.assertEqual(call[0]["choices"][0]["delta"]["tool_calls"][0]["function"]["name"],
                                     "mock_tool_status")
                    self.assertEqual(events[-1]["choices"][0]["finish_reason"], "tool_calls")
            self.assertEqual(kinds, ["text", "text", "tool", "text", "text", "tool"])

            # The request that carries the tool result is the text after it, and
            # it does not count as a new turn.
            result = [
                {"role": "assistant", "content": None, "tool_calls": [{"id": "c", "type": "function",
                 "function": {"name": "mock_tool_status", "arguments": "{}"}}]},
                {"role": "tool", "tool_call_id": "c", "content": "{}"},
            ]
            events, _ = running.stream(_body(tools=TOOLS, extra=result))
            self.assertTrue(_content_chunks(events))
            self.assertFalse([e for e in events if e.get("choices") and e["choices"][0]["delta"].get("tool_calls")])
            _, stats = running.call("GET", "/__stats")
            self.assertEqual(stats["tool_turns"], 2)
            self.assertEqual(stats["text_turns"], 5)

    def test_a_tool_turn_without_the_tool_offered_is_text(self):
        with mock.patch.object(server, "LOAD_TURN_SECONDS", 0.1), _Running() as running:
            for _ in range(3):
                events, _ = running.stream(_body())
                self.assertTrue(_content_chunks(events))
                self.assertFalse([e for e in events if e.get("choices") and e["choices"][0]["delta"].get("tool_calls")])

    def test_stats_count_requests_and_the_peak_of_open_streams(self):
        with mock.patch.object(server, "LOAD_TURN_SECONDS", 3), _Running() as running:
            threads = [threading.Thread(target=running.stream, args=(_body(),)) for _ in range(8)]
            for thread in threads:
                thread.start()
            # Wait until all eight are open (a slow machine starts them late)
            # rather than for a fixed time; the turn is long enough to wait in.
            deadline = time.monotonic() + 2
            midway = {"open_streams": 0}
            while time.monotonic() < deadline and midway["open_streams"] < 8:
                time.sleep(0.02)
                _, midway = running.call("GET", "/__stats")
            self.assertEqual(midway["open_streams"], 8)
            for thread in threads:
                thread.join()
            _, stats = running.call("GET", "/__stats")
            self.assertTrue(stats["load_mode"])
            self.assertEqual(stats["requests"], 8)
            self.assertEqual(stats["open_streams"], 0)
            self.assertEqual(stats["peak_open_streams"], 8)
            self.assertEqual(stats["completed_streams"], 8)
            self.assertEqual(stats["aborted_streams"], 0)
            _, reset = running.call("DELETE", "/__stats")
            self.assertEqual(reset["requests"], 0)
            self.assertEqual(reset["peak_open_streams"], 0)

    def test_the_journal_stays_empty(self):
        with mock.patch.object(server, "LOAD_TURN_SECONDS", 0.1), _Running() as running:
            for _ in range(4):
                running.stream(_body(tools=TOOLS))
            running.call("POST", "/v1/chat/completions", _body(stream=False))
            _, journal = running.call("GET", "/__journal")
        self.assertEqual(journal["count"], 0)
        self.assertEqual(server._JOURNAL, [])

    def test_a_client_that_leaves_is_counted_as_aborted(self):
        with _Running() as running:
            connection = http.client.HTTPConnection("127.0.0.1", running.port, timeout=30)
            connection.request("POST", "/v1/chat/completions", json.dumps(_body()).encode(),
                               {"Content-Type": "application/json"})
            response = connection.getresponse()
            response.fp.readline()
            connection.close()
            deadline = time.monotonic() + 5
            while time.monotonic() < deadline:
                _, stats = running.call("GET", "/__stats")
                if stats["open_streams"] == 0:
                    break
                time.sleep(0.05)
            self.assertEqual(stats["open_streams"], 0)
            self.assertEqual(stats["aborted_streams"], 1)


if __name__ == "__main__":
    unittest.main()

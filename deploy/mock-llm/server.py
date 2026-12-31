"""Deterministic OpenAI-compatible mock upstream for the standalone stack.

Why vendored rather than a pulled image: the acceptance test has to be
byte-predictable and offline, and the stack already builds two images from
source. Standard library only — no pip install, no network at build or run time.

What it serves, which is exactly what bifrost's vLLM provider asks for:

  POST /v1/chat/completions   streaming (SSE) and unary
  POST /v1/embeddings         deterministic vectors for the index plane (#93)
  POST /v1/audio/speech       a WAV tone as long as the text (voice read-aloud)
  POST /v1/audio/transcriptions  a fixed transcript (voice dictation)
  GET  /v1/models             so a model list through the gateway is not empty
  GET  /healthz               for the compose healthcheck

It also serves a tiny TOOL API, so an `openapi` TOOLKIT can point at this same
process and a test can prove SERVER-SIDE that an agent actually invoked it:

  GET  /tool/openapi.json     the OpenAPI 3.0.3 document for the two routes below
  GET  /tool/status           read-only; returns a fixed document
  POST /tool/items            effectful; returns a fixed creation receipt

It keeps TWO REQUEST JOURNALS, and serves both (issue #470 for the first):

  GET    /__journal           the recorded MODEL requests, newest last
  DELETE /__journal           empty it
  GET    /tool/__journal      the recorded TOOL calls, newest last
  DELETE /tool/__journal      empty it
  GET    /__stats             counts of the LOAD MODE below (requests, open
                              streams, peak open streams)
  DELETE /__stats             reset them

LOAD MODE (`MOCK_LLM_LOAD=1`, off by default; see "Load mode" before the
handler): a load-test shape for chat completions, instead of the echo. It is off
unless the variable is exactly `1`, and with it off no code of it runs.

Two journals rather than one because the questions are different and the
windows are different: "which model did the gateway ask" is answered by the
first, "did the agent run this tool" only by the second, and a spec bounding
one window must not erase the other's evidence.

Each MODEL entry also records the SYSTEM prompt the request carried, because
that is the only observable for anything the runtime does to the instructions
(agent-variable substitution, above all): the reply echoes the last USER
message and can never show it.

The journal is the only place a test can read what the gateway actually put on
the wire. A vector width does not identify a model, and a 200 does not prove
which project's credential resolved. The journal records both: the model name
as it arrived, and a label for the credential the gateway sent. Seed a
different mock key per project and that label names the project the gateway
resolved.

The journal holds no secret. A credential that starts with the literal prefix
`mock-key-` is recorded as it is, because the seed script writes that prefix
and the value is not a secret. Any other credential is recorded as a SHA-256
prefix, so a real key can never reach the journal even if an operator points a
real credential at this mock.

The reply is an echo of the last user message, prefixed, so a test can assert
on content it supplied rather than on a fixed string that could also come from
a cached or misrouted response.

PER-REQUEST MODES, SELECTED BY THE PROMPT (see `_script_for`):

  [[mock:ask_user]]   answer with a CALL to the runtime's `ask_user` internal
                      tool instead of with text, then — once the tool result
                      comes back — with a normal answer quoting it.
  [[mock:continuation_exhaust]] emit five bounded partial segments, each ending at its output limit.
  [[mock:continuation_repair]]
                      truncate one answer, reject one boundary, then repair it.
                      Continuation fragments preserve exact whitespace.
                      Add [[mock:repair_slow]] to delay repair chunks for crash tests.
  [[mock:large_tool_input]] emit a fixed 48 KB lookup_record argument for delivery-limit tests.
  [[mock:http_400]], [[mock:http_401]], [[mock:http_402]], [[mock:http_429]],
#                      [[mock:http_503]] return synthetic provider errors.
  [[mock:incomplete_stream]] end after partial text without a terminal model event.
  [[mock:stream_error]] emit partial text followed by a provider error event.
  [[mock:wrong_model]] emit a Responses start event with the wrong model identity.
  [[mock:request_growth]] emit a bounded 512 KiB output-limited continuation prefix.
  [[mock:cached_usage]] report fixed cache and reasoning usage for accounting tests.
  [[mock:pipeline_draft]] answer a Build with AI pipeline draft with a fixed, valid
                      pipeline of one llm node that reads one project secret
                      (`PIPELINE_DRAFT_REPLY`), so the browser journey can
                      review, accept and apply it. The project must hold the
                      secret `autotest_draft_secret`.
  [[mock:console_answer]]
                      answer with a fixed text that carries an outside image, an outside link,
                      an HTML image and a link to a console page (the console assistant's
                      panel draws only the last one as a link).
  [[mock:slow]]       stream a long, scripted reply one word at a time with a
                      per-chunk delay, so a test can act while the turn is
                      still open (press Stop, navigate away, drop the stream).
  [[mock:call_tool <operationId>]]
                      answer with a CALL to that operation of an attached
                      toolkit, then — once the tool result comes back — with a
                      normal answer quoting it verbatim and ending in
                      CALL_TOOL_SENTINEL.
  [[mock:call_tool <toolName> {"json": "arguments"}]]
                      the same, with ARGUMENTS. A tool whose schema declares a
                      required field cannot be called with the empty object the
                      short form sends: a nested Elitea agent is exposed to the
                      model as a tool that requires a non-empty `task`, and the
                      runtime refuses a call without one before any child runs.
                      So the delegation journeys name the tool AND the task,
                      and the child then answers the task as an ordinary
                      request of its own — which is what makes a sub-agent hop
                      observable without a model that decides to delegate.

The marker travels in the PROMPT and nowhere else, and that is the whole point.
An environment variable or a control endpoint would be process-wide: one mock
serves every spec in the `chat-stream` project, so a mode armed by one spec
would also be armed for whatever other spec happened to be streaming at that
moment — coupling specs that share nothing else and making a failure depend on
the order they ran in. A marker in the prompt is scoped to the ONE request that
carries it, needs no setup and no teardown, and leaves the default (echo)
behaviour of every other request untouched.

It is reached as a vLLM-class credential, not an OpenAI one, and that is not
cosmetic: internal/account/account.go:235 sets AllowPrivateNetwork only for
schemas.VLLM and schemas.Ollama, and only when GATEWAY_EGRESS_ALLOWLIST is
non-empty. An `open_ai` credential pointing at this service would be refused by
bifrost's SSRF-safe dialer no matter what the allowlist says — the guard that
stops a tenant steering the gateway into the cluster.
"""

from __future__ import annotations

import base64
import binascii
import hashlib
import json
import math
import os
import re
import struct
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import NamedTuple

PORT = int(os.environ.get("MOCK_LLM_PORT", "8090"))
# The bind host: every address in its container (compose); the native CI stack sets its own
# loopback address, because a process there must never listen on the pod's network address.
HOST = os.environ.get("MOCK_LLM_HOST", "0.0.0.0")
MODEL = os.environ.get("MOCK_LLM_MODEL", "E2E-MOCK-MODEL")
EMBEDDING_MODEL = os.environ.get("MOCK_LLM_EMBEDDING_MODEL", "E2E-MOCK-EMBEDDING")
# 1536 because that is the width every embedding artefact in this workspace is
# already cut to — `elitea-sdk/tests/tools/index/fixtures/rag_corpus_embeddings.sql`
# (text-embedding-ada-002) stores 1536-element vectors — so a corpus dumped by
# the SDK's own fixtures and one produced here are dimensionally interchangeable.
# Nothing in the platform PINS a width: elitea-vector creates one Qdrant
# collection per embedding space (model slug and dimension) on demand, so any
# consistent width is accepted, and a width that changes under one model
# surfaces as a refused write to that space, not as a silent mix. Overridable so a test can prove the
# width actually travels end to end rather than being assumed.
EMBEDDING_DIMENSIONS = int(os.environ.get("MOCK_LLM_EMBEDDING_DIMENSIONS", "1536"))
MAX_EMBEDDING_DIMENSIONS = 4096
MAX_EMBEDDING_INPUTS = 2048
IMAGE_MODEL = os.environ.get("MOCK_LLM_IMAGE_MODEL", "E2E-MOCK-IMAGE-MODEL")
MAX_IMAGE_COUNT = 4
# A byte-minimal, valid 1x1 transparent PNG. The imagegen toolkit (#864) only
# needs SOMETHING it can decode and write to the artifact bucket — this route
# is not testing image codecs, it is testing that generate_image/edit_image
# reach the gateway's images API and land a real object in the bucket.
TINY_PNG_B64 = (
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk"
    "+A8AAQUBAScY42YAAAAASUVORK5CYII="
)
PREFIX = os.environ.get("MOCK_LLM_PREFIX", "MOCK:")
# Per-chunk delay, default 0 (fast). The chat streaming journey sets it so that
# "a token rendered before the turn finished" is a DETERMINISTIC observation
# rather than a race against a reply that arrives in one paint: with no delay
# every chunk lands within a few milliseconds and a browser can legitimately
# show the finished answer without ever painting a partial one, which would
# make an incremental assertion flaky rather than wrong.
CHUNK_DELAY_SECONDS = float(os.environ.get("MOCK_LLM_CHUNK_DELAY_MS", "0")) / 1000.0

# ── Per-request modes ────────────────────────────────────────────────────────
# Read the module docstring for WHY the selector is the prompt and not
# configuration. These constants are the wire contract between this file and
# `apps/elitea-web/e2e/streaming/chat.*.spec.ts`; changing one without the
# other leaves a spec waiting for a behaviour nothing produces.
SLOW_MARKER = "[[mock:slow]]"
PIPELINE_DRAFT_MARKER = "[[mock:pipeline_draft]]"
# The answer to a Build with AI pipeline draft (ADR-0037 amendment 1): the model's
# structured document, which the server turns into YAML. One llm node that reads
# one secret, so the review has one item to read and accept. Not a code node: a
# stack with no code sandbox, such as the browser journeys', refuses one. The Go test
# `TestTheMockModelsPipelineDraftReplyIsAValidDraft` reads this text from here and
# runs it through the real Build route, so it cannot drift from the validator.
PIPELINE_DRAFT_REPLY = r'''{"state":{"text":{"type":"str","value":"hello"},"summary":{"type":"str"}},"entry_point":"autotest_draft_probe","nodes":[{"id":"autotest_draft_probe","type":"llm","input":["text"],"input_mapping":{"system":{"type":"fixed","value":"Use the token {{secret.autotest_draft_secret}}."},"task":{"type":"fstring","value":"Text: {text}"},"chat_history":{"type":"fixed","value":[]}},"output":["summary"],"transition":"END"}]}'''
ASK_USER_MARKER = "[[mock:ask_user]]"
# `[[mock:console_answer]]` — answer with a fixed text that carries what a model led by
# outside text could write: an image and a link to another host, an HTML image, and a
# link to a page of the console. The console assistant's panel must draw only the last
# as a link (`apps/elitea-web/e2e/streaming/chat.console-assistant.spec.ts`). The hosts
# are reserved names (`.invalid`), so a request to one can only be the panel's fault.
CONSOLE_ANSWER_MARKER = "[[mock:console_answer]]"
CONSOLE_ANSWER_REPLY = (
    "Here is the chart ![chart](https://assistant-outside.invalid/chart.png) "
    "and the report [open the report](https://assistant-outside.invalid/report) "
    '<img src="https://assistant-outside.invalid/pixel.png"> '
    "and the page [Budgets](/console/budgets). CONSOLE_ANSWER_END"
)
# `[[mock:call_tool <operationId>]]` — answer with a CALL to one operation of
# the TOOL API this same process serves under /tool (see TOOL_* below), then —
# once the tool result comes back — with a normal answer quoting it.
#
# The operation name travels in the marker rather than being fixed, because the
# two toolkit journeys need different ones: a READ-ONLY GET, which the native
# runtime may execute, and an EFFECTFUL POST, which it pauses on. One mode with
# a parameter keeps the two specs on the same code path, so a break in the mode
# cannot pass one journey and fail the other for unrelated reasons.
CALL_TOOL_MARKER_PREFIX = "[[mock:call_tool "
CALL_TOOL_MARKER_SUFFIX = "]]"
# The arguments the scripted call carries when the marker names none.
#
# EMPTY IS THE RIGHT DEFAULT FOR A TOOLKIT OPERATION and the wrong one for a
# nested agent, which is why the marker takes an optional second field. Neither
# /tool operation declares a required parameter, and an argument their JSON
# Schema does not admit is refused by the runtime before any request is made
# (`additionalProperties: false`). A nested Elitea application is the opposite:
# it is presented to the model as a tool whose schema REQUIRES a non-empty
# `task` (services/elitea-worker-rust/src/agents/application_tools.rs, and the
# SDK's own `build_dynamic_application_schema`), so `{}` is refused as an
# invalid configuration and the whole turn dies before the child agent runs.
CALL_TOOL_DEFAULT_ARGUMENTS = "{}"
# The last word of the continuation reply, and the reason it exists: the
# stored assistant row is READABLE WHILE IT IS STILL BEING WRITTEN, and a tool
# result is long — the native runtime's blocked-call payload alone is ~700
# bytes. A journey that polls for something near the FRONT of that payload
# (the denial comment, the tool name) settles on a half-written row and then
# asserts against text that has not arrived yet; measured, that reported a
# missing `sensitive_tool_blocked` on a row that carried it a moment later.
# A sentinel at the very END is a settle signal that cannot be reached early,
# and it is the same trick SLOW_SENTINEL plays for the streaming journey.
CALL_TOOL_SENTINEL = "MOCKCALLTOOLEND"

# The slow reply's shape. The tail is a fixed, ordered word sequence so a
# truncated reply can be told from a complete one by CONTENT and not only by
# length: a reader that never sees SLOW_SENTINEL saw a stream that was cut
# short, whatever its byte count. Length alone would not discriminate — a
# shorter answer is also what a different prompt produces.
SLOW_CHUNKS = int(os.environ.get("MOCK_LLM_SLOW_CHUNKS", "80"))
SLOW_SENTINEL = "MOCKSTREAMEND"
# 250ms x 80 words ≈ 20s of open stream. Long enough that a browser test can
# observe a partial answer, click a control and read the store back before the
# turn would have finished on its own; short enough that a test which never
# cancels still terminates well inside a Playwright timeout.
SLOW_CHUNK_DELAY_SECONDS = (
    float(os.environ.get("MOCK_LLM_SLOW_CHUNK_DELAY_MS", "250")) / 1000.0
)

# The clarification the `[[mock:ask_user]]` script asks for.
#
# The shape is the one `AskUserRequest::from_arguments` admits and nothing
# wider (services/elitea-worker-rust/src/agents/internal_tools.rs): the
# arguments object may hold `questions` and no other key, and each question may
# hold only id/question/header/options/multi_select/allow_other. A stray key
# is InvalidInput, which the runtime surfaces as a failed turn rather than as a
# clarification — so this literal is deliberately minimal.
ASK_USER_TOOL_NAME = "ask_user"
ASK_USER_CALL_ID = "call_mock_ask_user_1"
ASK_USER_QUESTIONS = [
    {
        "id": "environment",
        "question": "Which environment should I target?",
        "header": "Environment",
        "options": [
            {"label": "Staging", "description": "the shared pre-production stack"},
            {"label": "Production", "description": "the live stack"},
        ],
        "multi_select": False,
        "allow_other": True,
    }
]
# ── The TOOL API (issue: toolkit-invocation coverage) ────────────────────────
#
# A second, tiny HTTP API served by this SAME process under /tool, so a real
# `openapi` TOOLKIT can point at it and a test can prove, SERVER-SIDE, that the
# agent runtime actually called the operation. The LLM journal above proves
# what the gateway put on the wire; it cannot prove that a TOOL ran, because a
# tool call happens between the worker and the tool's own host and never
# touches the model hop at all.
#
# It lives here rather than in a new service for the same reason the mock LLM
# is vendored: one more compose service is one more image to build, one more
# healthcheck to wait on and one more port to collide with, for a handler that
# is forty lines. The stack already builds this image and already publishes
# this port for the journal.
#
# TWO OPERATIONS, and the split is the whole point:
#
#   GET  /tool/status   read-only. `OpenApiOperation::is_read_only` is
#                       `matches!(method, GET | HEAD | OPTIONS)`
#                       (services/elitea-worker-rust/.../openapi/spec.rs), and
#                       the native runtime's direct-HITL replay admits an
#                       APPROVED call only when that is true.
#   POST /tool/items    effectful. The same runtime refuses an approved replay
#                       for it ("approved direct HITL replay remains closed for
#                       an effectful tool") and only ever produces the DENIED
#                       result, which is what chat.toolkit-hitl.spec.ts asserts.
#
# THE SERVERS URL IS HTTPS BY DEFAULT, and that is not cosmetic. The native
# Rust worker's OpenAPI client is `https_only()` and its base-URL parser
# refuses any other scheme (`parse_https_base`), so an `http://` server URL
# makes the whole TURN fail at toolset materialization rather than making one
# tool call fail. Overridable because the Python worker's SDK toolkit accepts
# `http://`, and a leg driven against that worker wants the reachable address.
TOOL_PATH_PREFIX = "/tool"
TOOL_BASE_URL = os.environ.get("MOCK_LLM_TOOL_BASE_URL", "https://llm-mock:8090/tool")
# The operation ids. `operationId` is what the worker names the ADK function
# after (`parse_operations`), what `selected_tools` filters on, and what the
# `[[mock:call_tool …]]` marker carries — one string, three consumers.
TOOL_STATUS_OPERATION = "mock_tool_status"
TOOL_CREATE_OPERATION = "mock_tool_create_item"
# Sentinels rather than bare "ok": a test asserting on the tool result has to
# be able to tell it from every other string in the transcript, including the
# echo of its own prompt.
TOOL_STATUS_SENTINEL = "MOCKTOOLSTATUS"
TOOL_CREATE_SENTINEL = "MOCKTOOLCREATED"
TOOL_STATUS_BODY = {"status": "ok", "sentinel": TOOL_STATUS_SENTINEL}
TOOL_CREATE_BODY = {"created": True, "sentinel": TOOL_CREATE_SENTINEL}
# Bounded like the LLM journal, and for the same reason.
MAX_TOOL_JOURNAL_ENTRIES = int(os.environ.get("MOCK_LLM_TOOL_JOURNAL_LIMIT", "500"))
# A tool request body is a scripted JSON object, never a batch of embeddings.
MAX_TOOL_BODY_BYTES = 64 << 10

# 16 MiB rather than 1: an embeddings batch is up to MAX_EMBEDDING_INPUTS
# token-id arrays, which is an order of magnitude larger than any chat body and
# would otherwise be rejected as "body too large" on the index path alone.
MAX_BODY_BYTES = 16 << 20
# The journal is bounded so a long soak run cannot grow the process without a
# limit. A test reads it after a few requests, so the oldest entries are the
# ones to drop.
MAX_JOURNAL_ENTRIES = int(os.environ.get("MOCK_LLM_JOURNAL_LIMIT", "500"))
# The prefix that marks a credential as a seeded mock value rather than a
# secret. Keep it in step with `seed-llm` in deploy/scripts/standalone-stack.sh.
MOCK_CREDENTIAL_PREFIX = "mock-key-"

_JOURNAL: list[dict] = []
_JOURNAL_LOCK = threading.Lock()
# The TOOL journal is SEPARATE from the LLM one on purpose. A test asserting
# "the agent called the tool" must not have to filter the model traffic out of
# its window, and — more importantly — `DELETE /__journal` must not silently
# erase the tool evidence a spec is about to read, nor the reverse.
_TOOL_JOURNAL: list[dict] = []
_TOOL_JOURNAL_LOCK = threading.Lock()


def _credential_label(authorization: str) -> str:
    """Name the credential the caller sent, without ever storing a secret.

    A seeded mock key is recorded as it is, because the test asserts on it and
    the value is public. Anything else becomes a digest prefix, which still
    tells two credentials apart but discloses nothing.
    """
    token = (authorization or "").strip()
    if token.lower().startswith("bearer "):
        token = token[7:].strip()
    if not token:
        return "none"
    if token.startswith(MOCK_CREDENTIAL_PREFIX):
        return token
    return "sha256:" + hashlib.sha256(token.encode()).hexdigest()[:16]


def _record(entry: dict) -> None:
    with _JOURNAL_LOCK:
        _JOURNAL.append(entry)
        if len(_JOURNAL) > MAX_JOURNAL_ENTRIES:
            del _JOURNAL[:-MAX_JOURNAL_ENTRIES]


def _record_tool(entry: dict) -> None:
    with _TOOL_JOURNAL_LOCK:
        _TOOL_JOURNAL.append(entry)
        if len(_TOOL_JOURNAL) > MAX_TOOL_JOURNAL_ENTRIES:
            del _TOOL_JOURNAL[:-MAX_TOOL_JOURNAL_ENTRIES]


# The platform's note of the date (issue 4932): one text part after the new
# message, or the same text at the end of a string the gateway joined. A model
# answers the message, so the mock reads the message without the note, and the
# journal records the notes apart (`platform_notes`), so a journey can assert
# the date the agent was told without every echo carrying it.
PLATFORM_NOTE_PREFIX = "[Platform note, not part of the message:"
_PLATFORM_NOTE_TAIL = re.compile(r"\s*\[Platform note, not part of the message: [^\]]*\]\s*$")


def _text_parts(message: dict) -> list[str]:
    content = message.get("content")
    if isinstance(content, str):
        return [content]
    if isinstance(content, list):
        return [
            part.get("text", "")
            for part in content
            if isinstance(part, dict) and part.get("type") == "text"
        ]
    return []


def _platform_notes(messages: list[dict]) -> list[str]:
    """Every platform note the request carried, in order."""
    notes: list[str] = []
    for message in messages or []:
        for text in _text_parts(message):
            if text.startswith(PLATFORM_NOTE_PREFIX):
                notes.append(text)
            else:
                tail = _PLATFORM_NOTE_TAIL.search(text)
                if tail:
                    notes.append(tail.group(0).strip())
    return notes


def _message_text(message: dict) -> str:
    """One message's text, whether it arrived as a string or as typed parts."""
    content = message.get("content")
    if isinstance(content, str):
        return _PLATFORM_NOTE_TAIL.sub("", content)
    # Multimodal content arrives as a list of typed parts.
    if isinstance(content, list):
        return " ".join(
            _PLATFORM_NOTE_TAIL.sub("", part.get("text", ""))
            for part in content
            if isinstance(part, dict)
            and part.get("type") == "text"
            and not part.get("text", "").startswith(PLATFORM_NOTE_PREFIX)
        ).strip()
    return ""


# The worker wraps every tool and retrieval result in this envelope before the
# model sees it (ADR-0043 decision 4, #1500): one `<untrusted source="...">`
# line, which may carry more header fields after `source` (the grammar's
# provenance fields, such as the step reference of ADR-0058 E7.5), the
# content, one `</untrusted>` line. The scripts quote a result to show WHICH
# result came back, so they quote the content inside the envelope. A result
# without the envelope (an older runtime) is quoted unchanged.
_UNTRUSTED_ENVELOPE = re.compile(
    r'\A<untrusted source="[^"\n]*"(?: [a-z_]+="[^"\n]*")*>\n(.*)\n</untrusted>\Z', re.DOTALL
)


def _tool_message_text(message: dict) -> str:
    """A tool result's text, without the worker's untrusted-content envelope."""
    text = _message_text(message)
    match = _UNTRUSTED_ENVELOPE.match(text)
    return match.group(1) if match else text


def _system_text(messages: list[dict]) -> str:
    """Every instruction message this request carried, joined by newline.

    The ONLY place a test can read what the runtime assembled as the system
    prompt. It matters because agent-variable substitution rewrites the system
    prompt and NOTHING else: the reply is an echo of the last USER message, so
    a journey asserting on the answer alone cannot tell a substituted `{{var}}`
    from an unsubstituted one — it would pass either way.

    `developer` counts as well as `system`: an `o<digit>` model name makes the
    native runtime send that role instead
    (`services/elitea-worker-rust/src/transport/model_gateway.rs`,
    `instruction_role`), and a journal that missed it would report an empty
    prompt for a request that carried a full one.
    """
    return "\n".join(
        _message_text(message)
        for message in messages or []
        if message.get("role") in ("system", "developer")
    ).strip()


# The per-entry cap on one journaled history message. Long enough that a test
# marker and the sentence around it survive, short enough that a conversation
# with a large transcript cannot turn one journal entry into a megabyte — the
# journal is held in memory and capped by COUNT, not by size.
MAX_JOURNAL_HISTORY_TEXT = 512


def _history_digest(messages: list[dict]) -> list[dict]:
    """The CONVERSATION this request carried, minus the system prompt.

    The journal already records the system text (`_system_text`) and the tool
    names, and that was enough while every journey asserted about one turn. It
    is not enough for the two claims that are about what the model was GIVEN:

      * a follow-up turn must carry the earlier exchange, or the agent cannot
        answer "what did you just tell me" — and the reply is an echo of the
        LAST user message, so the answer text can never show it;
      * a sub-agent call must NOT carry the parent's `chat_history`, which is a
        statement about the absence of exactly these rows.

    Neither is observable from the reply, the system prompt or the tool list,
    so both were unassertable before this field existed.

    Roles are kept verbatim and text is truncated per message rather than
    dropped: a test asks "does the second request contain the first answer",
    and a digest that hashed or elided the text could not answer it.
    """
    digest: list[dict] = []
    for message in messages or []:
        role = message.get("role")
        if role in ("system", "developer"):
            continue
        text = _message_text(message)
        digest.append({"role": role, "text": text[:MAX_JOURNAL_HISTORY_TEXT]})
    return digest


def _last_user_text(messages: list[dict]) -> str | None:
    """The last user turn's text, or None when the request carries no user turn."""
    for message in reversed(messages or []):
        if message.get("role") == "user":
            return _message_text(message)
    return None


def _reply_for(messages: list[dict]) -> str:
    """Echo the last user turn. Deterministic and attributable to the input."""
    text = _last_user_text(messages)
    if text is None:
        return f"{PREFIX} (no user message)"
    return f"{PREFIX} {text}".strip()


def _tool_result_text(messages: list[dict]) -> str | None:
    """The newest tool result in the transcript, or None when there is none.

    This is the whole resume detector for `[[mock:ask_user]]`. The marker sits
    in the USER message, which is replayed verbatim on the continuation, so a
    script that looked at the prompt alone would emit the same tool call again
    and park the turn forever. The tool result is the one thing the
    continuation carries that the first pass did not.

    `tool` is the OpenAI role for a function result; `function` is the
    pre-2023-11 spelling, accepted because nothing here should depend on which
    of the two the caller's client library emits.
    """
    for message in reversed(messages or []):
        if message.get("role") in ("tool", "function"):
            return _tool_message_text(message)
    return None


def _tool_result_text_this_turn(messages: list[dict]) -> str | None:
    """The newest tool result BELONGING TO THE CURRENT TURN, or None.

    Distinct from `_tool_result_text` above, which scans the whole transcript.
    That is right for a single-turn script and WRONG for a conversation that
    takes a second scripted turn: the runtime replays the entire history, so a
    tool result left by turn one is still there when turn two's first pass
    arrives — and a resume detector that finds it answers with TEXT, quoting a
    stale result, instead of emitting the call the new prompt asked for.
    Measured: the second turn of the sensitive-tool journey never paused, and
    its reply quoted the FIRST turn's blocked payload.

    The current turn starts at the last `user` message, so only tool messages
    after it can belong to it. `_tool_result_text` is deliberately left alone —
    it is the contract the `[[mock:ask_user]]` journey already runs on.
    """
    for message in reversed(messages or []):
        role = message.get("role")
        if role == "user":
            return None
        if role in ("tool", "function"):
            return _tool_message_text(message)
    return None


def _tool_results_this_turn(messages: list[dict], calls: list[dict]) -> list[str]:
    """Results for the scripted calls in the current turn, oldest first.

    The plural of `_tool_result_text_this_turn`, for the same reason
    `_call_tool_markers` is the plural of `_call_tool_marker`: a turn that
    emitted several calls comes back carrying several results, and a resume
    detector that reads only the newest one would answer as though the others
    had never happened — which is exactly the difference a "the blocked call
    did not stop the one beside it" assertion is made of.
    """
    # A role-tool notice can precede the first model call. It is not a result
    # for the requested call. Match modern results by call ID: the one this
    # mock emitted, or one an assistant message of this turn carries for a
    # scripted function. A runtime that replays a paused turn (the SDK's HITL
    # resume) re-mints the call ID, and a pair with a fresh ID still answers
    # the call. Legacy function results carry only the requested function name.
    call_ids = {call["id"] for call in calls}
    function_names = {call["function"]["name"] for call in calls}
    current_turn: list[dict] = []
    for message in reversed(messages or []):
        if message.get("role") == "user":
            break
        current_turn.append(message)
    for message in current_turn:
        if message.get("role") != "assistant":
            continue
        for tool_call in message.get("tool_calls") or []:
            function = tool_call.get("function") if isinstance(tool_call, dict) else None
            if (
                isinstance(function, dict)
                and function.get("name") in function_names
                and isinstance(tool_call.get("id"), str)
            ):
                call_ids.add(tool_call["id"])
    results: list[str] = []
    for message in current_turn:
        role = message.get("role")
        call_id = message.get("tool_call_id")
        matching_call = isinstance(call_id, str) and call_id in call_ids
        legacy_function = (
            role == "function"
            and call_id is None
            and isinstance(message.get("name"), str)
            and message["name"] in function_names
        )
        if role in ("tool", "function") and (matching_call or legacy_function):
            results.append(_tool_message_text(message))
    results.reverse()
    return results


class _ChatScript(NamedTuple):
    """What one chat request is answered with, and how fast."""

    reply: str
    # None for an ordinary text answer; otherwise the OpenAI `tool_calls` list
    # to emit INSTEAD of content, with finish_reason `tool_calls`.
    tool_calls: list[dict] | None
    delay: float
    # Recorded in the journal so a test can prove WHICH branch served it. A
    # spec whose marker is silently dropped (a composer that trims it, a prompt
    # rewritten upstream) would otherwise read as "the feature did not happen".
    mode: str
    finish_reason: str = "stop"


def _slow_reply(user_text: str) -> str:
    """The `[[mock:slow]]` script: the echo, a numbered tail, then the sentinel."""
    tail = " ".join(f"slow-{index:03d}" for index in range(1, SLOW_CHUNKS + 1))
    return f"{PREFIX} {user_text} {tail} {SLOW_SENTINEL}".strip()


def _ask_user_tool_calls() -> list[dict]:
    """The one `ask_user` call the clarification script emits."""
    return [
        {
            "index": 0,
            "id": ASK_USER_CALL_ID,
            "type": "function",
            "function": {
                "name": ASK_USER_TOOL_NAME,
                "arguments": json.dumps({"questions": ASK_USER_QUESTIONS}),
            },
        }
    ]


def _tool_openapi_document() -> dict:
    """The OpenAPI 3.0.3 document describing the two /tool operations.

    Served so a toolkit's schema has ONE source of truth: the spec a journey
    pastes into the form and the routes this file answers are generated from
    the same constants, so an operation renamed here cannot leave a journey
    selecting a name nothing serves.

    Shaped for the native runtime's parser and nothing wider:
      - `servers[0].url` is absolute (a relative one is refused);
      - every operation carries an explicit `operationId`, because a generated
        name is derived from the method and path and would change under any
        path edit;
      - the POST's `requestBody` declares `application/json` — the parser
        refuses a body with no JSON media type — and is NOT required, so a
        scripted call with empty arguments is still a valid call.
    """
    return {
        "openapi": "3.0.3",
        "info": {"title": "Elitea mock tool API", "version": "1.0.0"},
        "servers": [{"url": TOOL_BASE_URL}],
        "paths": {
            "/status": {
                "get": {
                    "operationId": TOOL_STATUS_OPERATION,
                    "summary": "Read the mock tool status. Read-only.",
                    "responses": {
                        "200": {
                            "description": "the fixed status document",
                            "content": {"application/json": {"schema": {"type": "object"}}},
                        }
                    },
                }
            },
            "/items": {
                "post": {
                    "operationId": TOOL_CREATE_OPERATION,
                    "summary": "Create one mock item. Has a remote effect.",
                    "requestBody": {
                        "required": False,
                        "content": {"application/json": {"schema": {"type": "object"}}},
                    },
                    "responses": {
                        "201": {
                            "description": "the fixed creation receipt",
                            "content": {"application/json": {"schema": {"type": "object"}}},
                        }
                    },
                }
            },
        },
    }


def _marker_body(prompt: str, start: int) -> str | None:
    """The text between a marker's `[[…]]`, counting NESTED markers.

    A plain scan for the first `]]` is wrong for exactly one prompt shape, and
    it is the shape a two-level delegation needs: the task a parent hands its
    child is itself a marker, so the child's `]]` closes before the parent's.
    Reading the first one truncates the parent's arguments to invalid JSON,
    which falls through to the echo — a two-hop turn that quietly becomes a
    one-line answer.

    Counting `[[` and `]]` from the opening pair ends the marker at the `]]`
    that closes IT. For a marker with nothing nested inside, that is the first
    one, so every prompt written before this existed parses as it did — a
    stray `]]` in the trailing text is still past the end and still ignored.
    """
    found = _marker_body_span(prompt, start)
    return None if found is None else found[0]


def _marker_body_span(prompt: str, start: int) -> tuple[str, int] | None:
    """`_marker_body`, plus the index just past the marker's closing `]]`.

    Split out so a prompt carrying SEVERAL markers can be scanned left to
    right: the next scan starts where the previous marker ended, which is what
    keeps a NESTED marker (the delegation shape, whose `]]` closes first) from
    being read as a second top-level call.
    """
    depth = 0
    index = start
    while index < len(prompt) - 1:
        pair = prompt[index:index + 2]
        if pair == "[[":
            depth += 1
            index += 2
            continue
        if pair == "]]":
            depth -= 1
            if depth == 0:
                return prompt[start + len(CALL_TOOL_MARKER_PREFIX):index], index + 2
            index += 2
            continue
        index += 1
    return None


def _call_tool_marker(prompt: str) -> tuple[str, str] | None:
    """The (tool name, arguments) a `[[mock:call_tool …]]` prompt names, or None.

    Two forms, and the second exists because a required parameter cannot be
    expressed in the first:

        [[mock:call_tool mock_tool_status]]
        [[mock:call_tool elitea_agent_7_v_9 {"task": "say ready"}]]

    The name is the first whitespace-separated word, so every marker written
    before the arguments form existed parses exactly as it did — the operation
    ids these journeys call carry no spaces (`operationId`, and the runtime's
    own generated function names).

    Returns None for a prompt with no marker, for a marker naming nothing, and
    for arguments that are not a JSON object — so a malformed marker falls
    through to the default echo rather than emitting a call the runtime would
    refuse with an error that names neither the mock nor the marker. The
    arguments must therefore not contain the `]]` that closes the marker.
    """
    start = prompt.find(CALL_TOOL_MARKER_PREFIX)
    if start < 0:
        return None
    body = _marker_body(prompt, start)
    if body is None:
        return None
    operation, _, raw_arguments = body.strip().partition(" ")
    operation = operation.strip()
    if not operation:
        return None
    raw_arguments = raw_arguments.strip()
    if not raw_arguments:
        return operation, CALL_TOOL_DEFAULT_ARGUMENTS
    try:
        decoded = json.loads(raw_arguments)
    except ValueError:
        return None
    if not isinstance(decoded, dict):
        return None
    return operation, json.dumps(decoded)


def _call_tool_markers(prompt: str) -> list[tuple[str, str]]:
    """Every TOP-LEVEL `[[mock:call_tool …]]` marker, left to right.

    One marker is the whole of what this mock scripted until the sensitive-tool
    tail cases needed a turn that calls MORE THAN ONE tool: "the same sensitive
    tool twice in one turn is authorized once", "two different sensitive tools
    each raise their own pause", and "a blocked sensitive call does not stop the
    non-sensitive call beside it" are all properties of ONE assistant message
    carrying several `tool_calls`, and none of them is observable from a turn
    that can only ever emit one.

    Scanning resumes past each marker's own close rather than from the next
    `[[`, so a marker NESTED inside another's arguments (the two-level
    delegation shape) is still part of its parent and never counted as a second
    top-level call. A prompt with exactly one marker therefore yields exactly
    what `_call_tool_marker` yields, and every prompt written before this
    existed is scripted byte for byte as it was.
    """
    markers: list[tuple[str, str]] = []
    index = 0
    while True:
        start = prompt.find(CALL_TOOL_MARKER_PREFIX, index)
        if start < 0:
            return markers
        found = _marker_body_span(prompt, start)
        if found is None:
            return markers
        body, index = found
        operation, _, raw_arguments = body.strip().partition(" ")
        operation = operation.strip()
        if not operation:
            continue
        raw_arguments = raw_arguments.strip()
        if not raw_arguments:
            markers.append((operation, CALL_TOOL_DEFAULT_ARGUMENTS))
            continue
        try:
            decoded = json.loads(raw_arguments)
        except ValueError:
            continue
        if not isinstance(decoded, dict):
            continue
        markers.append((operation, json.dumps(decoded)))


def _call_tool_call_id(operation: str, prompt: str, ordinal: int = 0) -> str:
    """A call id that is stable for one prompt and distinct between prompts.

    A fixed literal would repeat inside one conversation, and the HITL journey
    takes two scripted turns in the same conversation — a decision recorded
    against a call id that also names an earlier call cannot be told from a
    stale one. Deriving it from the prompt keeps a rerun reproducible while
    keeping two different turns apart.
    """
    digest = hashlib.sha256(f"{operation}\0{prompt}\0{ordinal}".encode()).hexdigest()[:16]
    return f"call_mock_tool_{digest}"


def _call_tool_calls(operation: str, arguments: str, prompt: str) -> list[dict]:
    """The one scripted call to `operation`, with the arguments the marker gave.

    Empty by default because neither /tool operation declares a required
    parameter, and an argument the tool's JSON Schema does not admit is
    refused by the runtime before any request is made
    (`additionalProperties: false` in `operation_schema`). A marker that names
    arguments carries them verbatim — see CALL_TOOL_DEFAULT_ARGUMENTS for the
    tool class that cannot be called without them.
    """
    return _call_tool_calls_for([(operation, arguments)], prompt)


def _call_tool_calls_for(markers: list[tuple[str, str]], prompt: str) -> list[dict]:
    """One `tool_calls` entry per marker, in the order the prompt named them.

    The call id carries the marker's ORDINAL as well as its operation, because
    the same operation may be named twice in one prompt and two calls that
    share an id cannot be told apart by anything downstream — not the runtime's
    per-call HITL decision map, not the transcript, not a test.
    """
    return [
        {
            "index": ordinal,
            "id": _call_tool_call_id(operation, prompt, ordinal),
            "type": "function",
            "function": {"name": operation, "arguments": arguments},
        }
        for ordinal, (operation, arguments) in enumerate(markers)
    ]


# `[[mock:tools_on_demand <tool> {json arguments}]]` (ADR-0073, tools on demand).
#
# When the request offers `call_tool` the model reads the definition first
# (`read_tools`), then runs the tool through `call_tool`, then answers with the
# tool's result. When the request does not offer it (every definition is sent)
# the tool is called by its own name, so one journey runs in both modes. The
# turn is told apart by the calls its own assistant messages already carry,
# because the marker sits in the user message and is replayed.
TOOLS_ON_DEMAND_PREFIX = "[[mock:tools_on_demand "
TOOLS_ON_DEMAND_SENTINEL = "MOCKONDEMANDEND"


def _tools_on_demand_marker(prompt: str) -> tuple[str, dict] | None:
    """The (tool, arguments) the marker names, or None for none or a malformed one."""
    start = prompt.find(TOOLS_ON_DEMAND_PREFIX)
    if start < 0:
        return None
    end = prompt.find("]]", start)
    if end < 0:
        return None
    body = prompt[start + len(TOOLS_ON_DEMAND_PREFIX):end].strip()
    tool, _, raw = body.partition(" ")
    if not tool:
        return None
    raw = raw.strip()
    if not raw:
        return tool, {}
    try:
        decoded = json.loads(raw)
    except ValueError:
        return None
    return (tool, decoded) if isinstance(decoded, dict) else None


def _current_turn_call_names(messages: list[dict]) -> list[str]:
    """The names of the calls the assistant made since the last user message."""
    names: list[str] = []
    for message in reversed(messages or []):
        if message.get("role") == "user":
            break
        if message.get("role") != "assistant":
            continue
        for tool_call in message.get("tool_calls") or []:
            function = tool_call.get("function") if isinstance(tool_call, dict) else None
            if isinstance(function, dict) and isinstance(function.get("name"), str):
                names.append(function["name"])
    return names


def _tools_on_demand_script(messages: list[dict], prompt: str, offered: list[str]) -> _ChatScript | None:
    marker = _tools_on_demand_marker(prompt)
    if marker is None:
        return None
    tool, arguments = marker
    through_call_tool = "call_tool" in offered
    made = _current_turn_call_names(messages)
    final = tool if not through_call_tool else "call_tool"
    if final in made:
        answered = _tool_result_text_this_turn(messages)
        return _ChatScript(
            f"{PREFIX} tool {tool} said {answered} {TOOLS_ON_DEMAND_SENTINEL}".strip(),
            None,
            CHUNK_DELAY_SECONDS,
            "tools_on_demand_resumed",
        )
    if through_call_tool and "read_tools" not in made:
        name, call_arguments = "read_tools", {"names": [tool]}
    elif through_call_tool:
        name, call_arguments = "call_tool", {"name": tool, "arguments": arguments}
    else:
        name, call_arguments = tool, arguments
    call = {
        "index": 0,
        "id": _call_tool_call_id(name, prompt, len(made)),
        "type": "function",
        "function": {"name": name, "arguments": json.dumps(call_arguments)},
    }
    return _ChatScript("", [call], CHUNK_DELAY_SECONDS, "tools_on_demand")


def _offered_tool_names(request: dict) -> list[str]:
    """The function names this request OFFERED the model, in order.

    Recorded in the journal because it is the only server-side, model-
    independent evidence that a toolkit materialized: a turn whose toolkit was
    dropped at assembly still answers, and still looks exactly like a turn that
    carried it. An absent or malformed `tools` array records an empty list
    rather than failing the request — the journal must never be the reason a
    turn breaks.
    """
    names = []
    for tool in request.get("tools") or []:
        if not isinstance(tool, dict):
            continue
        function = tool.get("function")
        if isinstance(function, dict) and isinstance(function.get("name"), str):
            names.append(function["name"])
    return names


# ── VISION: the mock can SEE an image, deterministically ──────────────────────
#
# The reply everywhere else in this file is an echo of the last user message,
# which says nothing about an IMAGE the request carried — so every case that
# needs the model to look at a picture (read an artifact image, caption an ADO
# attachment, tell JPEG from PNG) had no mock to run against and no lane short
# of a real multimodal provider.
#
# What this adds is the smallest thing those cases actually assert: that the
# bytes reached the model, WHICH bytes they were, and what format they are in.
# The description is derived from the bytes — a short MD5 prefix and the format
# read out of the magic number — so it is deterministic, attributable, and
# REPEATABLE: the same image always produces the same sentence, which is what
# makes a caching claim ("the second read did not ask the model again")
# provable from the journal rather than from a screenshot.
#
# It is not a vision model and does not pretend to be. A case that needs real
# perception ("does the chart show a downward trend") belongs in an env-gated
# live lane, exactly as `e2e/live/README.md` prescribes.
_IMAGE_SIGNATURES = (
    (b"\x89PNG\r\n\x1a\n", "PNG"),
    (b"\xff\xd8\xff", "JPEG"),
    (b"GIF87a", "GIF"),
    (b"GIF89a", "GIF"),
    (b"II*\x00", "TIFF"),
    (b"MM\x00*", "TIFF"),
    (b"BM", "BMP"),
)


def _image_format(raw: bytes) -> str:
    """The image's format, read from its magic number rather than its name.

    A file extension is what a caller SAYS the bytes are; these cases are about
    what they ARE (one of them renames a text file to `.png` on purpose), so the
    answer has to come from the content.
    """
    if raw[:4] == b"RIFF" and raw[8:12] == b"WEBP":
        return "WEBP"
    for signature, name in _IMAGE_SIGNATURES:
        if raw.startswith(signature):
            return name
    return "UNKNOWN"


def _decode_image_part(part: dict) -> bytes | None:
    """The bytes of one multimodal image part, or None when it carries none.

    Both shapes in the wild are accepted: OpenAI's `image_url` (a `data:` URL
    or a remote one) and Anthropic's `source.data`. A remote URL is NOT
    fetched — the mock has no egress and the tests that matter attach bytes.
    """
    if part.get("type") == "image_url":
        url = part.get("image_url")
        if isinstance(url, dict):
            url = url.get("url")
        if isinstance(url, str) and url.startswith("data:"):
            _, _, payload = url.partition(",")
            try:
                return base64.b64decode(payload, validate=False)
            except (ValueError, binascii.Error):
                return b""
        return b"" if isinstance(url, str) else None
    if part.get("type") == "image":
        source = part.get("source")
        if isinstance(source, dict) and isinstance(source.get("data"), str):
            try:
                return base64.b64decode(source["data"], validate=False)
            except (ValueError, binascii.Error):
                return b""
    return None


def _request_images(messages: list[dict]) -> list[dict]:
    """Every image this request carries, newest message last.

    Returned as `{md5, format, bytes}` records — the journal keeps them so a
    test can assert WHAT the model was shown and how often, which is the whole
    of the caching and dedup claims.
    """
    images: list[dict] = []
    for message in messages or []:
        content = message.get("content")
        if not isinstance(content, list):
            continue
        for part in content:
            if not isinstance(part, dict):
                continue
            raw = _decode_image_part(part)
            if raw is None:
                continue
            images.append({
                "md5": hashlib.md5(raw).hexdigest(),
                "format": _image_format(raw),
                "bytes": len(raw),
            })
    return images


def _vision_reply(images: list[dict]) -> str:
    """One sentence per image, derived from the bytes and nothing else."""
    described = " ".join(
        f"image {index + 1} is {image['format']} md5 {image['md5'][:12]} ({image['bytes']} bytes)"
        for index, image in enumerate(images)
    )
    return f"{PREFIX} looked at {len(images)} image(s): {described}".strip()


def _script_for(messages: list[dict], offered: list[str] | None = None) -> _ChatScript:
    """Choose this request's behaviour from the prompt it carries.

    Default first and unchanged: with no marker the answer is the echo at the
    configured chunk delay, which is what every other consumer of this mock
    already depends on.
    """
    user_text = _last_user_text(messages)
    prompt = user_text or ""

    if PIPELINE_DRAFT_MARKER in prompt:
        return _ChatScript(PIPELINE_DRAFT_REPLY, None, 0, "pipeline_draft")
    if CONSOLE_ANSWER_MARKER in prompt:
        return _ChatScript(CONSOLE_ANSWER_REPLY, None, CHUNK_DELAY_SECONDS, "console_answer")
    if "[[mock:request_growth]]" in prompt:
        prefix = "BYTE_GROWTH_PARTIAL\n"
        return _ChatScript(prefix + "X" * (512 * 1024 - len(prefix)), None, 0, "request_growth", "length")
    if "[[mock:stream_error]]" in prompt:
        return _ChatScript("", None, 0, "stream_error")
    if "[[mock:incomplete_stream]]" in prompt:
        return _ChatScript("", None, 0, "incomplete_stream")

    if "[[mock:large_tool_input]]" in prompt:
        calls = _call_tool_calls("lookup_record", json.dumps({"probe": "X" * 48000}), prompt)
        return _ChatScript("", calls, 0, "large_tool_input")

    if any("[[mock:continuation_exhaust]]" in _message_text(message) for message in messages):
        # Count accepted segments, not requests. Replaying a pending request must
        # return the same bytes without consuming a process-global counter.
        accepted = "".join(_message_text(message) for message in messages if message.get("role") == "assistant")
        number = accepted.count("EXHAUST_SEGMENT_") + 1
        anchor = ""
        if prompt.startswith("The previous answer reached its output allowance."):
            anchor, _ = json.JSONDecoder().raw_decode(prompt.split("Exact anchor: ", 1)[1])
        segment = f"EXHAUST_SEGMENT_{number}\n" + "".join(
            f"RECORD {number}.{index:04d}: accepted incomplete fixture text.\n" for index in range(1, 401)
        )
        return _ChatScript(anchor + segment, None, 0, "continuation_exhaust", "length")

    # This mode is opt-in per transcript. It never changes unmarked requests.
    if any("[[mock:continuation_repair]]" in _message_text(message) for message in messages):
        if prompt.startswith("The previous answer reached its output allowance."):
            if "The previous continuation was rejected" not in prompt:
                return _ChatScript("REJECTED_BOUNDARY_MUST_NOT_APPEAR", None, 0, "continuation_bad_boundary")
            encoded = prompt.split("Exact anchor: ", 1)[1]
            anchor, _ = json.JSONDecoder().raw_decode(encoded)
            delay = 1 if any("[[mock:repair_slow]]" in _message_text(message) for message in messages) else 0
            return _ChatScript(anchor + "\nREPAIR_COMPLETE", None, delay, "continuation_repaired")
        prefix = "\n".join(f"RECORD {index:03d}: accepted fixture output." for index in range(1, 13))
        return _ChatScript(prefix, None, 0, "continuation_prefix", "length")


    if ASK_USER_MARKER in prompt:
        answered = _tool_result_text(messages)
        if answered is None:
            # First pass: park the turn on a clarification.
            return _ChatScript("", _ask_user_tool_calls(), CHUNK_DELAY_SECONDS, "ask_user")
        # Resume: quote the answer the user gave, so a test can prove the
        # substituted tool result actually reached the model rather than
        # asserting only that a second answer appeared.
        return _ChatScript(
            f"{PREFIX} resumed {answered}".strip(),
            None,
            CHUNK_DELAY_SECONDS,
            "ask_user_resumed",
        )

    on_demand = _tools_on_demand_script(messages, prompt, offered or [])
    if on_demand is not None:
        return on_demand

    markers = _call_tool_markers(prompt)
    if markers:
        calls = _call_tool_calls_for(markers, prompt)
        answered = _tool_results_this_turn(messages, calls)
        if not answered:
            # First pass: invoke every tool the prompt's markers name.
            return _ChatScript(
                "",
                calls,
                CHUNK_DELAY_SECONDS,
                "call_tool",
            )
        # Resume: quote the tool results verbatim. That is what makes the
        # answer discriminating — a run whose tool was never dispatched, or
        # whose call was BLOCKED, carries a different result string, and the
        # stored reply says which one happened without reading a single log.
        #
        # The single-marker sentence is emitted UNCHANGED, because ~30 specs
        # assert on it; a multi-call turn appends one clause per result, in the
        # order the results came back, so a blocked call and an executed one
        # are both readable off the same reply.
        if len(markers) == 1 and len(answered) == 1:
            body = f"tool {markers[0][0]} said {answered[0]}"
        else:
            body = " ".join(f"tool result {index + 1} said {text}" for index, text in enumerate(answered))
        return _ChatScript(
            f"{PREFIX} {body} {CALL_TOOL_SENTINEL}".strip(),
            None,
            CHUNK_DELAY_SECONDS,
            "call_tool_resumed",
        )

    if SLOW_MARKER in prompt:
        return _ChatScript(_slow_reply(prompt), None, SLOW_CHUNK_DELAY_SECONDS, "slow")

    # AN IMAGE IN THE REQUEST ANSWERS ITSELF. No marker: the paths that carry
    # one (an artifact read with `is_capture_image`, a chat attachment, a
    # toolkit captioning an attachment) compose their own prompt and cannot be
    # asked to add one. The echo would have answered about the surrounding
    # text and said nothing about the picture.
    images = _request_images(messages)
    if images:
        return _ChatScript(_vision_reply(images), None, CHUNK_DELAY_SECONDS, "vision")

    return _ChatScript(_reply_for(messages), None, CHUNK_DELAY_SECONDS, "echo")


def _embedding_key(item: object) -> str:
    """Canonicalize one `input` element to the string the vector is derived from.

    The OpenAI embeddings input is a union, and the index path exercises more
    than one arm of it: langchain_openai's default `check_embedding_ctx_length`
    tokenizes with tiktoken and posts LISTS OF TOKEN IDS rather than text, so a
    server that only understands strings answers the chat path and fails the
    index path. Both arms canonicalize here, which also keeps the vector for a
    given input stable no matter which arm delivered it.
    """
    if isinstance(item, str):
        return item
    if isinstance(item, list):
        return ",".join(_embedding_key(part) for part in item)
    return json.dumps(item, sort_keys=True, separators=(",", ":"))


def _split_embedding_inputs(raw_input: object) -> list:
    """Split the OpenAI `input` union into the list of items to embed.

    A bare string, or a bare token-id list, is ONE input. A list of strings, or
    a list of token-id lists, is a batch. That is how the OpenAI API
    disambiguates the same union, and the journal counts items the same way the
    handler does.
    """
    if isinstance(raw_input, list) and raw_input and isinstance(raw_input[0], (str, list)):
        return list(raw_input)
    return [raw_input]


def _input_count(raw_input: object) -> int:
    """How many items an embeddings request asks for. 0 for any other route."""
    if raw_input is None or raw_input == [] or raw_input == "":
        return 0
    return len(_split_embedding_inputs(raw_input))


def _embedding_for(text: str, dimensions: int) -> list[float]:
    """A deterministic UNIT vector of `dimensions` floats derived from `text`.

    Deterministic rather than random so a run is reproducible and a test can
    assert the exact stored vector; unit-length because langchain_openai
    averages the per-chunk vectors of a long document and divides by the norm,
    which is a ZeroDivisionError/NaN for an all-zero vector — so the zero vector
    is the one output this must never produce.

    The bytes come from SHA-256 over `text` with a counter, which gives an
    output that is fixed for a given (text, dimensions) pair, differs between
    different texts, and has no chance of being uniformly zero.
    """
    raw = text.encode("utf-8", "replace")
    values: list[float] = []
    counter = 0
    while len(values) < dimensions:
        digest = hashlib.sha256(raw + b"|" + str(counter).encode()).digest()
        # Two bytes per component, mapped into [-1, 1); 16 components per digest.
        for offset in range(0, len(digest), 2):
            if len(values) >= dimensions:
                break
            word = int.from_bytes(digest[offset:offset + 2], "big")
            values.append((word / 32768.0) - 1.0)
        counter += 1
    norm = math.sqrt(sum(value * value for value in values))
    if norm == 0.0:
        # Unreachable for SHA-256 output, but a zero vector must never escape.
        values[0] = 1.0
        norm = 1.0
    return [value / norm for value in values]


def _encode_embedding(values: list[float], encoding_format: str) -> object:
    """`float` -> a JSON array; `base64` -> little-endian float32, as OpenAI does.

    base64 is not an exotic branch to skip: the `openai` python client injects
    `encoding_format="base64"` itself when the caller did not ask for a format
    and numpy is importable, and decodes it back transparently. A mock that
    only ever returns JSON arrays therefore breaks under the very client the
    SDK uses (`elitea_sdk/runtime/clients/client.py:374`'s `OpenAIEmbeddings`).
    """
    if encoding_format == "base64":
        return base64.b64encode(struct.pack(f"<{len(values)}f", *values)).decode("ascii")
    return values


def _usage_for(reply: str) -> dict:
    """Deterministic, non-zero token counts. The gateway bills against these."""
    if "[[mock:cached_usage]]" in reply:
        return {
            "prompt_tokens": 10000,
            "completion_tokens": 23,
            "total_tokens": 10023,
            "prompt_tokens_details": {"cached_tokens": 8000},
            "completion_tokens_details": {"reasoning_tokens": 7},
        }
    completion = max(1, len(reply.split()))
    return {
        "prompt_tokens": 1,
        "completion_tokens": completion,
        "total_tokens": 1 + completion,
    }


# ── Audio (voice) ────────────────────────────────────────────────────────────
#
# The browser voice client calls /llm/v1/audio/speech (read-aloud) and
# /llm/v1/audio/transcriptions (dictation, speaking mode). The gateway forwards
# both here through bifrost, the same way it forwards chat. Without these routes
# the voice journeys could only ever assert a 404.
#
# Which provider reaches which route matters, and it is not this file's choice:
# bifrost's vLLM adapter (the credential class this mock is reached as, see the
# module docstring) implements TRANSCRIPTION but refuses SPEECH before it dials.
# So through the gateway only the transcription route is reachable; the gateway
# answers speech with 501 `unsupported_operation`, which is the refusal the
# voice client must show as "this model cannot speak". The speech route is still
# served, under the paths bifrost's OpenAI and Azure adapters use, so a direct
# caller and a future provider route both get a real answer.
AUDIO_SPEECH_PATHS = ("/v1/audio/speech", "/openai/v1/audio/speech")
AUDIO_TRANSCRIPTION_PATHS = ("/v1/audio/transcriptions", "/v1/audio/translations")
# Azure's transcription URL names the deployment in the path.
AZURE_TRANSCRIPTION_PREFIX = "/openai/deployments/"
AZURE_TRANSCRIPTION_SUFFIX = "/audio/transcriptions"

# What every transcription answers. Fixed, so a journey can assert that the
# text the composer received is the text this upstream returned: the voice
# client invents nothing and echoes nothing.
TRANSCRIPT_TEXT = os.environ.get("MOCK_LLM_TRANSCRIPT", "MOCK TRANSCRIPT from the speech model")
SPEECH_SAMPLE_RATE = 24000
# Generated speech: this many seconds per input character, bounded so a long
# text cannot make the mock produce megabytes.
SPEECH_SECONDS_PER_CHAR = 0.04
MAX_SPEECH_SECONDS = 10.0
MAX_AUDIO_BODY_BYTES = 26 << 20


def _speech_pcm(text: str) -> bytes:
    """A quiet 440 Hz tone, as long as the text would take to read.

    Deterministic, so a test can compare lengths; never silent, so a browser
    that decodes it schedules real samples.
    """
    seconds = min(MAX_SPEECH_SECONDS, max(0.2, len(text) * SPEECH_SECONDS_PER_CHAR))
    count = int(seconds * SPEECH_SAMPLE_RATE)
    amplitude = int(0.2 * 32767)
    step = 2 * math.pi * 440 / SPEECH_SAMPLE_RATE
    return struct.pack(f"<{count}h", *(int(amplitude * math.sin(i * step)) for i in range(count)))


def _wav(pcm: bytes, sample_rate: int = SPEECH_SAMPLE_RATE) -> bytes:
    """Wrap 16-bit mono PCM in a RIFF/WAVE header."""
    return b"".join([
        b"RIFF", struct.pack("<I", 36 + len(pcm)), b"WAVE",
        b"fmt ", struct.pack("<IHHIIHH", 16, 1, 1, sample_rate, sample_rate * 2, 2, 16),
        b"data", struct.pack("<I", len(pcm)), pcm,
    ])


def _wav_seconds(audio: bytes) -> float | None:
    """The duration of a PCM WAV body with a 44-byte header, or None."""
    if len(audio) < 44 or audio[:4] != b"RIFF" or audio[8:12] != b"WAVE":
        return None
    channels = struct.unpack_from("<H", audio, 22)[0]
    sample_rate = struct.unpack_from("<I", audio, 24)[0]
    bits = struct.unpack_from("<H", audio, 34)[0]
    if not sample_rate or not channels or not bits:
        return None
    return (len(audio) - 44) / (sample_rate * channels * bits / 8)


def _is_transcription_path(path: str) -> bool:
    if path in AUDIO_TRANSCRIPTION_PATHS:
        return True
    return path.startswith(AZURE_TRANSCRIPTION_PREFIX) and path.endswith(AZURE_TRANSCRIPTION_SUFFIX)


def _parse_multipart(content_type: str, body: bytes) -> tuple[dict, tuple[str, bytes] | None]:
    """Split a multipart/form-data body into its text fields and its `file` part.

    Standard library only (this module's rule): `email` parses MIME multipart
    when it is given the Content-Type header the request carried.
    """
    from email import policy
    from email.parser import BytesParser

    message = BytesParser(policy=policy.HTTP).parsebytes(
        b"Content-Type: " + content_type.encode("latin-1") + b"\r\nMIME-Version: 1.0\r\n\r\n" + body
    )
    fields: dict = {}
    upload = None
    if not message.is_multipart():
        return fields, upload
    for part in message.iter_parts():
        name = part.get_param("name", header="content-disposition")
        if not name:
            continue
        payload = part.get_payload(decode=True) or b""
        if name == "file":
            upload = (part.get_filename() or "", payload)
        else:
            fields[name] = payload.decode("utf-8", "replace")
    return fields, upload


# ── Load mode ────────────────────────────────────────────────────────────────
#
# What a load test needs from a model is not an echo but a SHAPE: an answer that
# takes a known time, at a known token rate, one SSE chunk per token, so the
# number of runs held at the same time is rate x duration and the load driver
# can compute it. `MOCK_LLM_LOAD=1` switches chat completions to that shape.
# It is selected by the process environment and by nothing in a request: a load
# run points every model at this process and has no way to put a marker in the
# prompt of 1,000 agents.
#
# With the variable unset (or anything but `1`) this section is dead code: no
# route changes, no counter moves and the journals behave as they always did.
#
# STATELESS ON PURPOSE. The only state is the counters of `/__stats`, which a
# report reads and a restart empties; no conversation is remembered. Which turn
# is a tool call is decided from a process-wide counter, so N replicas behind
# one address each make every Nth turn their own and the mix stays the same.
#
# NO JOURNAL. A journal entry per request holds the whole history of the
# request; at 1,000 streams that is memory growing with the run. Load mode
# records nothing there (the `/__journal` stays empty) and keeps counters only.
LOAD_MODE = os.environ.get("MOCK_LLM_LOAD", "") == "1"
LOAD_TOKENS_PER_SECOND = float(os.environ.get("MOCK_LLM_LOAD_TOKENS_PER_SECOND", "50"))
LOAD_TURN_SECONDS = float(os.environ.get("MOCK_LLM_LOAD_TURN_SECONDS", "10"))
# Every Nth NEW turn (a request that carries no tool result) is a tool call.
# 0 turns the tool calls off.
LOAD_TOOL_EVERY = int(os.environ.get("MOCK_LLM_LOAD_TOOL_EVERY", "3"))
# The operation the load tool turn calls: the read-only `/tool/status` route.
LOAD_TOOL_OPERATION = TOOL_STATUS_OPERATION

_LOAD_LOCK = threading.Lock()
_LOAD_STATS = {
    "requests": 0,
    "open_streams": 0,
    "peak_open_streams": 0,
    "text_turns": 0,
    "tool_turns": 0,
    "completed_streams": 0,
    "aborted_streams": 0,
}
_LOAD_NEW_TURNS = 0


def _load_stats() -> dict:
    with _LOAD_LOCK:
        return {"load_mode": LOAD_MODE, **_LOAD_STATS}


def _load_reset() -> None:
    global _LOAD_NEW_TURNS
    with _LOAD_LOCK:
        _LOAD_NEW_TURNS = 0
        for key in _LOAD_STATS:
            # Streams still open are real: only the counters are emptied.
            if key != "open_streams":
                _LOAD_STATS[key] = 0
        _LOAD_STATS["peak_open_streams"] = _LOAD_STATS["open_streams"]


def _load_has_tool_result(messages: list[dict]) -> bool:
    """True when the request continues a tool call: its last message is the result."""
    for message in reversed(messages or []):
        role = message.get("role")
        if role in ("tool", "function"):
            return True
        if role in ("user", "assistant"):
            return False
    return False


def _load_tool_name(offered: list[str]) -> str | None:
    """The offered function that is the load tool, or None when none was offered.

    A call to a function the request did not offer fails the run in the worker,
    so a turn that is due to call the tool but has no toolkit attached is a text
    turn: a missing toolkit does not turn the run into an error.
    """
    for name in offered:
        if name == LOAD_TOOL_OPERATION or name.endswith("_" + LOAD_TOOL_OPERATION):
            return name
    return None


def _load_plan(messages: list[dict], offered: list[str]) -> tuple[str, str | None]:
    """`("text", None)` or `("tool", <function name>)` for this request."""
    global _LOAD_NEW_TURNS
    if _load_has_tool_result(messages):
        return "text", None
    with _LOAD_LOCK:
        _LOAD_NEW_TURNS += 1
        due = LOAD_TOOL_EVERY > 0 and _LOAD_NEW_TURNS % LOAD_TOOL_EVERY == 0
    name = _load_tool_name(offered) if due else None
    if name is None:
        return "text", None
    return "tool", name


def _load_token_count() -> int:
    return max(1, int(round(LOAD_TOKENS_PER_SECOND * LOAD_TURN_SECONDS)))


def _load_usage(completion_tokens: int) -> dict:
    return {
        "prompt_tokens": 1,
        "completion_tokens": completion_tokens,
        "total_tokens": 1 + completion_tokens,
    }


def _load_tool_call(name: str | None) -> dict:
    return {"id": "call_load_status", "type": "function", "function": {"name": name, "arguments": "{}"}}


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "elitea-mock-llm/1"

    # The default logger writes one line per request to stderr, which makes the
    # compose logs unreadable during a streamed run. Errors still surface via
    # log_error, which does not go through this.
    def log_message(self, fmt: str, *args: object) -> None:
        return

    def _send(self, status: int, payload: dict) -> None:
        body = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_DELETE(self) -> None:  # noqa: N802 - stdlib naming
        """Empty a journal, so a test can bound the window it asserts over."""
        path = self.path.split("?", 1)[0]
        if path == "/__stats":
            _load_reset()
            self._send(200, _load_stats())
            return
        if path == f"{TOOL_PATH_PREFIX}/__journal":
            with _TOOL_JOURNAL_LOCK:
                _TOOL_JOURNAL.clear()
            self._send(200, {"object": "list", "data": [], "count": 0})
            return
        if path != "/__journal":
            self._send(404, {"error": {"message": "not found", "type": "invalid_request_error"}})
            return
        with _JOURNAL_LOCK:
            _JOURNAL.clear()
        self._send(200, {"object": "list", "data": [], "count": 0})

    def do_GET(self) -> None:  # noqa: N802 - stdlib naming
        path = self.path.split("?", 1)[0]
        if path == "/healthz":
            self._send(200, {"status": "ok"})
            return
        if path == "/__stats":
            self._send(200, _load_stats())
            return
        if path == "/__journal":
            with _JOURNAL_LOCK:
                entries = list(_JOURNAL)
            self._send(200, {"object": "list", "data": entries, "count": len(entries)})
            return
        if path == f"{TOOL_PATH_PREFIX}/__journal":
            with _TOOL_JOURNAL_LOCK:
                entries = list(_TOOL_JOURNAL)
            self._send(200, {"object": "list", "data": entries, "count": len(entries)})
            return
        if path == f"{TOOL_PATH_PREFIX}/openapi.json":
            # NOT journaled: reading the document is not calling the tool, and
            # a journey that fetched the spec would otherwise leave an entry
            # indistinguishable from an invocation.
            self._send(200, _tool_openapi_document())
            return
        if path == f"{TOOL_PATH_PREFIX}/status":
            _record_tool({
                "method": "GET",
                "path": path,
                "operation": TOOL_STATUS_OPERATION,
                "at": time.time(),
            })
            self._send(200, TOOL_STATUS_BODY)
            return
        if path == "/v1/models":
            self._send(200, {
                "object": "list",
                "data": [
                    {"id": MODEL, "object": "model", "owned_by": "elitea-mock"},
                    {"id": EMBEDDING_MODEL, "object": "model", "owned_by": "elitea-mock"},
                    {"id": IMAGE_MODEL, "object": "model", "owned_by": "elitea-mock"},
                ],
            })
            return
        self._send(404, {"error": {"message": "not found", "type": "invalid_request_error"}})

    def do_POST(self) -> None:  # noqa: N802 - stdlib naming
        path = self.path.split("?", 1)[0]
        if path == f"{TOOL_PATH_PREFIX}/items":
            self._tool_create_item(path)
            return
        # `/openai/v1/images/generations` is Bifrost's AZURE image-generation
        # shape (core/providers/azure/azure.go's `ImageGeneration`, which
        # hardcodes `{endpoint}/openai/v1/images/generations` — no api-version
        # query param, since that alias lives on the key, not the URL). It is
        # the SAME stub as the plain OpenAI path: a chat.imagegen-toolkit.
        # spec.ts credential has to be `azure_open_ai` to reach this mock at
        # all (`account.ProviderForCredential` in services/elitea-llm-gateway
        # silently reroutes an `open_ai` credential naming a non-OpenAI
        # `api_base` to Bifrost's vLLM provider, which — like Ollama — hand-
        # refuses `ImageGeneration`; OpenAI's own provider refuses any
        # `api_base` that is not `api.openai.com`. Azure is the only
        # supported provider left that both implements a real image call and
        # accepts a per-credential endpoint).
        if path in ("/v1/images/generations", "/openai/v1/images/generations"):
            self._images_generations()
            return
        if path in AUDIO_SPEECH_PATHS:
            self._audio_speech(path)
            return
        if _is_transcription_path(path):
            self._audio_transcription(path)
            return
        if path not in ("/v1/chat/completions", "/v1/completions", "/v1/embeddings", "/v1/responses"):
            self._send(404, {"error": {"message": "not found", "type": "invalid_request_error"}})
            return

        length = int(self.headers.get("Content-Length") or 0)
        if length < 0 or length > MAX_BODY_BYTES:
            self._send(413, {"error": {"message": "body too large", "type": "invalid_request_error"}})
            return
        try:
            request = json.loads(self.rfile.read(length) or b"{}")
        except json.JSONDecodeError:
            self._send(400, {"error": {"message": "invalid JSON", "type": "invalid_request_error"}})
            return

        if LOAD_MODE and path == "/v1/chat/completions":
            # Load mode answers before anything is journaled: see "Load mode".
            self._load_chat(request)
            return

        if path == "/v1/responses":
            # Bifrost uses Responses upstream for the native Anthropic dialect.
            # This route supports only the explicit error fixture, not inference.
            _record({"path": path, "model": request.get("model"), "mode": "responses_error_fixture", "at": time.time()})
            fixture_input = json.dumps(request.get("input"))
            if not request.get("stream") or not any(marker in fixture_input for marker in ("[[mock:stream_error]]", "[[mock:wrong_model]]")):
                self._send(400, {"error": {"message": "unsupported fixture", "type": "invalid_request_error"}})
                return
            payload = {"type": "response.failed", "sequence_number": 0, "response": {
                "id": "fixture-response", "object": "response", "created_at": 1,
                "model": request.get("model"), "status": "failed",
                "error": {"code": "engine_error", "message": "SYNTHETIC_PROVIDER_BODY_MUST_NOT_REACH_UI"},
            }}
            started = {"type": "response.created", "sequence_number": 0, "response": {
                "id": "fixture-response", "object": "response", "created_at": 1,
                "model": "vllm/" + str(request.get("model", "")).removeprefix("vllm/"),
                "status": "in_progress", "output": [],
                "usage": {"input_tokens": 1, "output_tokens": 0, "total_tokens": 1},
            }}
            if "[[mock:wrong_model]]" in fixture_input:
                started["response"]["model"] = "unexpected-fixture-model"
            payload["sequence_number"] = 1
            raw = f"data: {json.dumps(started)}\n\ndata: {json.dumps(payload)}\n\n".encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)
            self.wfile.flush()
            return

        # Recorded BEFORE the request is served, and recorded for every POST,
        # so a request that this server then rejects is still visible. A journal
        # that only held successes could not prove the negative direction: that
        # a refused model made NO upstream call at all.
        #
        # `model` is the name exactly as it arrived. Do not strip the provider
        # prefix here — the point of the record is to show what the gateway put
        # on the wire, and the prefix is part of that.
        raw_model = request.get("model")
        # The mode is resolved BEFORE the journal entry so the record names the
        # branch that served the request, not merely that a request arrived.
        script = (
            None
            if path == "/v1/embeddings"
            else _script_for(request.get("messages") or [], _offered_tool_names(request))
        )
        _record({
            "path": path,
            "model": raw_model if isinstance(raw_model, str) else None,
            "credential": _credential_label(self.headers.get("Authorization") or ""),
            "inputs": _input_count(request.get("input")),
            "encoding_format": request.get("encoding_format"),
            "dimensions": request.get("dimensions"),
            "mode": script.mode if script else None,
            # The function names this request offered the model. Empty for
            # every request that carries no toolkit, which is every request
            # every other consumer of this journal makes.
            "tools": _offered_tool_names(request),
            # The SYSTEM prompt this request carried, verbatim. Empty for
            # /v1/embeddings, which has no messages. See `_system_text`.
            "instructions": _system_text(request.get("messages") or []),
            # THE CONVERSATION THIS REQUEST CARRIED (see `_history_digest`):
            # what the model was GIVEN, as opposed to what it was told to be.
            # Empty for /v1/embeddings, which has no messages.
            "history": _history_digest(request.get("messages") or []),
            "platform_notes": _platform_notes(request.get("messages") or []),
            # THE IMAGES THIS REQUEST CARRIED, by content digest. It is how a
            # test proves the model was shown the picture at all, and — because
            # the digest is of the BYTES — how it proves a cached description
            # did NOT come back to the model a second time.
            "images": _request_images(request.get("messages") or []),
            "at": time.time(),
        })

        if path == "/v1/embeddings":
            self._embeddings(request)
            return

        # Opt in only from the latest user message; never echo request data.
        prompt = _last_user_text(request.get("messages") or []) or ""
        for status, error_type in ((400, "invalid_request_error"),
                                   (401, "authentication_error"),
                                   (402, "insufficient_quota"),
                                   (429, "rate_limit_error"),
                                   (503, "server_error")):
            if f"[[mock:http_{status}]]" in prompt:
                self._send(status, {"error": {
                    "type": error_type,
                    "message": "SYNTHETIC_PROVIDER_BODY_MUST_NOT_REACH_UI",
                    "code": f"fixture_{status}",
                }})
                return

        # The model echoed back is whatever was asked for, minus any
        # `provider/` prefix bifrost may not have stripped, so a client
        # comparing request and response model names is not surprised.
        model = str(request.get("model") or MODEL).split("/")[-1]
        created = int(time.time())
        completion_id = "chatcmpl-mock"

        # `script` is set for every path that reaches here: only /v1/embeddings
        # leaves it None, and that path returned above.
        if request.get("stream"):
            self._stream(completion_id, created, model, script)
        else:
            self._unary(completion_id, created, model, script)

    def _tool_create_item(self, path: str) -> None:
        """`POST /tool/items` — the EFFECTFUL operation, journaled before it answers.

        Journaled unconditionally, exactly as the LLM path is, because the
        assertion this route exists for is a NEGATIVE one: a rejected
        sensitive-tool call must leave NO entry here. An entry written only on
        success could not tell "never called" from "called and refused".
        """
        length = int(self.headers.get("Content-Length") or 0)
        if length < 0 or length > MAX_TOOL_BODY_BYTES:
            self._send(413, {"error": {"message": "body too large", "type": "invalid_request_error"}})
            return
        raw = self.rfile.read(length) if length else b""
        _record_tool({
            "method": "POST",
            "path": path,
            "operation": TOOL_CREATE_OPERATION,
            # Bounded and decoded leniently: the point of recording it is to
            # show a call happened, and a body this server cannot decode must
            # not become a 500 that reads as a tool outage.
            "body": raw.decode("utf-8", "replace")[:1024],
            "at": time.time(),
        })
        self._send(201, TOOL_CREATE_BODY)

    def _images_generations(self) -> None:
        """`POST /v1/images/generations` (or its Azure alias) — what the
        imagegen toolkit calls (#864).

        The gateway's `POST /llm/v1/images/generations` route
        (services/elitea-llm-gateway) forwards here through Bifrost exactly the
        way `/v1/chat/completions` does for text. Without this route the
        toolkit's `generate_image` tool reaches the gateway, the gateway
        reaches this upstream, and the upstream answers 404 — the same class of
        gap `_embeddings` exists to close for the index plane. Journaled
        unconditionally, like every other route here, so a request that never
        arrives leaves no entry rather than a silently missing one.
        """
        length = int(self.headers.get("Content-Length") or 0)
        if length < 0 or length > MAX_BODY_BYTES:
            self._send(413, {"error": {"message": "body too large", "type": "invalid_request_error"}})
            return
        try:
            request = json.loads(self.rfile.read(length) or b"{}")
        except json.JSONDecodeError:
            self._send(400, {"error": {"message": "invalid JSON", "type": "invalid_request_error"}})
            return

        prompt = request.get("prompt")
        if not isinstance(prompt, str) or not prompt:
            self._send(400, {"error": {"message": "prompt is required", "type": "invalid_request_error"}})
            return
        raw_model = request.get("model")
        model = str(raw_model).split("/")[-1] if isinstance(raw_model, str) and raw_model else IMAGE_MODEL
        requested_n = request.get("n")
        n = requested_n if isinstance(requested_n, int) and not isinstance(requested_n, bool) else 1
        if n < 1 or n > MAX_IMAGE_COUNT:
            self._send(400, {"error": {"message": "invalid n", "type": "invalid_request_error"}})
            return
        response_format = request.get("response_format") or "b64_json"
        if response_format not in ("b64_json", "url"):
            self._send(400, {"error": {"message": "invalid response_format", "type": "invalid_request_error"}})
            return

        _record({
            "path": "/v1/images/generations",
            "model": model,
            "credential": _credential_label(self.headers.get("Authorization") or ""),
            "prompt": prompt,
            "n": n,
            "response_format": response_format,
            "at": time.time(),
        })

        if response_format == "url":
            data = [{"url": f"http://mock-llm.invalid/images/{i}.png"} for i in range(n)]
        else:
            data = [{"b64_json": TINY_PNG_B64} for _ in range(n)]
        self._send(200, {"created": int(time.time()), "data": data})

    def _audio_error_marker(self, text: str) -> bool:
        """Answer a scripted provider error when the text names one."""
        for status, error_type in ((400, "invalid_request_error"),
                                   (402, "insufficient_quota"),
                                   (429, "rate_limit_error"),
                                   (503, "server_error")):
            if f"[[mock:http_{status}]]" in text:
                self._send(status, {"error": {
                    "type": error_type,
                    "message": "SYNTHETIC_PROVIDER_BODY_MUST_NOT_REACH_UI",
                    "code": f"fixture_{status}",
                }})
                return True
        return False

    def _audio_speech(self, path: str) -> None:
        """`POST /v1/audio/speech`: text in, raw audio out (the OpenAI contract)."""
        length = int(self.headers.get("Content-Length") or 0)
        if length < 0 or length > MAX_BODY_BYTES:
            self._send(413, {"error": {"message": "body too large", "type": "invalid_request_error"}})
            return
        try:
            request = json.loads(self.rfile.read(length) or b"{}")
        except json.JSONDecodeError:
            self._send(400, {"error": {"message": "invalid JSON", "type": "invalid_request_error"}})
            return
        text = request.get("input")
        if not isinstance(text, str) or not text:
            self._send(400, {"error": {"message": "input is required", "type": "invalid_request_error"}})
            return
        response_format = request.get("response_format") or "mp3"
        raw_model = request.get("model")
        _record({
            "path": path,
            "model": raw_model if isinstance(raw_model, str) else None,
            "credential": _credential_label(self.headers.get("Authorization") or ""),
            "input_chars": len(text),
            "voice": request.get("voice"),
            "response_format": response_format,
            "at": time.time(),
        })
        if self._audio_error_marker(text):
            return
        pcm = _speech_pcm(text)
        # "pcm" is the headerless form. Every other format is answered as WAV:
        # this mock encodes no mp3 or opus, and a browser's decodeAudioData
        # reads the container from the bytes, not from the requested format.
        if response_format == "pcm":
            body, content_type = pcm, "audio/L16; rate=24000; channels=1"
        else:
            body, content_type = _wav(pcm), "audio/wav"
        self.send_response(200)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _audio_transcription(self, path: str) -> None:
        """`POST /v1/audio/transcriptions`: multipart audio in, text out."""
        length = int(self.headers.get("Content-Length") or 0)
        if length <= 0 or length > MAX_AUDIO_BODY_BYTES:
            self._send(413, {"error": {"message": "body too large", "type": "invalid_request_error"}})
            return
        content_type = self.headers.get("Content-Type") or ""
        if not content_type.startswith("multipart/form-data"):
            self._send(400, {"error": {"message": "multipart/form-data is required", "type": "invalid_request_error"}})
            return
        fields, upload = _parse_multipart(content_type, self.rfile.read(length))
        if upload is None or not upload[1]:
            self._send(400, {"error": {"message": "file is required", "type": "invalid_request_error"}})
            return
        filename, audio = upload
        seconds = _wav_seconds(audio)
        _record({
            "path": path,
            "model": fields.get("model"),
            "credential": _credential_label(self.headers.get("Authorization") or ""),
            "filename": filename,
            "audio_bytes": len(audio),
            "audio_seconds": seconds,
            "language": fields.get("language"),
            "at": time.time(),
        })
        if self._audio_error_marker(fields.get("prompt") or ""):
            return
        response_format = fields.get("response_format") or "json"
        if response_format in ("text", "srt", "vtt"):
            body = TRANSCRIPT_TEXT.encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/plain; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        payload: dict = {"text": TRANSCRIPT_TEXT}
        if seconds is not None:
            # Duration usage: the denomination whisper-class models bill in.
            payload["usage"] = {"type": "duration", "seconds": round(seconds, 3)}
        self._send(200, payload)

    def _embeddings(self, request: dict) -> None:
        """`POST /v1/embeddings` — what the index plane's embedding hop calls.

        Without this route the toolkit's `index_data` run reaches the gateway,
        the gateway reaches this upstream, and the upstream answers 404 — which
        surfaces to the browser only as a generic
        `index.ingest.completed {"status":"error"}`, i.e. a whole-stack failure
        whose real cause is a missing four-line handler.
        """
        raw_input = request.get("input")
        if raw_input is None or raw_input == [] or raw_input == "":
            self._send(400, {"error": {"message": "input is required", "type": "invalid_request_error"}})
            return
        # A bare string, or a bare token-id list, is ONE input; a list of
        # strings or a list of token-id lists is a batch. The discriminator is
        # whether the first element is itself a str/list, which is exactly how
        # the OpenAI API disambiguates the same union.
        items = _split_embedding_inputs(raw_input)
        if len(items) > MAX_EMBEDDING_INPUTS:
            self._send(400, {"error": {"message": "too many inputs", "type": "invalid_request_error"}})
            return

        # `dimensions` is honoured when the caller asks (text-embedding-3
        # semantics) so a test can pin a width; otherwise the configured one.
        requested = request.get("dimensions")
        dimensions = EMBEDDING_DIMENSIONS
        if isinstance(requested, int) and not isinstance(requested, bool):
            if requested < 1 or requested > MAX_EMBEDDING_DIMENSIONS:
                self._send(400, {"error": {"message": "invalid dimensions", "type": "invalid_request_error"}})
                return
            dimensions = requested

        encoding_format = request.get("encoding_format") or "float"
        if encoding_format not in ("float", "base64"):
            self._send(400, {"error": {"message": "invalid encoding_format", "type": "invalid_request_error"}})
            return

        model = str(request.get("model") or EMBEDDING_MODEL).split("/")[-1]
        data = []
        prompt_tokens = 0
        for index, item in enumerate(items):
            key = _embedding_key(item)
            prompt_tokens += max(1, len(key.split()))
            data.append({
                "object": "embedding",
                "index": index,
                "embedding": _encode_embedding(_embedding_for(key, dimensions), encoding_format),
            })
        self._send(200, {
            "object": "list",
            "model": model,
            "data": data,
            # Non-zero for the same reason the completion path's are: the
            # gateway bills against them.
            "usage": {"prompt_tokens": prompt_tokens, "total_tokens": prompt_tokens},
        })

    def _unary(self, completion_id: str, created: int, model: str, script: _ChatScript) -> None:
        reply = script.reply
        # A tool call is an answer with NO content and finish_reason
        # `tool_calls`. Sending both would be a shape no provider produces, and
        # a client that reads content first would never dispatch the call.
        message: dict = {"role": "assistant", "content": reply or None}
        finish_reason = script.finish_reason
        if script.tool_calls is not None:
            message = {"role": "assistant", "content": None, "tool_calls": script.tool_calls}
            finish_reason = "tool_calls"
        self._send(200, {
            "id": completion_id,
            "object": "chat.completion",
            "created": created,
            "model": model,
            "choices": [{
                "index": 0,
                "message": message,
                "finish_reason": finish_reason,
            }],
            # Non-zero and deterministic: the gateway bills against these, so
            # zeros would make the billing path untestable.
            "usage": _usage_for(reply),
        })

    def _stream(self, completion_id: str, created: int, model: str, script: _ChatScript) -> None:
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        # Chunked rather than Content-Length: the body length is not known up
        # front, and HTTP/1.1 keep-alive without either framing hangs the client.
        self.send_header("Transfer-Encoding", "chunked")
        self.end_headers()

        def event(payload: dict) -> None:
            chunk = f"data: {json.dumps(payload)}\n\n".encode()
            self.wfile.write(f"{len(chunk):X}\r\n".encode() + chunk + b"\r\n")
            self.wfile.flush()

        base = {
            "id": completion_id,
            "object": "chat.completion.chunk",
            "created": created,
            "model": model,
        }
        # A CANCELLED run closes this socket from the other end while the loop
        # below is still writing. Without this the thread dies on a
        # BrokenPipeError traceback in the compose log, which reads as a mock
        # fault in exactly the test that MEANT to cut the stream off. The
        # cancellation is the expected outcome here, so it is swallowed;
        # nothing downstream can act on it because the reader is already gone.
        try:
            event({**base, "choices": [{"index": 0, "delta": {"role": "assistant"}, "finish_reason": None}]})
            if script.mode in ("incomplete_stream", "stream_error"):
                event({**base, "choices": [{"index": 0, "delta": {"content": "VALID_PARTIAL_OUTPUT"}, "finish_reason": None}]})
                if script.mode == "stream_error":
                    event({"error": {"type": "server_error", "message": "SYNTHETIC_PROVIDER_BODY_MUST_NOT_REACH_UI"}})
                self.wfile.write(b"0\r\n\r\n")
                self.wfile.flush()
                return
            if script.tool_calls is not None:
                # The whole call in ONE delta. OpenAI may split `arguments`
                # across chunks and a client must reassemble either way, but a
                # split adds nothing to test here and a partial JSON fragment
                # would be indistinguishable from a mock bug.
                event({**base, "choices": [{
                    "index": 0,
                    "delta": {"role": "assistant", "tool_calls": script.tool_calls},
                    "finish_reason": None,
                }]})
                event({**base,
                       "choices": [{"index": 0, "delta": {}, "finish_reason": "tool_calls"}],
                       "usage": _usage_for(script.reply)})
            else:
                # One word per chunk: a consumer that only ever sees a single
                # chunk is not actually exercising incremental streaming.
                if script.mode in ("continuation_exhaust", "request_growth"):
                    chunks = (script.reply[index:index + 1024] for index in range(0, len(script.reply), 1024))
                elif script.mode.startswith("continuation_"):
                    chunks = (script.reply[index:index + 17] for index in range(0, len(script.reply), 17))
                else:
                    chunks = (word + " " for word in script.reply.split(" "))
                for chunk in chunks:
                    event({**base, "choices": [{"index": 0, "delta": {"content": chunk}, "finish_reason": None}]})
                    if script.delay:
                        time.sleep(script.delay)
                event({**base, "choices": [{"index": 0, "delta": {}, "finish_reason": script.finish_reason}],
                       "usage": _usage_for(script.reply)})
            done = b"data: [DONE]\n\n"
            self.wfile.write(f"{len(done):X}\r\n".encode() + done + b"\r\n")
            self.wfile.write(b"0\r\n\r\n")
            self.wfile.flush()
        except (BrokenPipeError, ConnectionResetError):
            return

    def _load_chat(self, request: dict) -> None:
        """Answer one chat completion in load mode: a paced stream, or one tool call."""
        messages = request.get("messages") or []
        kind, tool_name = _load_plan(messages, _offered_tool_names(request))
        model = str(request.get("model") or MODEL).split("/")[-1]
        created = int(time.time())
        with _LOAD_LOCK:
            _LOAD_STATS["requests"] += 1
            _LOAD_STATS["tool_turns" if kind == "tool" else "text_turns"] += 1
        if not request.get("stream"):
            self._load_unary(model, created, kind, tool_name)
            return
        self._load_stream(model, created, kind, tool_name)

    def _load_unary(self, model: str, created: int, kind: str, tool_name: str | None) -> None:
        count = _load_token_count()
        message: dict = {"role": "assistant", "content": " ".join(f"t{i}" for i in range(count))}
        finish = "stop"
        if kind == "tool":
            message = {"role": "assistant", "content": None, "tool_calls": [_load_tool_call(tool_name)]}
            finish = "tool_calls"
        self._send(200, {
            "id": "chatcmpl-load", "object": "chat.completion", "created": created, "model": model,
            "choices": [{"index": 0, "message": message, "finish_reason": finish}],
            "usage": _load_usage(count),
        })

    def _load_stream(self, model: str, created: int, kind: str, tool_name: str | None) -> None:
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Transfer-Encoding", "chunked")
        self.end_headers()
        with _LOAD_LOCK:
            _LOAD_STATS["open_streams"] += 1
            if _LOAD_STATS["open_streams"] > _LOAD_STATS["peak_open_streams"]:
                _LOAD_STATS["peak_open_streams"] = _LOAD_STATS["open_streams"]
        finished = False
        try:
            head = (
                '{"id":"chatcmpl-load","object":"chat.completion.chunk","created":%d,"model":%s,"choices":[{"index":0,'
                % (created, json.dumps(model))
            )

            def send(delta: str, finish_reason: str | None, usage: dict | None = None) -> None:
                tail = ',"usage":' + json.dumps(usage) if usage else ""
                finish_text = json.dumps(finish_reason) if finish_reason else "null"
                raw = ("data: " + head + '"delta":' + delta + ',"finish_reason":' + finish_text + "}]" + tail + "}\n\n").encode()
                self.wfile.write(f"{len(raw):X}\r\n".encode() + raw + b"\r\n")

            send('{"role":"assistant"}', None)
            if kind == "tool":
                # One token interval, then the whole call in one delta.
                time.sleep(1.0 / LOAD_TOKENS_PER_SECOND)
                call = dict(_load_tool_call(tool_name), index=0)
                send(json.dumps({"role": "assistant", "tool_calls": [call]}), None)
                send("{}", "tool_calls", _load_usage(1))
            else:
                count = _load_token_count()
                started = time.monotonic()
                interval = LOAD_TURN_SECONDS / count
                for index in range(count):
                    # Paced against the start, not by a fixed sleep, so the time
                    # the writes take does not stretch the turn.
                    wait = started + (index + 1) * interval - time.monotonic()
                    if wait > 0:
                        time.sleep(wait)
                    send('{"content":"t%d "}' % index, None)
                send("{}", "stop", _load_usage(count))
            done = b"data: [DONE]\n\n"
            self.wfile.write(f"{len(done):X}\r\n".encode() + done + b"\r\n0\r\n\r\n")
            self.wfile.flush()
            finished = True
        except (BrokenPipeError, ConnectionResetError):
            pass
        finally:
            with _LOAD_LOCK:
                _LOAD_STATS["open_streams"] -= 1
                _LOAD_STATS["completed_streams" if finished else "aborted_streams"] += 1


def main() -> None:
    if LOAD_MODE:
        # The default listen backlog is 5: a ramp of a thousand new streams in a
        # second would see refused connections that are the mock's, not the
        # system under test's. Only load mode asks for more.
        ThreadingHTTPServer.request_queue_size = 4096
    server = ThreadingHTTPServer((HOST, PORT), Handler)
    print(f"elitea mock LLM listening on :{PORT} (model={MODEL})", flush=True)
    server.serve_forever()


if __name__ == "__main__":
    main()

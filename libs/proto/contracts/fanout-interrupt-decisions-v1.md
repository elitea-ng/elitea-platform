# Fan-out interrupt decisions v1

Status: **v1.1**, 2026-10-16 (Wave 2a-2). v1 was the Wave 1 draft of 2026-10-08 (Track D2). v1.1 adds the coalesced
progress frame (section 9.1), the fan-out join entry and On Error setting (section 8a), the pause-progress marker
(section 9.2), the mixed-pause rule (section 9.3), Main's card ingestion rules (section 4.1), the private-route status
codes (section 7.1), the `fanout_wake` claim opt-in (section 8.1), and removes the Main API flag (section 10). Every
v1 schema `$id` is unchanged; v1.1 only adds schemas. Section 14 lists the v1.1 decisions.
Producers and consumers: Worker (Wave 2 `FanoutRunner`), Main (Track M2 ledger and API, Wave 2 wiring), Web
(Wave 2). Runtime design: `services/elitea-worker-rust/docs/fanout-v2-runtime-design.md`.

The versioned JSON schemas under `libs/jsonschema/runtime/v1/fanout-*.schema.json` own every HTTP/JSON and frame
metadata shape in this document. Where this text and a schema disagree, the schema wins and this text is a bug.
Canonical fixtures live in `libs/jsonschema/runtime/v1/fixtures/fanout-*`. The Go test
`services/elitea-main/internal/runtimecontracts/schemas_test.go` validates them in CI (see "Conformance").

## 1. Scope

This contract replaces the complete-decision-set resume for every human interrupt. One card is one interrupt. Each
card is decided, delivered, applied and consumed on its own. Siblings keep running. Nothing waits for a complete set.

It covers five interrupt kinds:

| `kind` | Today's guardrail (`display.guardrail_type`) | Actions |
|---|---|---|
| `tool_guard` | `sensitive_tool` | `approve`, `reject`, `edit`, `block_with_comment` |
| `hitl_node` | `pipeline_hitl` (HITL node), `pipeline_static` (static pause) | `approve`, `reject`, `edit`; `continue` for a static pause |
| `ask_user` | `clarifying_question` | `answer` |
| `delegated_auth` | `mcp_auth` | `authorize`, `skip` |
| `external_condition` | `external_condition` | `continue` (Main decides it; a person only through Continue now) |

`external_condition` (ADR-0045 Amendment 1) is raised by Main, not by a Worker frame: a root run that called
`wait_for_ci` and whose wait Main admitted ends `PAUSED_HITL`, and Main raises the card in the transaction that
accepts that terminal, with the run's claim as the raiser. Main decides it (decider: the system actor of shared 0211)
when the condition holds or the wait times out, and writes a `condition_resume` wake keyed
`continue-condition/{response}/{wait_id}`. Every other decision on it is refused (409
`interrupt_action_not_allowed`). It is consumed by the claim of the resumed run when that run settles.

The action vocabulary is today's (`services/elitea-main/internal/application/agentexecution/continue.go:926-937`;
`services/elitea-worker-rust/src/agents/direct_hitl.rs:132-142`). `continue` is new: a static pause today resumes
through a typed chat message (`src/agents/graph/static_pause.rs:24,228-250`). In the ledger the same text is the
decision `value`.

It covers two scopes:
- **Fan-out members.** A Parallel branch or a Map item, at any depth inside that member.
- **Coordinator (root) pauses.** User decision (PLAN §6 answer 2): root, non-fan-out pauses move to the same ledger in
  Wave 2, right after fan-out. Coordinator cards use the same schemas with an **empty hierarchy**
  (`parent_agent_name: null`, `parent_agent_call_id: null`, `parent_agent_path: []`) and `fanout_v1: null`. The
  interrupt `kind` is always set: the ledger needs it, and the brief's "kind set to empty" is read as the fan-out
  `fanout_v1.kind` ("no fan-out metadata"). Confirmed (section 13).

Out of scope: progress coalescing and scheduling (runtime design), node recovery (`node-recovery-v1.md`, lands with
#1084), effect receipts (Gate 6).

## 2. Schemas

All `$id`s are `elitea.pipeline.<stem>.v1`. Cross-schema `$ref` uses the `$id`.

| Schema stem | Carried in | Producer → consumer |
|---|---|---|
| `fanout-member` | `fanout_v1` object inside cards and frames | Worker → Main, Web |
| `fanout-hierarchy` | the existing `parent_agent_*` fields (definition source) | Worker → Main, Web |
| `fanout-interrupt-card` | `agent_interrupt_pending` frame, `response_metadata.interrupt_card_v1`; ledger `display`; list API | Worker → Main → Web |
| `fanout-interrupt-list` | `GET …/interrupts` response | Main → Web |
| `fanout-interrupt-decision-request` | `POST …/interrupts/{interruptKey}/decision` body | Web → Main |
| `fanout-interrupt-decision-result` | 200 body of the decision POST | Main → Web |
| `fanout-interrupt-error` | 400 / 404 / 409 body of the decision API | Main → Web |
| `fanout-interrupt-fetch` | private fetch response | Main → Worker |
| `fanout-interrupt-ack-request` | private ACK body | Worker → Main |
| `fanout-interrupt-ack-result` | private ACK response | Main → Worker |
| `fanout-interrupt-resolved` | `agent_hitl_resolved` frame, `response_metadata.interrupt_resolved_v1` | Main → Web |
| `fanout-member-status` | `agent_fanout_member` frame, `response_metadata.fanout_member_status_v1` | Worker → Main → Web |
| `fanout-parked` | terminal frame of a parked execution, `response_metadata.fanout_parked_v1` | Worker → Main → Web |
| `fanout-wake` | `payload.meta.fanout_wake_v1` of a wake continuation | Main → Worker |
| `fanout-progress` (v1.1) | `agent_fanout_progress` frame, `response_metadata.fanout_progress_v1` | Worker → Main → Web |
| `fanout-join-entry` (v1.1) | one entry of the ordered collection a fan-out node joins (node output) | Worker (graph state) |
| `fanout-interrupt-key-vectors` | test vectors only | — |

Common grammar:
- Digests and request ids are lowercase 64-hex, never all zeros.
- `execution_id` is 32 lowercase hex (Main `currentRuntimeID`). `response_message_id` is a nonzero 36-character UUID.
  They are never interchangeable (same rule as node recovery).
- Revisions are integers `1..9223372036854775807`. `decision_revision` may be 0 (nothing decided yet).
- Free text has no C0/C1 controls, U+2028 or U+2029. Decision `value` allows tab, LF and CR.
- Unknown keys, wrong types and out-of-range values fail. Every object is closed and every string, array and number
  is bounded (enforced mechanically by the conformance test).

## 3. Identity

### 3.1 `interrupt_key` (Worker-minted, opaque to Main)

```
interrupt_key = lowercase_hex(SHA-256(
  "elitea.graph.fanout-interrupt.v1" 0x00
  || LP(root_thread) || LP(fanout_node_id) || U64(step) || LP(config_digest) || U64(ordinal)
  || LP(child_thread) || LP(child_paused_checkpoint_id) || LP(interrupt_id) || LP(tool_call_id)))
LP(s)  = u32 big-endian byte length of UTF-8 s, then the bytes
U64(n) = u64 big-endian
```

- `root_thread`: the conversation's root graph thread. `fanout_node_id`, `step`, `config_digest`: the fan-out node,
  its super-step and its compiled config digest. `ordinal`: 1-based member ordinal.
- `child_thread`: the **frozen** child thread (Track C1: identity is frozen at occurrence creation and never derived
  from `execution_id`, generation or claim). `child_paused_checkpoint_id`: the child checkpoint that holds the pause.
- `interrupt_id`, `tool_call_id`: the existing per-interrupt identity; `tool_call_id` is `""` when there is none.
- **Coordinator cards** use the same function with `fanout_node_id = ""`, `step = 0`, `config_digest = ""`,
  `ordinal = 0`, `child_thread = root_thread` and the root's paused checkpoint id.

A new pause of the same child (a later checkpoint) is a new key. Rewind or regenerate creates a new occurrence, new
children and therefore new keys. A worker restart or a continuation execution re-derives the same key, so a decision
survives both. Main never parses or recomputes the key. Vectors: `fanout-interrupt-key-vectors-v1.json` (includes a
Map ordinal 64 case with a non-ASCII `tool_call_id` and the coordinator case).

### 3.2 `interrupt_id`

The existing Worker interrupt id stays on the card because Web merges and keys cards by it
(`apps/elitea-web`, Track W). The Worker must keep it unique within one root response. Main refuses a raise whose
`interrupt_id` equals another open card's id under a different key (typed fault, no row). Grammar: printable ASCII,
1–512 characters, so the schema bound equals Main's existing 512-byte bound (`continue.go:188,211,342`).
ASSUMPTION: every Worker interrupt id is ASCII (provider tool-call ids and digests); Wave 2 asserts it in a test.

### 3.3 Member hierarchy tier (user decision, PLAN §6 UI correction)

Fan-out members render exactly like today's EliteaUI sub-agent instances. No new visual container exists.
- Each member adds **one** tier to the existing `parent_agent_path` (`src/agents/events.rs:5761-5769` shape
  `{name, call_id, sibling_ordinal}`). Enclosing tiers (for example an agent that owns the pipeline) come first.
- `name`: the worker's display name (saved agent name for an Agent worker; node id for LLM and Pipeline workers).
- `call_id = "fo1_" + lowercase_hex(SHA-256("elitea.graph.fanout-member-call.v1" 0x00 || LP(child_thread)))`. It is
  stable across restarts and continuations because `child_thread` is frozen. Vectors in the same fixture.
- `sibling_ordinal`: the 1-based member ordinal, the backend-authoritative ordinal used by `computeBreadcrumbs`.
  Required on the member tier: when `fanout_v1` is present the schema requires at least one tier with
  `sibling_ordinal`. It must equal `fanout_v1.ordinal`; JSON Schema cannot express that, so producers and Wave 2
  consumer tests check it.
- Labels therefore come out of the existing breadcrumb contract unchanged: three branches of `Researcher` that call
  `Sub` render `Researcher (1) ▸ Sub`, `Researcher (2) ▸ Sub`; distinct branch names are not numbered; leaf tiers are
  never numbered. Cards bucket by `parent_agent_call_id` as today
  (`EliteaUI/src/[fsd]/features/chat/lib/hooks/useApplicationAnswerState.hooks.js:292-349`).
- Bounds that change in Wave 2: `parse_agent_path_tier` accepts `sibling_ordinal` 1..16 today (`events.rs:5725-5759`,
  `MAX_TOOL_CALLS_PER_MODEL_TURN` `events.rs:50`). The member tier needs 1..64 (Map). The schema allows 1..64 on every
  tier; the Worker widens its parser for fan-out tiers. The member tier counts toward `MAX_AGENT_PATH_TIERS = 6`
  (`events.rs:108`), so the compiler must reject a fan-out worker whose nested agent depth would exceed it.

### 3.4 `fanout_v1` (additional metadata only)

`{kind: parallel|map, node, activation, member, ordinal, total}`. It feeds grouping counters and the Map status
buckets for more than 16 items (PLAN §6 answer 5). It never creates a container and carries no item content.
- `activation`: 16 lowercase hex, the first 64 bits of
  `SHA-256("elitea.graph.fanout-activation-label.v1" 0x00 || LP(private activation identity))`.
- `member`: the Parallel branch id, or the decimal 0-based Map item index (`0`–`63`).
- `ordinal`: 1-based, equal to the member tier's `sibling_ordinal`. `total`: member count.
- Parallel: `ordinal`, `total` ≤ 16. Map: ≤ 64.

## 4. Interrupt card (raise)

The Worker raises a card in a **non-terminal** `agent_interrupt_pending` frame as soon as a child pauses. Fields
(schema `fanout-interrupt-card`): `interrupt_key`, `interrupt_id`, `kind`, `available_actions` (1–4, unique, legal for
the kind), `payload_sha256` (digest of the Worker's full private pending object), `display`, the three hierarchy
fields and `fanout_v1`.

`display` is closed and holds only fields the current card shows: `message` (≤8 KiB), `guardrail_type`, `node_name`,
`tool_name`, `toolkit_name`, `toolkit_type`, `action_label`, `tool_call_id`, `tool_args_json` (≤16 KiB, the canonical
JSON text the card shows), `argument_digest` (optional, `sha256:` and 64 lower-case hex digits: the Worker's digest of
the call's arguments before masking, which the approval ledger records), `policy_message`, `interaction_type`, `edit_state_key`, and `server_url` (https only) for
auth. Headers such as `www_authenticate`, tokens, resource metadata and checkpoint ids are never in a card. The
canonical card is at most 32 KiB; Main enforces bytes.

Coherence the schema enforces: hierarchy is null/null/[] or name/call_id/≥1 tier; a card with `fanout_v1` has at
least one tier carrying `sibling_ordinal`; `available_actions` and `display.guardrail_type` match `kind`; a static
pause (`pipeline_static`) offers only `continue`, and a HITL node (`pipeline_hitl`) only `approve`, `reject`, `edit`.

### 4.1 Card ingestion in Main (v1.1)

- The frame is a NodeEvent of `type` `agent_interrupt_pending`. Its `response_metadata.interrupt_card_v1` is the card.
  The frame may also carry the hierarchy fields, `fanout_v1` and `pause_progress` (section 9.2) for Web; Main reads only
  the card. A frame that also carries a legacy pause member (`hitl_interrupt`, `hitl_interrupts`,
  `authorization_requests`, `parallel_pause_v1`, `node_recovery_required_v1`) is refused as invalid output.
- Main raises the card into the ledger **in the transaction that accepts the frame**, after the frame's fence, sequence
  and response binding (`stream_id`, `message_id`, `execution_generation`, `sio_event`) are checked. The root response is
  the execution's bound `client_message_id`; the frame never names it. A refused raise refuses the frame, so the frame
  and its card are durable together or not at all.
- Idempotent on `(root_response_id, interrupt_key)` with byte equality of the canonical card and frontier (section 5).
  A replayed frame (same event id) is a no-op before the raise runs.
- **Private frontier without a private channel.** The raw frozen child thread never leaves the Worker. Main stores the
  frontier `{child_thread, fanout_node, ordinal}` derived from the card: `child_thread` is the leaf (last) member
  tier's `call_id` (`fo1_…`, a digest of the frozen child thread, section 3.3), `fanout_node` is `fanout_v1.node`,
  `ordinal` is `fanout_v1.ordinal`. A member card (`fanout_v1` non-null) carries 1–6 ordered tiers in
  `parent_agent_path`, including 1–6 unique `fo1_` tiers (each with `sibling_ordinal` in `1..64`); the leaf `fo1_`
  tier's `sibling_ordinal` must equal `fanout_v1.ordinal`. A coordinator card (`fanout_v1: null`) carries no `fo1_`
  tier.
- **Coordinator cards are refused until root pauses move** (section 10): a card with `fanout_v1: null` in an
  `agent_interrupt_pending` frame is invalid output in v1.1, so a response never has two pause authorities.

## 5. Ledger (Main)

Track M2 builds this; Wave 2 wires it.

```
elitea_runtime.execution_interrupts
  PRIMARY KEY (root_response_id, interrupt_key)
  project_id, conversation_id, raising execution_id + generation, kind, available_actions,
  frontier JSONB (private: child thread, ordinal, fan-out node; never returned to a client),
  card_json (canonical card bytes, ≤32768), payload_sha256,
  state  PENDING | DECIDED | CONSUMED | CANCELLED | SUPERSEDED,
  revision BIGINT, request_id, decision_json (canonical decision body, ≤8192, no secrets),
  decided_by, decided_at, consumed_claim_id, consumed_checkpoint_id, consumed_at, closed_at,
  source_event_id UNIQUE
elitea_runtime.execution_interrupt_audit
  (root_response_id, interrupt_key, transition RAISED|DECIDED|CONSUMED|CANCELLED|SUPERSEDED,
   actor_id or claim_id, at)
per-response decision_revision BIGINT (side table or existing response-level row)
```

| From | Event | To | Revision |
|---|---|---|---|
| — | accepted `agent_interrupt_pending` | `PENDING` | 1 |
| `PENDING` | decision POST (CAS on `expected_revision`) | `DECIDED` | +1; response `decision_revision` +1 |
| `DECIDED` | ACK `applied` | `CONSUMED` | +1 |
| `DECIDED` | ACK `stale` | `SUPERSEDED` | +1 |
| `PENDING`, `DECIDED` | stop, cancel, fail-after-drain | `CANCELLED` | +1 |
| `PENDING`, `DECIDED` | regenerate, rewind, new turn | `SUPERSEDED` | +1 |

CHECK coherence, modelled on `services/elitea-main/migrations/shared/0146_node_recovery_control.sql:56-57`:
- `PENDING`: decision, consumption and `closed_at` columns are all NULL; `revision = 1`.
- `DECIDED`: `request_id`, `decision_json`, `decided_by`, `decided_at` NOT NULL; consumption columns NULL.
- `CONSUMED`: decision columns and `consumed_claim_id`, `consumed_checkpoint_id`, `consumed_at` NOT NULL.
- `CANCELLED`, `SUPERSEDED`: `closed_at` NOT NULL; consumption columns NULL; decision columns either all NULL or all
  NOT NULL.

Rules:
- **Raise is idempotent** on `(root_response_id, interrupt_key)`. A byte-identical replay is a no-op. Different bytes
  under the same key are a typed fault (no update).
- **Open cap.** At most 16 open cards (`PENDING` or `DECIDED`) per root response. This is exact: the Worker counts a
  card as open until it is consumed and stops admitting work at 16 (same bound as `MAX_PAUSE_CARDS`,
  `src/agents/graph/parallel.rs:38`, and `maxCurrentHITLDecisions`, `continue.go:22`). A raise beyond the cap is a
  typed fault. The plan said "16 PENDING"; counting `DECIDED` too is the exact form (confirmed, section 13).
- **Secrets.** `decision_json` holds the canonical decision body. Delegated auth stores a token-store reference
  (`credential_ref`), never a token. ASSUMPTION: the existing MCP token store can return a short opaque reference;
  Wave 2 confirms its API.
- Cancellation and supersede run in the same transaction as the stop/regenerate (pattern
  `services/elitea-main/internal/db/queries/agent_cancel.sql:53-55`, the `cancelled` CTE). A dead fence then blocks any late ACK.

## 6. Public decision API

```
GET  /api/v2/elitea_core/task/prompt_lib/{projectID}/{responseMessageID}/interrupts
POST /api/v2/elitea_core/task/prompt_lib/{projectID}/{responseMessageID}/interrupts/{interruptKey}/decision
```

Same prefix and RBAC as node recovery: GET uses `models.applications.task.get`, POST uses
`models.chat.messages.create`. Main rechecks the original actor's conversation ownership and membership, the active
user and project, **inside** the transaction. Wave 1 registered the handlers behind a Main flag; v1.1 deletes the
flag and the handlers are always registered (decision D3).

**GET** returns schema `fanout-interrupt-list`: the open cards (`PENDING`, `DECIDED`) with state and revision, and the
response's `decision_revision`. Web uses it on reload and to reconcile.

**POST** body is `fanout-interrupt-decision-request`: `{request_id, expected_revision, action, value[, credential_ref]}`.
- The canonical body is at most 8192 bytes (Main checks bytes; `value` is also capped at 8192 characters).
- `approve`, `reject`, `authorize`, `skip`: `value` is `""`. `edit`, `block_with_comment`, `answer`, `continue`:
  `value` is non-empty. `credential_ref` is required for `authorize` and forbidden otherwise.
- `action` must be in the card's `available_actions`.
- `expected_revision` is the row revision the client saw. A `PENDING` row always has revision 1 in v1.

Transaction: lock the root response row, then the card row; recheck RBAC; then:

| Row state | Request | Result |
|---|---|---|
| `PENDING`, revision matches | — | `DECIDED`, revision+1, `decision_revision`+1, audit `DECIDED`; 200 `replay:false` |
| any decided state | same `request_id`, byte-identical canonical body | 200 `replay:true` with the current state (`DECIDED` or `CONSUMED`) |
| anything else | — | 409 `agent_interrupt_already_resolved` |
| no such card for this response | — | 404 `agent_interrupt_not_found` |
| body or action invalid | — | 400 `agent_interrupt_invalid_decision` |

Error bodies follow `fanout-interrupt-error` (`{error, message, retryable:false}`), the same envelope family as the
existing `agent_hitl_already_resolved` (`services/elitea-main/internal/api/v2/agentexecution/route.go:603-620`). The
brief's name `already_resolved` is spelled `agent_interrupt_already_resolved` so Web's existing `*_already_resolved`
handling applies. Web treats 409 as "quietly consumed": it drops the card, shows no error and never falls back to the
socket.

After commit Main emits `agent_hitl_resolved` (section 9), so other tabs drop the card. If the execution is parked,
the same transaction admits the wake continuation (section 8).

**8 KiB decision cap (confirmed, section 13):** today an `edit`/`answer` value may be 256 KiB
(`maxCurrentHITLValueBytes`, `continue.go:21`). The ledger keeps the 8 KiB cap: a larger body is refused with 400
`agent_interrupt_invalid_decision`, and no content-reference path is added. When root pauses move to the ledger in
Wave 2 this is a deliberate tightening of today's root limit.

## 7. Private Worker routes

Same transport as node recovery control (`libs/proto/contracts/node-recovery-v1.md`, lands with #1084): the private
mTLS HTTPS content listener, the verified workload certificate, `X-Elitea-Claim-Id` and `X-Elitea-Fence` (32 bytes,
base64 RawURL, no padding). Main rechecks the current live claim and session, the immutable manifest, the original
actor's permissions, the deadline and "no terminal result" under the job lock, and repeats the authority lookup with
the DB clock after taking the lock. The claim must be an ordinary `RUNNING` claim: the first claim (`NONE`) or a
reclaim with model-checkpoint recovery (`AGENT_MODEL_CHECKPOINT`, how production reclaims a run after process loss); a
`NODE_RECOVERY` claim is refused.
One bounded attempt per call, no redirects, no automatic network retry.

```
POST /executions/{executionID}/generations/{generation}/interrupts/fetch   (empty body)
POST /executions/{executionID}/generations/{generation}/interrupts/ack     (fanout-interrupt-ack-request)
```

**Fetch** returns `fanout-interrupt-fetch`: every `DECIDED` row of the execution's root response, at most 16, each
canonical entry at most 64 KiB, plus `decision_revision`. It never returns `decided_by` or the private frontier.
Each entry carries `decision_sha256`:

```
decision_sha256 = lowercase_hex(SHA-256(canonical_json({
  action, credential_ref (null when absent), interrupt_key, request_id, revision, value })))
```

Canonical JSON (shared with `services/elitea-worker-rust/docs/http-action-node-design.md` §6): object keys sorted by
UTF-8 bytes at every level, compact, exact integers, strings escaped only for `"`, `\` and characters below U+0020
(short forms `\b \t \n \f \r`, otherwise `\u00xx` lowercase), every other character raw UTF-8 (including U+2028,
U+2029 and `<>&`), no trailing newline. Rust `serde_json` and Python `json.dumps(sort_keys=True,
separators=(",",":"), ensure_ascii=False)` produce it directly. Go `encoding/json` does not (it always escapes U+2028
and U+2029), so Main uses a small canonical writer; the conformance test contains a reference one. Fixtures:
`fanout-interrupt-fetch-v1.json` (the Go test recomputes the digests).

When the Worker fetches:
- **Live:** only while the activation has at least one open card, every 1 s, backing off to 5 s while fetches return
  nothing new; reset to 1 s when a new card opens. Zero fetches while no card is open.
- **Restore:** once, immediately, whenever a fan-out (or coordinator pause) restores, including in a wake continuation.
- Before parking: one final fetch (section 8).

**Apply rule (Worker).** For each fetched decision the Worker loads the child's latest checkpoint and applies the
decision only if it is `Paused` at exactly the card's `child_paused_checkpoint_id` with that `interrupt_id`. It then
re-invokes the child with resume controls. When the child's next checkpoint is saved it ACKs `applied` with that
`child_checkpoint_id`. If the child's latest checkpoint has already moved past the pause (the decision was applied
before a crash) it ACKs `applied` with the current checkpoint id; no second resume happens. If the card can no longer
apply (wrong pause, child completed, occurrence superseded) it ACKs `stale`. A decision for a child that is running
(a multi-card Agent child between pauses) is held until that child pauses again or finishes.

**ACK** body: `{interrupt_key, request_id, revision, decision_sha256, outcome, child_checkpoint_id}`; `applied` needs
a checkpoint id, `stale` has `null`. `revision` and `decision_sha256` must equal the fetched values. Result
`fanout-interrupt-ack-result`: `applied` → `CONSUMED`, `stale` → `SUPERSEDED`, revision+1, audit row with the claim.
Main stores the exact canonical ACK bytes; a byte-identical replay under a current fence returns `replay:true`;
a conflicting replay is 409.

### 7.1 Transport details (v1.1)

- Paths are under the private content listener next to `…/node-recovery/control` and `…/node-recovery/ack`; the
  `generation` path segment is the decimal claim generation and must equal the claim's. No query string is accepted.
- Headers: `X-Elitea-Claim-Id` (the claim id of the receipt) and `X-Elitea-Fence` (the 32-byte fence token, base64
  RawURL, no padding). The workload identity comes only from the verified mTLS peer certificate.
- **Fetch** has an empty body (`Content-Length: 0`, no transfer encoding). **ACK** body is at most 1024 bytes and must
  validate against `fanout-interrupt-ack-request`.
- Responses are `application/json`, `Cache-Control: no-store`, written in the canonical form of section 7: fetch →
  `fanout-interrupt-fetch`, ACK → `fanout-interrupt-ack-result`.
- Status codes (bodies are fixed text, never ledger data; the Worker branches on the status only):

| Status | Meaning | Worker reaction |
|---|---|---|
| 200 | fetch result or ACK result (including `replay:true`) | apply / done |
| 400 | malformed request: non-empty fetch body, query string, ACK body invalid or over 1024 bytes | typed fault, no retry |
| 403 | claim refused: bad headers or certificate, or the claim is not the live ordinary `RUNNING` claim (released, expired, stale fence, older claim, `NODE_RECOVERY` claim, desired state not `RUNNING`, deadline passed, terminal result present, the original actor lost `models.chat.messages.create`) | control stop (as lease loss); never a business failure |
| 404 | ACK names no card of this execution's root response | typed fault, no retry |
| 409 | ACK conflicts: the card is not `DECIDED` at that revision, `request_id`/`decision_sha256` differ, or a different ACK is stored | typed fault, no retry |
| 503 | listener busy (bounded concurrency) or ledger unavailable | next tick (live) or one later attempt (restore) |

- The claim authority is **one shared query** for node recovery control and the ledger (FU-063), parameterised by the
  claim's recovery mode: node recovery accepts only `NODE_RECOVERY` claims with desired state `SUSPENDED` or
  `RUNNING`; the ledger accepts only ordinary claims (`NONE` or `AGENT_MODEL_CHECKPOINT`) with desired state `RUNNING`. It runs twice under the job
  lock so the second evaluation uses the database clock after the locks are held.

## 8. Park and wake

The Worker parks the execution as soon as nothing can run: no running child, admission closed or exhausted, at least
one open card, and a final fetch that returned nothing new. The terminal frame carries `fanout_parked_v1`
(`fanout-parked`): the pending `{interrupt_key, interrupt_id}` list and `decision_revision_seen` (the revision of the
last fetch). Web reconciles its open cards against this list and never creates cards from it.

Main closes the park/decide race under the **response row lock** (both the paused-finalize transaction and the
decision transaction take it):
- Park settlement: if `decision_revision > decision_revision_seen` or any card is `DECIDED`, admit one continuation in
  the same transaction; otherwise record the response as parked.
- Decision on a parked response: admit one continuation in the same transaction.
- A partial unique index allows **one active continuation per response**. A decision that arrives while a
  continuation is queued or running is picked up by that continuation's restore fetch.

The continuation is a new continuation kind `fanout_wake` (new value next to `hitl`, `authorization`, `output_limit`,
`static` in `CurrentContinuationKind`, `continue.go:32-38`), idempotency key
`continue-interrupt/{responseMessageID}/{decision_revision}`. Its payload carries **no decisions**, only
`payload.meta.fanout_wake_v1 = {schema, response_message_id, decision_revision, parked_execution_id,
parked_generation}` (`fanout-wake`). The Worker re-enters the pending fan-out node and fetches. A wake re-enters a root
checkpoint written by another execution only when that writer is exactly `[parked_execution_id, parked_generation]`;
any other writer is refused (`graph.fanout.wake_without_park`).

### 8.1 Wake admission (v1.1)

- `payload` is `AgentExecutionInputV1` and `meta` is its `meta` JSON member (`libs/proto/elitea/runtime/v1/agent.proto`).
  A wake input has `hitl_resume: false`, `should_continue: false`, empty `user_input`, no `hitl_decisions`, and
  `meta.fanout_wake_v1` as above; every other frozen field is the parked execution's. A wake carries **no decision and
  no interrupt kind**: the continuation fetches every `DECIDED` card, whatever its kind (section 9.3).
- Durable intent first. The decision or park-settlement transaction writes one wake row
  (`elitea_runtime.execution_interrupt_wakes`) keyed by `(root_response_id, decision_revision)`; a partial unique index
  allows **one active wake per response** (`state IN ('QUEUED', 'ADMITTED')`). The row is the outbox: Main admits the
  continuation job from it after commit and again from a sweep, through the ordinary continuation admission with the
  idempotency key above, so a lost commit acknowledgement or a crash between the two steps produces exactly one job.
  The row moves to `ADMITTED` with the job's execution id, and to `DONE` when that execution settles or parks.
- Claim opt-in: a Worker sets `ClaimCommandRequestV1.fanout_interrupt_decisions = true`
  (`libs/proto/elitea/runtime/v1/control.proto`) when it implements this contract. Main never grants a `fanout_wake`
  job to a claim without it (the claim is answered retry-later, so an older Worker in a rolling deploy cannot run a wake
  as a fresh turn).
- **Parked terminal frame (Main wiring).** The parked execution ends with the existing paused terminal: terminal state
  `PAUSED_HITL`, result artifact `node-event:{execution}:hitl-interrupt`, NodeEvent `type` `agent_hitl_interrupt`, a
  non-empty `content` string, `response_metadata.thread_id` and `response_metadata.fanout_parked_v1`. It carries none of
  `hitl_interrupt`, `hitl_interrupts`, `authorization_requests`, `parallel_pause_v1`, `node_recovery_required_v1`. Main
  validates the payload against `fanout-parked` and requires every `pending` entry to be a card of this response
  (`interrupt_key` and `interrupt_id`) and `decision_revision_seen` not to exceed the response's revision; otherwise the
  frame is refused as a result mismatch (never stored as a silent park). Main stores the canonical payload on the
  response and settles the park in the same transaction.
  A new turn can close a card while the run is live, and the Worker does not know this. Main accepts a `pending` entry
  whose card a new turn moved to `SUPERSEDED`, and leaves it out of the stored payload. If that leaves no entry, the
  payload names the response's other open cards. If the response has none, Main records no park and queues no wake: the response ends with `is_error` and `error_code` `CANCELLED`, and
  the execution settles as usual. A card that an acknowledgement or a cancel closed still refuses the frame.
- **Wake job (Main wiring).** The wake job is an ordinary agent execution of the parked execution's capability, actor,
  tenant and projects, bound to the same `client_stream_id`, `client_message_id` and `client_execution_generation`, with
  `sio_event` `chat_continue_predict`, and with `thread_id` set to the parked response's thread. Its input is the parked
  execution's frozen request entry (digest-checked) with only the §8.1 changes; `meta` keeps every frozen member except
  the static resume markers (`pipeline_static_resume_v1`, `pipeline_static_tool_resume_v1`). Main admits it after the
  queuing transaction commits and from a sweep every 5 s (16 rows per pass, `FOR UPDATE SKIP LOCKED`, a claimed row is
  skipped for 30 s on the database clock, at most 20 attempts). The original actor is rechecked at the claim and again
  inside the admission transaction; a wake that can never run ends `FAILED` with `failure_code` `actor_not_allowed`,
  `response_not_parked`, `parked_input_invalid`, `admission_refused` or `admission_exhausted`, and its cards stay
  `DECIDED`. An `ADMITTED` wake becomes `DONE` when its execution parks again, or lazily when its job is terminal.
- **New turn.** Admitting a new user turn in a conversation supersedes every open card of the conversation's earlier
  responses in the same transaction (queued wakes `FAILED` `response_superseded`, `agent_hitl_resolved` per card).
- **Live delivery of `agent_hitl_resolved`.** A park is terminal for the execution stream, and Web does not hold it
  open. After the deciding, stopping, regenerating or new-turn transaction commits (never before), Main:
  - publishes one `agent_hitl_resolved` event per resolution on the project SSE plane
    (`GET /api/v2/events/prompt_lib/{projectId}`), data = the `fanout-interrupt-resolved` object (never a value) plus
    `conversation_id` (the conversation uuid) and `root_response_id`;
  - publishes `agent_fanout_wake_admitted` `{conversation_id, root_response_id, execution_id, generation}` when a wake
    job is admitted, so open tabs attach to that execution's stream;
  - also wakes the replay stream of the response's latest execution, and keeps the durable replay-log copy for reload.

  Both project-plane events use their own audience-scoped family, the **conversation** family: NATS subject
  `elitea.events.project.<id>.conversation`, logical channel `project:<id>:conversation`, MAIN account, published by
  elitea-main only (`deploy/helm/nats/values.yaml`, `deploy/helm/nats/README.md`). The SSE route relays exactly these two
  types from it. Each frame names the conversation's readers (its author and user participants, computed in the
  committing transaction, at most 256); the relay delivers it only to a caller in that list and strips the list. Web
  receives them on the project stream it already holds, as SSE events named `agent_hitl_resolved` and
  `agent_fanout_wake_admitted`.
  A conversation with more readers gets no live copy. Live delivery is at most once; a lost event costs latency only
  (reload or the next frame reconciles).

## 8a. Fan-out join and On Error (v1.1, binding user decision 2026-10-12)

**Node setting `on_error`** on Parallel and Map: `continue` (default) or `stop`.
- `continue`: a failed member (after its own retries) becomes a failed join entry; the other members run to the end;
  the node succeeds with partial results and downstream Router, LLM or state modifier nodes decide. If **every** member
  fails the node fails.
- `stop`: fail-after-drain. Admission closes, running members drain, the node fails. Open cards of the activation
  become `CANCELLED`; paused members are never resumed for a doomed activation.
- Each member's terminal outcome is a durable receipt before the join; the join replays deterministically after a
  crash. Member order is declared order (Parallel) or item index (Map).

**Entry** (`fanout-join-entry`): one per member, in order.

```json
{"branch_id": "jira_branch", "node": "jira_agent", "status": "succeeded", "outputs": {"summary": "..."}}
{"index": 3, "node": "summarize", "status": "failed",
 "error": {"code": "graph.node_timed_out", "message_safe": "The item timed out.", "support_ref": "<32 hex>"},
 "partial_outputs": {"draft": "..."}}
```

- `branch_id` (Parallel) or `index` (Map, 0-based), never both. `node` is the member's worker node id.
- `error.code` is from the validated failure-code set; `message_safe` is fixed catalog text for the code (never model
  output, tool output, paths or values); `support_ref` is the first 128 bits of
  `SHA-256("elitea.graph.fanout-support-ref.v1" 0x00 || LP(child_thread))` in lowercase hex, so it is stable across
  replays and reveals nothing. The canonical `error` object is at most **512 bytes**; the schema bounds make that exact
  (`code` ≤ 64, `message_safe` ≤ 370 printable ASCII without `"` or `\`, `support_ref` 32).
- `partial_outputs` is optional on a failed entry; `outputs` only on a succeeded one. Both count toward the member value
  bound (512 KiB) and the joined bound (8 MiB).

**Landing** through the output key's typed reducer (#1195); no shape guessing:
- `append` (default): the key receives the ordered list of entries.
- keyed: the key receives an object keyed by `fanout_v1.member` (Parallel branch id, Map decimal index), each value the
  entry.
- `merge`: the `outputs` objects of succeeded entries are merged; a key written by two members is a typed readable
  failure (`graph.fanout.join_merge_conflict`), never last-write-wins. Failed entries are not merged.

## 9. Stream frames

| Frame `type` | Terminal | Producer | Metadata key → schema | Delivery |
|---|---|---|---|---|
| `agent_interrupt_pending` | no | Worker | `interrupt_card_v1` → `fanout-interrupt-card` | immediate |
| `agent_hitl_resolved` | no | Main (durable in the execution log) | `interrupt_resolved_v1` → `fanout-interrupt-resolved` | on DECIDED, CANCELLED, SUPERSEDED |
| `agent_fanout_member` | no | Worker | `fanout_member_status_v1` → `fanout-member-status` | immediate |
| existing terminal frame of a parked execution | yes | Worker | `fanout_parked_v1` → `fanout-parked` | once |
| `agent_fanout_progress` (v1.1) | no | Worker | `fanout_progress_v1` → `fanout-progress` | coalesced, section 9.1 |

- `agent_interrupt_pending` and `agent_fanout_member` are new names; `agent_hitl_resolved` is new too (it does not
  exist in Worker, Main or Web today). Main projects `agent_interrupt_pending` into the ledger in the same transaction
  that accepts the frame (pattern `services/elitea-main/internal/infra/db/repos/node_recovery_projection.go`).
- Member status values: `start` (also sent again when a paused member resumes), `end`, `paused`, `failed`,
  `cancelled`. `cancelled` is added to the brief's four for fail-after-drain and user stop. `open_interrupts` is ≥1
  for `paused`, 0 for `end`, `failed` and `cancelled`, and may be ≥1 for `start` (a resumed multi-card Agent member
  can still hold another open card).
- `agent_hitl_resolved` carries the action but never the value. An answered `ask_user` summary on reload comes from the
  persisted message, as today.
- Every member-scoped frame (tool, LLM, interrupt, progress) carries the three hierarchy fields and `fanout_v1`.
  Progress text frames are coalesced per activation (runtime design); the frames above are never coalesced.
- The legacy aggregate `elitea.graph.parallel-interrupt.v1` interrupt is not produced by V2. Web treats any it still
  sees as reconcile-only (Track W).

### 9.1 Coalesced progress frame (v1.1, decision D6)

- `agent_fanout_progress` is non-terminal. `response_metadata.fanout_progress_v1 =
  {schema, fanout_v1: {kind, node, activation, total}, members: [{ordinal, call_id, text}]}`. Its `fanout_v1` is the
  activation scope; the member identity is per entry (`ordinal` = member ordinal, `call_id` = the member tier call id of
  section 3.3). `content` is `null`.
- One coalescer flush (every 250 ms or at 64 KiB of buffered delta text, `fanout_progress.rs`) is sent as one or more
  frames: **at most 64 members and at most 8192 UTF-8 bytes of `text` in total per frame**, members in strictly
  ascending ordinal, each ordinal ≤ `total`, text split only at character boundaries and never reordered. 8192 bytes
  keeps the worst-case HTML-escaped NodeEvent JSON under its 60 KiB bound, so a full 64 KiB flush is at most 8 frames.
- Lifecycle frames are never coalesced and flush the coalescer first, so a member's `agent_fanout_member` `start`
  frame always precedes its first progress entry. Web appends each entry's text to the accordion of the member with
  the same `call_id`; an entry for an unknown `call_id` is dropped and logged by ordinal only.
- Text is model output: it is never logged by Worker or Main, and Main stores it only as the replayed frame.

### 9.2 Pause-progress marker (v1.1, FU-227)

Every per-card frame carries `response_metadata.pause_progress: true`: the root path's per-card
`agent_hitl_interrupt` progress frames and every `agent_interrupt_pending`. The aggregate frame never carries it: the
root path's paused terminal frame (`finish_hitl`) and the parked terminal frame (`fanout_parked_v1`). Web settles a
pause batch on the first frame of the response without the marker and deletes its quiet-window heuristic.

### 9.3 Mixed pause: approval cards and authorization cards on one response (v1.1, FU-228)

- **Fan-out cards:** every card is its own ledger row, decided by its own POST and applied by the Worker as fetched,
  whatever its `kind`. There is no "one kind per continuation" rule and no complete-set rule for fan-out cards. A
  `fanout_wake` continuation carries no decisions and no kind (section 8.1), so one wake delivers a decided
  `delegated_auth` card and a decided `tool_guard` card together.
- **Parity with EliteaUI:** EliteaUI lets the user decide each card of a mixed pause independently, in any order, and
  submits the decisions that are ready (approval and MCP authorization together) as one root resume batch
  (`hitl.helpers.js` `scheduleRootHitlDecision`/`completeRootHitlDecision`). Per-interrupt decisions keep that user
  behaviour: independent cards, any order, no forced grouping by kind; only the transport is per card.
- **Root (coordinator) pauses** keep today's path until they move to the ledger (section 10): Main's
  `CurrentContinuationTarget.Validate` admits one kind per continuation and Web submits each kind once its set is
  complete. That rule is not extended to fan-out cards.

## 10. Rollout and compatibility

- v1.1: the Main API flag `ELITEA_RUNTIME_EXECUTION_INTERRUPTS_API_ENABLED` is deleted (decision D3); the public
  decision API, the private routes and the frame ingestion are always on. Parallel is admitted in the same PR as the
  Worker runner (2a-2), Map in 2a-3 (PLAN §8.1: no feature flags, no merged-but-disabled state).
- Until Wave 2 moves root pauses, the existing root path (`meta.hitl_interrupts`, `ResumeCurrentAgentHITL`, complete
  set) is unchanged. When it moves, the complete-set checks (`continue.go:409-432`,
  `internal/db/queries/agent_chat.sql:2145,2153,2368,2380`) are removed in the same change; there is no period with two
  authorities for one response.
- Deploy Main before Worker. An old Worker never raises `agent_interrupt_pending`, so the ledger stays empty for its
  executions.

## 11. Conformance

`services/elitea-main/internal/runtimecontracts/schemas_test.go` runs in the Go CI job (`go test`). For every
`fanout-*` and `http-action-*` schema it:
1. compiles the schema (Draft 2020-12, `$ref` by `$id`) and checks `$id = elitea.<area>.<stem>.v<N>`;
2. lints strictness: closed objects, `maxLength` on strings, `maxItems` on arrays, `minimum`/`maximum` on numbers;
3. requires at least one valid and two invalid fixtures; valid fixtures must pass and invalid ones must fail;
4. requires every fixture to be byte-canonical JSON in the form defined in section 7 (round trip);
5. recomputes `interrupt_key`, member `call_id` and `decision_sha256` from the vectors.

Fixture names: `<stem>-v<N>[.<variant>].json` (valid) and `<stem>-v<N>.invalid.<reason>.json` (one defect each).
Wave 2 Worker and Main tests must load the same fixtures instead of copying them.

## 12. Performance, durability, resilience and security

Mechanisms marked (M2) are built by Track M2 in `services/elitea-main/internal/infra/db/repos/execution_interrupts.go`
and `internal/api/v2/agentexecution/interrupts.go`; (Wave 2) marks later wiring. Main's limits are named constants in
one place (`internal/domain/executioninterrupt/limits.go`, M2) and the Main test
`TestExecutionInterruptLimitsMatchContractSchemas` asserts they equal the schema bounds, so Go, Rust and the schemas
cannot drift. The schemas themselves are enforced now by `services/elitea-main/internal/runtimecontracts/schemas_test.go`.

### Performance

| Budget | Limit |
|---|---|
| Decision POST | p95 ≤ 150 ms: one transaction (response row lock, card row CAS, audit insert, revision bump, and the wake continuation plus outbox row only when parked) |
| GET list | ≤ 16 cards × ≤ 32 KiB |
| Private fetch | 0 calls while no card is open; ≤ 1/s otherwise (5 s at idle backoff); ≤ 16 entries × ≤ 64 KiB |
| Frames per card | 1 `agent_interrupt_pending` + 1 `agent_hitl_resolved`; lifecycle frames are never coalesced but are O(members), not O(tokens) |
| Ledger rows | 1 row per card + 1 audit row per transition; 0 parent checkpoint rows per card |
| Live pickup / parked wake / other tab | p95 ≤ 2 s / ≤ 5 s / ≤ 3 s |

| Requirement | Enforced by (code mechanism) | Proven by (test) |
|---|---|---|
| One transaction per decision | `Repo.Decide` runs lock, CAS, audit, revision bump and (when parked) continuation + outbox in one `pgx.Tx` (M2; continuation Wave 2) | `TestDecideSingleTransaction` (PG, statement log: one BEGIN/COMMIT per POST) |
| Decision POST p95 ≤ 150 ms | the single transaction above, indexed by the primary key | `TestDecideLatencyBudget` (PG, 200 sequential POSTs, p95 ≤ 150 ms) |
| Fetch ≤ 16 entries × ≤ 64 KiB | `maxFetchDecisions = 16`, `maxFetchEntryBytes = 65536` checked while building the response (Wave 2 route); `LIMIT 16` in the query | `TestFetchCapsEntriesAndBytes` (17 DECIDED rows impossible by cap; oversized entry → typed fault) |
| 0 fetches with no open card | Worker `DecisionTick` (runtime design §15) | Worker `no_fetch_without_open_cards_and_backoff_to_5s` |

### Durability

| Window | Durable state | Recovery rule |
|---|---|---|
| Card frame accepted, ledger insert | Same transaction as frame acceptance | A replayed frame is a byte-identical no-op; different bytes under the key are a typed fault |
| Decision committed | Row `DECIDED`, revision and (if parked) wake continuation + outbox in one transaction | Delivered by the next live fetch, the restore fetch, or the wake continuation |
| Fetched, Worker died before apply or ACK | Row `DECIDED` | Refetched under the new claim; the child checkpoint decides apply vs already-applied (runtime design §8) |
| ACK sent, response lost | Row `CONSUMED`/`SUPERSEDED` with exact ACK bytes | Byte-identical replay returns `replay:true`; a conflicting replay is 409 |
| Stop, regenerate, new turn | Open rows → `CANCELLED`/`SUPERSEDED` in the stop transaction | The dead fence blocks a late ACK |
| Park vs decide race | Response row lock + `decision_revision` + one-active-continuation index | Exactly one continuation |

Rows are keyed by the root response, so they survive continuation executions and Worker replacement.

| Requirement | Enforced by (code mechanism) | Proven by (test) |
|---|---|---|
| Idempotent raise | `Repo.Raise`: `INSERT … ON CONFLICT (root_response_id, interrupt_key) DO NOTHING`, then byte-compare `card_json`; mismatch → `ErrInterruptRaiseConflict` (M2) | `TestRaiseReplayIdenticalIsNoop`, `TestRaiseReplayDifferentBytesFaults` (PG) |
| State coherence | table CHECK constraints per state (section 5), so an incoherent row cannot be written (M2 migration) | `TestInterruptStateChecksRejectIncoherentRows` (PG, direct INSERT/UPDATE attempts fail) |
| Exactly one DECIDED under contention | `UPDATE … WHERE state='PENDING' AND revision=$expected` under the row lock (M2) | `TestDecideFiftyConcurrentTwoTabs` (PG: 1 DECIDED, 49 replay/409) |
| Exactly one continuation per response | response row lock + `decision_revision` + partial unique index `one_active_continuation_per_response` (Wave 2) | `TestDecideVersusParkExactlyOneContinuation` (PG barrier) |
| ACK replay safe | `Repo.Ack` stores canonical ACK bytes; byte-identical replay → `replay:true`, conflict → `ErrInterruptAckConflict` (M2) | `TestAckReplayIdenticalAndConflicting` (PG) |
| Cancel/supersede atomic with stop/regenerate | `Repo.CancelAllForResponse` / `SupersedeForResponse` called inside the stop and regenerate transactions (M2 repo, Wave 2 call sites) | `TestCancelMovesOpenRowsToCancelled`; `TestLateAckAfterCancelRefused` (PG) |

### Resilience

- Bounds: 16 open cards per response; decision body ≤ 8 KiB; card ≤ 32 KiB; fetch entry ≤ 64 KiB; ≤ 16 entries per
  fetch; hierarchy ≤ 3 tiers; ordinal ≤ 64; every string, array and number in every schema is bounded and every object
  is closed (§11).
- Private calls are one bounded attempt, no redirects, no automatic retry. The public API returns typed errors
  (400/404/409) and never a partial state.
- v1.1: the Main API is always registered (no flag).

| Requirement | Enforced by (code mechanism) | Proven by (test) |
|---|---|---|
| 16 open cards per response | `maxOpenInterrupts = 16`; `Raise` counts `PENDING`+`DECIDED` under the response lock → `ErrInterruptCapReached` (M2) | `TestRaiseCapAtSixteenAndSeventeen` (PG boundary) |
| Decision body ≤ 8192 bytes | `maxDecisionBodyBytes = 8192` via `http.MaxBytesReader` before decoding → 400 `agent_interrupt_invalid_decision` (M2) | `TestDecisionBodyAtLimitAndLimitPlusOne` |
| Card ≤ 32 KiB, interrupt id printable ASCII ≤ 512 | `maxCardBytes = 32768` and the card schema type checked in `Raise` before insert (M2/Wave 2) | `TestRaiseCardAtLimitAndLimitPlusOne`; schema fixtures `fanout-interrupt-card-v1.invalid.*` |
| Strict input | `DisallowUnknownFields` decoding into closed request types mirroring `fanout-interrupt-decision-request` (M2) | `TestDecisionRejectsUnknownFieldsAndRawTokens` (uses the schema's invalid fixtures as request bodies) |
| Private calls bounded | Worker client: one attempt, no redirect policy, request deadline (Wave 2, `execution/fanout_decisions.rs`) | `fetch_client_single_attempt_no_redirect` |

### Security

- **Authority inside the transaction.** The POST locks the response and card rows, then rechecks the original actor's
  ownership and membership, the active user and project, and RBAC (`models.chat.messages.create`) before the CAS. GET
  uses `models.applications.task.get`. The route's `responseMessageID` selects the response only after
  authorization; `interruptKey` selects a card inside that response and grants nothing by itself. Fail closed.
- **Private routes.** mTLS workload certificate, claim id and fence; `RUNNING` claims only; authority repeated with the
  DB clock under the job lock; the private `frontier` and `decided_by` never leave Main.
- **Consume-once.** CAS on `expected_revision`, `request_id` replay with byte equality, 409 otherwise; ACK binds
  `request_id`, `revision` and `decision_sha256`.
- **No secrets.** Decision bodies never carry tokens (`credential_ref` only, resolved server-side for the original
  actor); `agent_hitl_resolved` never carries the value; logs and audit rows carry keys, states, actor/claim ids and
  digests, never values, display text or tool arguments. Nothing sensitive goes into URLs: path parameters are opaque
  ids and digests, and there are no query strings.
- **Rejection is never permission.** `reject` and auth `skip` are recorded and applied as such.
- **Supply chain.** The conformance test uses `github.com/santhosh-tekuri/jsonschema/v6` v6.0.3, already a direct
  dependency of `services/elitea-main`. No new dependency.

| Requirement | Enforced by (code mechanism) | Proven by (test) |
|---|---|---|
| Authorization inside the transaction, fail closed | `Decide` locks the response then rechecks original-actor ownership, membership, active user/project and `models.chat.messages.create` before the CAS; any failure aborts (M2) | `TestDecideForeignActorRefused`, `TestDecideForeignProjectRefused`, `TestDecideRemovedMemberRefused` (PG negative authz, row unchanged) |
| `interruptKey` grants nothing | lookup is `WHERE root_response_id = $authorizedResponse AND interrupt_key = $key` (M2) | `TestDecideKeyFromOtherResponseIs404` |
| Private routes fenced | mTLS + `X-Elitea-Claim-Id` + `X-Elitea-Fence`, recheck under job lock with the DB clock, `RUNNING` claims only (Wave 2) | `TestFetchStaleFenceRefused`, `TestFetchNodeRecoveryClaimRefused`, `TestAckOldClaimRefused` |
| Consume-once | CAS + `request_id` byte replay + ACK bound to `request_id`, `revision`, `decision_sha256` (M2/Wave 2) | `TestDecideFiftyConcurrentTwoTabs`; `TestAckWithWrongDecisionDigestRefused` |
| No secrets in bodies, frames, logs, audit | `CredentialRef` opaque type (no `String()` with the value; token resolved server-side only); log fields restricted to `interruptLogFields{response, key_prefix, state, revision, actor_id}` (M2); resolved frame type has no `value` field | `TestDecisionRejectsUnknownFieldsAndRawTokens`; `TestInterruptLogsCarryNoValues` (log capture: no value, display text, args or token substrings) |
| Reject/Skip never permission | stored action is applied verbatim; no default action anywhere in the decide or fetch path | `TestFetchReturnsExactAction` |
| Supply chain | no new dependency (`santhosh-tekuri/jsonschema/v6` already required); `govulncheck` on the implementing PR | recorded audit output in the source mapping |

## 13. Confirmed decisions

Confirmed by the user, relayed through the Point 5 planning session, 2026-10-08. Track M2 implements the ledger from this contract.

1. Coordinator (root) cards keep their interrupt `kind`; "kind empty" means no fan-out metadata (`fanout_v1: null`)
   (section 1).
2. The 16-card cap counts `PENDING` + `DECIDED` (section 5).
3. The 8 KiB decision cap stands; larger `edit`/`answer` values do not go through the ledger (section 6).
4. The 409 code is `agent_interrupt_already_resolved` (section 6).
5. Static pauses use the `continue` action; member status includes `cancelled`; `interrupt_id` is printable ASCII,
   at most 512 characters (sections 1, 3.2, 9).

## 14. v1.1 decisions (2026-10-16)

1. **D6 progress frame** `agent_fanout_progress` with `fanout-progress` (section 9.1); per frame ≤ 64 members and
   ≤ 8192 text bytes, so one 64 KiB coalescer flush is ≤ 8 frames.
2. **On Error** `continue` (default) | `stop`; join entries per `fanout-join-entry`; the canonical `error` object is
   ≤ 512 bytes; all members failed fails the node; landing through the typed reducer (section 8a; binding user
   decision 2026-10-12).
3. **FU-227** `pause_progress: true` on per-card frames only (section 9.2).
4. **FU-228** per-interrupt decisions for mixed pauses; no kind grouping for fan-out cards; root pauses unchanged until
   they move (section 9.3).
5. Main derives the private frontier from the card (member tier `call_id`), refuses coordinator cards in
   `agent_interrupt_pending` until root pauses move, and raises in the frame-accepting transaction (section 4.1).
6. Private routes: fixed status codes, 403 = control stop (section 7.1); one shared claim-authority query (FU-063).
7. Wake: durable wake row with one-active-per-response partial unique index, admitted through the ordinary
   continuation path; Worker claim opt-in `fanout_interrupt_decisions` (section 8.1).
8. **D3** the Main API flag is deleted (section 10).

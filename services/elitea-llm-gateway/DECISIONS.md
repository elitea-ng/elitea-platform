# DECISIONS — elitea-llm-gateway

Standing decisions for the LLM gateway, with rationale. `CLAUDE.md` is the terse
agent-facing version of these; this file is the human-readable "why". Each entry
records a decision so it is not re-litigated on every PR. Items marked **[human
decision]** are risk/policy calls an autonomous agent must NOT change without sign-off.

## Money
- **Image billing order and admission estimate (issue 1969, 2026-11-12).** Images
  are billed on the images the provider RETURNED, in this order: provider token
  usage at the token rates; else the catalog price per image for (model, size,
  quality) from `gateway.gateway_model_image_prices` (shared 0243); else the flat
  `perImageFallbackNano` estimate, recorded as `pricing_source =
  fallback_estimate`, counted and logged once per model. A zero price is no
  price. Why a second table and not a column: a price per image depends on size
  and quality, so it is many rows per model, and `gateway_models` holds one row
  of per-1M rates. Why per-image and per-1M-pixels, with the sync converting a
  sized per-pixel price to per-image: the sheet encodes size and quality in the
  key, and a sized entry then has the number a price list prints. Admission now
  carries an ESTIMATE (n x unit price). On the healthy path the FSM does not
  read it, because the soft-alert re-read passes the cost it just billed and
  `spent + cost > limit` would count it twice. `GovernanceStore.CheckBudget`
  reports `SpentNano` and `HardLimitNano` on the Decision, and
  `estimateExceeds` refuses `spent + estimate > limit` (402, the existing
  refusal shape, project and member scope). A request that fits exactly is
  admitted. The degraded path refuses the estimate inside the FSM, against the
  replica share, as before. The estimate for a token-priced model is the flat
  figure: there is no token count before the call, so it is a floor. The metered
  admit/settle contract was not used: it is for a CALLER that spends outside the
  gateway, and here the gateway makes the provider call itself.
- **Only the TERMINAL stream event carries authoritative usage.** bifrost maps
  Anthropic's `message_start` to `response.created`, and that event already
  carries usage (input tokens, `output_tokens: 1`). Accepting usage from any
  event made a mid-stream disconnect bill "input + 1 token" as authoritative AND
  suppress the `budget.unbilled_stream` loss event — an invisible underbill
  across the whole `/llm/v1/messages` dialect, strictly worse than the visible
  loss issue #9 set out to fix. `responsesUsageFromChunk` therefore accepts
  usage only from `response.completed` / `.incomplete` / `.failed`.
- **int64 nano-USD, no float on the money path.** Rationale: float rounding drift
  across the incr → delta → Postgres write-behind hops corrupts billing; integers
  are exact. Prices are per-1M tokens (a per-1k reading is a 1000× overcharge).

## Enforcement
- **[human decision] Fail CLOSED on budget-store/PG error while NATS is up.**
  Chosen 2026-07-23 over fail-open. Rationale: this is a metered spend surface; a
  transient DB read failure returning an "unlimited" snapshot would let spend run
  unbounded. We accept returning 503 during a DB blip over granting free spend.
  Reconsider only if availability SLOs make brief 503s unacceptable AND a safer
  bound exists.
- **[human decision] 2026-10-22 — the NATS-down degraded cap is a FLEET bound,
  divided by the expected replica count.** The owner approved this on
  2026-10-22. *Finding:* in `NATS_DOWN_PG_FRESH_SAFE` each replica admitted
  degraded spend up to the WHOLE cap (`LLM_BUDGET_NATS_DEGRADED_CAP_USD`, else
  10% of the hard limit). Each replica counts its degraded spend in process and
  cannot see the others. So N replicas could overspend by N × cap.
  *Decision:* each replica admits `floor(cap / LLM_BUDGET_EXPECTED_REPLICAS)`
  (`failmode.PerReplicaShare`). FRESH_NEAR already divided the remaining budget
  the same way; both states now use one function (`cappedDecision`).
  *Rounding:* FLOOR, so `N × share ≤ cap` for every input. Ceiling would let
  the fleet exceed the cap by up to N−1 nano-USD. *Minimum:* 0. A cap below N
  nano-USD gives a share of 0, and that replica refuses every degraded request
  for the scope (402). Any positive minimum would let the fleet exceed the cap.
  *Unknown cost:* admission passes `reqCostNano=0`, and then `overShare`
  refuses once spent ≥ share, so a replica exactly AT its share refuses.
  *Boot check:* `config.FromEnv` returns an error for a SET
  `LLM_BUDGET_EXPECTED_REPLICAS` that is not digits-only, no sign, no leading
  zero, ≥ 1 (the chart's `elitea.integer` rule; "+3" and "007" are refused by
  both; an empty or blank value is refused too), and `main` refuses to start.
  A silent fallback to 1 would give each replica the whole cap. The chart
  derives the value from the replica ceiling and refuses an override below
  it. *Replicas that start during an outage:* the boot window gives them no
  share. A governance store is built only from a NATS client that dialled and
  bound its JetStream assets, so a pod that starts while NATS is down has no
  store, and the boot window refuses every spend route with 503 (the
  2026-10-16 entry) until NATS returns. So N bounds the replicas that were
  live when the outage began. A per-process "seen NATS healthy" flag was
  tried and removed: every store is built after a bind, so the flag was
  always set and its 503 path could not run.
  *Accepted cost:* while fewer replicas run than the expected count, the fleet
  spends less than the cap in degraded mode. To keep the per-replica share,
  raise `LLM_BUDGET_NATS_DEGRADED_CAP_USD` with the replica count.
- **[human decision] 2026-10-22 (supersedes the 2026-08-09 entry below FOR THE
  NATS-DOWN STATES ONLY) — a degraded admission RESERVES against the share.**
  *Finding (review of the entry above):* `reqCostNano=0` means every request
  admitted before the first one is billed sees the same spend. 200 concurrent
  requests on a zero degraded spend all passed, so "cap + one request per
  replica" was false: concurrent degraded admission was unbounded, exactly as
  the 2026-08-09 entry accepts for the healthy path. *Decision:* in
  FRESH_SAFE and FRESH_NEAR, `GovernanceStore.CheckBudget` reserves
  `LLM_BUDGET_NATS_DEGRADED_RESERVATION_USD` (default 0.10 USD) with
  `DegradedCounters.TryReserve`, which tests billed + held + reservation ≤
  share and adds in one atomic step; it refuses (402) when that does not fit.
  A share SMALLER than the reservation refuses every request (402, the same
  reason as a full share): cutting the reservation to the share would admit
  one request of any cost. With the default cap (10% of the hard limit) and
  the default reservation, a replica admits while the hard limit is at least
  N USD (the chart default N = 4: 4 USD). *Release:* a request's holds
  (`failmode.Holds`) are created by the router-root middleware
  `DegradedHoldsScope` and go when the LAST pin drops. The request's own pin
  drops when its HTTP handler returns. Each biller (`updateUsageUnits`,
  `updateUsageDirect`, a stream settler) pins before it hands a cost to a
  goroutine and unpins after the cost is on the degraded counter. No release
  is tied to a context cancel: a client disconnect, a stream with no grace,
  or a realtime cleanup cancels while a bill can still come. So no billing
  code decides who owns the holds, and no surface switch exists. A realtime
  session keeps its hold until it ends; the re-check ticker is check-only
  (`failmode.CheckOnly`): it reserves nothing and does not count the
  session's own hold of the CURRENT window (`Holds.HeldFor` skips a hold that
  a reset cleared). Recovery (`Reset`, `ResetAll`) clears held amounts and
  bumps a generation, so a leaked hold cannot shrink the next outage's share.
  *Cost on the healthy path:* none. `CheckBudget` reads the degraded counter
  only while NATS is down, and the counter's reads take a read lock.
  `DumpTotal` reports billed spend only (`DegradedCounters.Billed`).
  *The bound the code enforces:* on each replica, billed + held ≤ share at
  every admission. Spend passes the share only by what an admitted request
  costs above its reservation. So the fleet total is ≤ cap + Σ max(0, cost −
  reservation) over the requests in flight when the shares fill. With every
  request costing ≤ the reservation, the fleet total is ≤ cap. *Not changed:*
  while NATS is up there is no reservation, and the 2026-08-09 entry still
  holds for the healthy path. *Realtime:* a 402 from a filled share closes a
  live session on the first refusal, as decision H1 (2026-08-20) says for any
  402; this work does not change H1.
- **[human decision] 2026-08-09 (supersedes the entry below) — the
  concurrent-admission overshoot is UNBOUNDED and accepted; the in-flight
  reservation is deleted.** *Finding (issue #10):* the reservation that the
  entry below claimed as the bound never existed in practice. All nine
  `checkBudget` call sites passed `promptTokenEst=0`, so the `+reservation`
  increment was unreachable, while the billing path decremented
  unconditionally — the counter only ever drifted negative and its `sync.Map`
  entries were never reaped (unbounded growth per project+period).
  *Decision:* delete the mechanism, its counter and its claims rather than
  repair it. Bounding the overshoot for real needs a pre-flight token
  estimator, and no estimate may reach a billed amount (the money-path rule
  below); nobody has asked for concurrent admission control. `checkBudget` now
  passes `reqCostNano=0` explicitly. *Accepted cost:* under burst, N concurrent
  requests can each be admitted against the same not-yet-updated NATS counter;
  the overshoot is bounded only by burst size × per-request cost. The NATS
  counter remains ground truth and the hard 402 still fires once it updates.
  Revisit — with a real estimator — if a project can materially exceed budget
  under burst in practice.
- **[human decision] (SUPERSEDED 2026-08-09 by the entry above — the bound it
  claims was never wired) Async-billing concurrent-admission overshoot is a
  bounded, accepted trade-off.** Billing moved off the HTTP critical path
  (latency); the window where N concurrent requests pass admission before the
  counter updates was said to be bounded by an in-flight reservation. The
  residual overshoot is accepted for the latency win.
- Every /llm endpoint is gated + billed uniformly (no per-endpoint exceptions).
- **[human decision] 2026-08-05 — Streamed spend on client disconnect: bounded
  grace, authoritative usage only.** *Finding:* streams billed only from the
  final usage chunk, so any early exit (client disconnect, mid-stream provider
  error, failed stream setup) left the whole response unbilled — a reachable
  hard-budget bypass (issue #9). *Decision:* build the streaming provider
  context with `context.WithoutCancel(r.Context())` and an owned cancel, so the
  provider stream survives a client disconnect for a bounded grace period
  (`LLM_STREAM_GRACE_MS`, default 5 s, clamped ≤15 s, 0 = disabled) during which
  a detached drain may still capture the authoritative usage trailer. If no
  trailer arrives, **nothing is billed** and a `budget.unbilled_stream` event is
  emitted on gateway.events.*. (AMENDED 2026-08-28 by the issue #79 entry
  below: a cut stream now settles from the provider's own accumulated count
  when there is one, and still publishes the event. Nothing is billed below
  that floor, so the anti-estimate half of this decision is unchanged.) *Rationale:* the free-inference lever is only
  valuable to a client that already received nearly all the output, which is
  exactly when the trailer is closest — so a short grace covers the exploitable
  window. An observed-output-bytes estimate was explicitly REJECTED: it would
  put a `bytes/4` heuristic on the money path (no estimate may ever reach a
  billed amount), over-bill inline-base64 multimodal by orders of magnitude, and
  fire on clean completions the loop cannot distinguish from disconnects.
  Out-of-band provider usage lookup was rejected as unavailable in practice
  (no per-request usage API on Anthropic/Bedrock/Vertex/Ollama/vLLM; OpenAI-only
  and minutes late). *Accepted cost:* a client that disconnects — including a
  user pressing Stop — may be billed for up to the grace period of further
  generation, charged to that project's own provider credential. Concurrent
  drains are bounded (`LLM_STREAM_DRAIN_MAX_INFLIGHT`) and shutdown cuts them
  loose so the pod's termination grace is never held hostage to the stream grace
  (see the two-phase drain entry below). The loss event is operator-only.
- **[human decision] 2026-11-02 — A CALLER disconnect cancels the provider at
  once and bills an estimate (issue #1201).** AMENDS the 2026-08-05 entry above
  for the caller-disconnect exits only (`write_error`, `client_disconnected`).
  *Finding:* the grace kept the upstream generating after the caller left. On a
  self-hosted model (vLLM) that held a model slot for a generation nobody read
  (~14 s measured). *Decision (owner approved 2026-11-02):* free the slot
  AND keep the bill. `settleDisconnect` (`stream_disconnect.go`) cancels the
  provider stream at once, waits at most `disconnectCloseWait` (1 s) for the
  channel to close, and bills: the terminal trailer if it already arrived;
  else an ESTIMATE. Input = the provider's prompt count (any usage block on a
  chunk, or the accumulated handle after close), else the request TEXT at
  4 bytes per token (inline media excluded). The text includes tool results,
  the tool calls of earlier turns (name and arguments: chat `tool_calls`,
  Responses `function_call`, Anthropic `tool_use`) and the tool definitions,
  because providers bill them as input (review of PR #1558). Output = max(relayed chunks,
  relayed text bytes / 4, accumulated count above the placeholder). The
  relayed text bytes are `chatDeltaBytes` / `responsesDeltaBytes`, so a change to
  those counters changes the bill. The background reader of a provider that
  is slow to close takes a drain-pool slot (global and per project); when the
  pool is full the gateway abandons the cancelled channel and starts no
  reader (drain outcome `cancelled_on_disconnect/slow_close_abandoned`). Relayed
  means the SSE write SUCCEEDED, so a frame the caller never received adds
  nothing; this answers the "over-bills inline base64" objection. The
  disconnect signal is explicit (write error or request context done), so it
  cannot fire on a clean close. The estimate is MARKED: request-log
  `error_code = client_disconnected_usage_estimated` (status stays 200, so the
  `status >= 400` failure views ignore it) and `budget.unbilled_stream` with
  reason `estimated_on_disconnect` and the estimated counts. The grace drain
  stays for provider error, guardrail block and failed stream setup. *Accepted
  cost:* an estimate reaches the money path on this one exit; it is a floor
  on the true usage in the common case, not an upper bound.
- **[human decision] 2026-08-05 — Drain-pool saturation fails to a SHORT grace,
  never to "bill nothing"; slots are bounded per project.** *Finding:* the first
  cut of the above dropped a saturated drain straight to grace=0, destroying a
  trailer that is usually milliseconds away — reopening the same fail-open hole
  on a single global counter any one tenant could exhaust (gateway-review).
  *Decision:* a drain that cannot take a slot gets `SaturatedStreamGrace`
  (500 ms) instead of zero, and the pool is bounded per project
  (limit/8, floor 1) as well as globally. The loss event reports
  `drain_saturated` — and `drain_saturated/<what actually happened>` when the
  short grace was still not enough — so saturation is alarmable before it costs
  money. *Rationale:* the resource being protected is a provider socket that is
  about to close anyway; refusing new streaming admissions instead (fail closed
  at the gate) turns a billing edge case into an availability event, which is
  the worse trade at this severity.
- **[human decision] 2026-08-05 — Shutdown is a THREE-phase sequence over a
  split server lifecycle.** *Finding (round 2):* the two-phase version below was
  still wrong in sequence. `srv.Shutdown` closed NATS as its last step, so
  moving the billing drain after it sent every increment to a dead connection
  (diverted to the outage-delta path, which recovery only sweeps on a breaker
  CLOSED transition that never fires while NATS is healthy); the `os.Exit(1)` on
  a shutdown error then sat between the two, skipping the drains exactly when
  they matter; and drains spawned after phase 1 were left off the wait group, so
  every drain on the shutdown path was skipped (reproduced: 0 increments, 5/5).
  *Decision:* split `Server.Shutdown` into `ShutdownHTTP` (HTTP + core, NATS
  stays UP) and `Close` (NATS), and run
  `ShutdownHTTP → StopStreamGrace → DrainBilling → govStore.Drain → Close`.
  Billing is open and NATS is live throughout the window in which streams
  actually settle. A failed HTTP shutdown no longer aborts the drains.
  `terminationGracePeriodSeconds` is raised to 180 so the post-HTTP phases have
  headroom over the 150 s drain budget.
  **StopStreamGrace MUST NOT be hoisted above ShutdownHTTP** (round 3): it both
  sets `drainsClosing` and closes the `drainClosing` channel, so running it
  first gives every stream disconnecting during the ~150 s HTTP drain `grace=0`
  and cuts every parked drain — turning disconnect billing OFF for the whole
  duration of every rolling deploy, i.e. reopening the issue-#9 bypass. That
  regression shipped once and was invisible to a test whose SSE loop observed
  the usage chunk before the failing write, so the drain never participated.
  Drains are detached goroutines, not HTTP requests, so leaving the grace armed
  does not extend `ShutdownHTTP` at all. `TestShutdownSequence` asserts the
  ORDER BY EXECUTING it — the previous textual guard compared source positions
  and could not see the `os.Exit` between two calls.
- **[human decision] 2026-08-05 — (superseded by the entry above) Shutdown is a
  two-phase drain, and a refused billing increment is metered.** *Finding:* `drainForShutdown` ran BEFORE
  `srv.Shutdown`, so `billingClosing` was set while SSE handlers were still
  live; a drain that had recovered the authoritative trailer had its increment
  refused and — because usage WAS known — no loss event was emitted either.
  Reproduced on the deploy path: 231000 nano-USD lost, 0 UpdateUsage calls, 0
  events. *Decision:* split shutdown into `StopStreamGrace()` (phase 1, before
  `srv.Shutdown`: drains stop waiting for trailers, billing stays open) and
  `DrainBilling()` (phase 2, after: waits for drains on their own WaitGroup,
  THEN closes billing and waits for billing goroutines). Independently, when an
  increment is refused with usage in hand, publish `budget.unbilled_stream` with
  reason `billing_refused`. *Rationale:* the two halves of the old
  `DrainBilling` had opposite timing requirements; and known spend must never
  disappear into a lone WARN. The metering half stands; only the ordering was
  superseded. A refused increment is reported as `billing_refused`, which is
  raised ONLY for a genuine drop — "no gate wired", "no resolvable project" and
  "zero-priced model" are `billNotBillable` and stay silent, or the one alarm
  that detects real loss drowns in noise.
- **[human decision] 2026-08-28 — A cut stream is billed from the provider's
  accumulated count, and the loss event still fires (issue #79).** *Finding:*
  when the gateway cuts a stream itself (grace expired, graceful shutdown,
  drain-pool saturation) the provider has already processed tokens it will
  charge for, and the gateway metered the whole stream as a total loss. bifrost
  maintains that count for exactly this purpose. *Decision:* settle such a
  stream from the accumulated count, under three rules — a first attempt
  (0e75501, reverted in 32b3e3c) was wrong on all three. **(1) Source it from
  the CONTEXT HANDLE** (`BifrostContextKeyStreamAccumulatedUsage`), never from
  the cancellation chunk: bifrost sends that chunk with `select { send;
  <-ctx.Done() }` against a context the gateway has ALREADY cancelled, so both
  cases are ready and Go picks at random (measured: 19 of 40 cut streams
  billed). **(2) Reject a count at or below `placeholderOutputTokens` (1).**
  Anthropic and Bedrock-Anthropic emit `output_tokens: 1` in `message_start`
  before any generation, and `accumulateAnthropicResponsesUsage` MAX-merges, so
  a mid-stream cut sees that placeholder unchanged — the very value
  `isTerminalResponsesEvent` exists to reject. An accumulated count is billable
  because it measures work done, not because it is accumulated. **(3) A partial
  bill STILL publishes `budget.unbilled_stream`**, with reason
  `partial_provider_usage` and the partial counts on the payload. The first
  attempt set `gotUsage` on the fallback, which suppressed the event and turned
  a visible, alarmable loss into an invisible ~89% underbill. Billing something
  is not the same as billing correctly. *Precedence:* terminal trailer >
  partial > nothing; the partial is consulted only when no trailer arrived, so
  a recovered trailer is never overwritten downward. *Synchronisation:* the
  handle is a pointer the provider goroutine mutates in place, so it is read
  ONLY after the provider closed the channel — every bifrost provider closes it
  from that goroutine after its last write, and that close is the sole
  happens-before edge. A settler cut off by the hard backstop reads nothing.
  *Money-path rule untouched:* these are provider-reported counts of work done,
  not a gateway-side estimate.
- **[human decision] 2026-08-05 — `budget.unbilled_stream` is operator-only.**
  It publishes to `gateway.events.ops.budget` via a separate `OpsEventPublisher`
  port, NOT the per-project subject elitea-main relays to project members.
  *Rationale:* `budget.soft_alert` is tenant-facing by design, but telling a
  tenant in real time which of their streams the gateway failed to bill is an
  oracle for the conditions that produce it.

- **[human decision] 2026-08-09 — "Circular-routing guard #2" is an
  amplification backstop, not a loop detector; its numbers are operator
  settings (issue #12, INTERIM).** The implementation does no hop detection at
  all — it counts requests per (project_id, model). At the spec'd 5/1s/30s it
  was a hardcoded 5 req/s rate limiter armed in production; a 50-VU k6 run
  against one tuple measured 99.96% HTTP 429, so the breaker, not the gateway,
  was what the overhead gate measured.
  The load-bearing finding: **no rate threshold can separate a routing loop
  from legitimate traffic here**, because both are bounded by the same
  per-replica provider worker pool. Low enough to catch the canonical loop is
  low enough to trip ordinary bursts; high enough not to trip bursts can never
  fire on the loop. So the layer is now named and tuned for what it measurably
  is.
  Numbers: threshold 1000 (`LLM_LOOP_BREAKER_THRESHOLD`), window 1 s, open 5 s
  (was 30 s). 1000 = provider worker pool (50) ÷ fastest realistic call latency
  (~50 ms embeddings) — the ceiling of what one replica could ever serve for one
  tuple. Worst case permitted: 1000 req/s per tuple per replica × replicas,
  sustained, versus the old 5 — accepted deliberately, because the old number's
  containment was illusory while its false positives were measured. A negative
  threshold disarms it; either way `logLoopBreakerMode` states the mode at
  startup, so it can never quietly pretend to be armed.
  Guarded by `TestLoopBreaker_DefaultDoesNotTripOrdinaryBurst`,
  `TestLoopBreaker_DefaultStillContainsRunawayAmplification`,
  `TestLoopBreaker_OperatorParamsApply` and the `logLoopBreakerMode(` wiring-gate
  entry; all mutation-verified 2026-08-09.
  **NOT done here, tracked as follow-up:** hop-marker detection (the actual
  mechanism), and amending spec §2.6 + `runbook-bifrost-cutover.mdx`, which
  still document 5/1s/30s and now disagree with the code — those live in
  `elitea-docs`, a different repository. Both are now DONE — see the entry
  below and EliteaAI/elitea-docs#13.

- **[human decision] 2026-08-28 — the loop detector is a HOP MARKER, and
  recognising one refuses exactly one request (issue #164).** *Mechanism:* the
  gateway stamps `X-Elitea-Llm-Hop` on every outbound provider request
  (`internal/account` → `NetworkConfig.ExtraHeaders`) and refuses any inbound
  request that already carries this deployment's own value
  (`internal/llmproxy/hopguard.go`, mounted on the router ROOT). A circular
  route is contained on its FIRST re-entry, at any rate — including the one
  request per hour that no threshold in `loopbreaker.go` can ever see. The
  refusal is `400 invalid_request_error / circular_routing_detected`.
  *Why 400 and not 508 Loop Detected:* 508 is a 5xx and the OpenAI-compatible
  SDKs on this path retry 5xx, so a request already known to be a loop would
  re-enter the platform twice more before the client gave up. No SDK retries a
  400, and the condition genuinely is a caller-side configuration fault.
  *Key material:* `GATEWAY_HOP_SECRET`, never `GATEWAY_IDENTITY_SECRET` and
  never derived from it. The marker travels to every upstream and a provider
  `api_base` is tenant-authored, so the key that signs the `X-Elitea-*`
  identity headers must not follow it there, and marker rotation must not force
  an identity rotation. Same value on every replica: a loop can leave through
  replica A and re-enter on B.
  *The security property, and why it constrains the design:* the marker cannot
  be secret — every upstream receives a copy and the browser edge forwards it
  on purpose. What holds instead is that recognising a marker refuses ONLY the
  request carrying it. Detection reads one header, compares it in constant time
  and records **nothing** — no counter, no circuit, no map. A hop refusal must
  therefore never feed the amplification backstop or any shared state: a value
  every upstream already holds would otherwise become a cross-tenant denial of
  service, i.e. the guard would create the failure it exists to contain.
  `TestHopGuard_ForgedMarkerDeniesOnlyTheForger` and
  `TestHopGuard_LoopBreakerIsNotConsulted` pin this.
  *Edge exception:* the browser edges delete the whole `X-Elitea-*` set (#326).
  This ONE name is exempt, because it is not identity — it grants nothing,
  names no project, and the only thing a client achieves by sending it is the
  refusal of its own request. `mustForwardHeaders` in
  `services/elitea-main/tests/deployedge/edge_identity_strip_test.go` enforces
  the exemption; `internal/hopmarker/path_pin_test.go` fails when the two
  modules drift, when any file under `deploy/` deletes the marker, or when
  elitea-main's `/llm` proxy names it.
  *Never silently disarmed:* `logHopMarkerMode` states ARMED or UNARMED once at
  startup, in the idiom of `logLoopBreakerMode`.
  **KNOWN GAP, deliberately left visible:** the Helm chart offers no
  `GATEWAY_HOP_SECRET` knob, so a default install boots **loudly unarmed**.
  Wiring `secrets.GATEWAY_HOP_SECRET` in `deploy/helm/elitea/values.yaml`
  beside `GATEWAY_IDENTITY_SECRET` is what arms it; the reason and the
  follow-up are recorded in `scripts/env-drift-allowlist.txt`, which is what
  keeps CI green in the meantime.
- **2026-08-28 (issue #315) — budget enforcement is INSTALLABLE at runtime, and
  the install is monotonic.** *Finding:* `server.New` dials NATS once, and
  nats.go only resurrects a connection that succeeded at least once, so a
  gateway that starts during a NATS outage enforces nothing for the life of the
  process. Issue #304 made that visible (`/readyz` reports not ready); it could
  not make it recover, because `Handler.budgetGate` was a plain field that the
  money path read with no synchronisation — installing it late was a data race
  on billing. *Decision:* publish the whole NATS budget path (gate, price
  calculator, both event publishers, the `budget_used` reader) as ONE immutable
  value behind ONE `atomic.Pointer` (`internal/llmproxy/budget_plane.go`). A
  reader takes a snapshot with `h.budget()` and uses the fields of THAT
  snapshot; a writer publishes a new value. The composition root polls
  `server.RedialNATS` and calls `Handler.InstallBudgetEnforcement`
  (`cmd/elitea-llm-gateway/budget_recovery.go`). *Rules that hold this up:* the
  install happens ONCE — `InstallBudgetEnforcement` refuses a nil gate and
  refuses to replace an installed one, so the gate is never swapped under an
  in-flight request and enforcement is never turned OFF by a transport error.
  That monotonicity is what makes per-function snapshots safe for a request that
  spans admission, billing and the soft alert. *Not done:* the authored
  per-minute rate limiter is bound at startup and stays disabled until the pod
  restarts; the recovery log line says so. Guarded by
  `TestInstallBudgetEnforcement_UnderLoad` (which measures nothing without
  `-race`), `TestEnforcementPlane_ReadyzFlipsUnderLoad`,
  `TestBudgetRecovery_InstallsWhenNATSReturns` and the `startBudgetRecovery(`
  wiring-gate entry.
- **2026-08-28 (issue #510) — a ceiling that refuses owes its owner a warning,
  so the soft alert is now per SCOPE.** *Finding:* #321 gave the gateway a
  member ceiling that answers 402 `member_budget_exceeded`, and `trySoftAlert`
  stayed project-scoped. A project crossed its threshold and an alert went out;
  a member crossed the same threshold and nothing did. The refusal was the first
  signal that a cap applied to that member. Before #321 the asymmetry cost
  nothing, because a member cap refused nothing. *Decision:* `trySoftAlert`
  takes `scope` + `scopeID` and runs for BOTH ceilings. The member gets its own
  pre-increment snapshot, read beside the project one in the billing goroutine;
  it is one more gate read for each request that bills a member, and FIX #27 has
  already moved that block off the request goroutine, thus the caller waits for
  none of it. *Rules that hold this up:* (1) the two crossing tests are
  independent conditions, not early returns — a project increment that failed
  must not silence the member's warning, because the member's counter moved;
  (2) `TryAlertCooldown` derives its key from (scope, scope_id, period), thus
  the two scopes claim different cooldowns and neither suppresses the other;
  (3) the #322 platform switch gates both, because `userSnapshotSQL` reads
  `alerts_enabled` from the same global row; (4) the event is published on the
  PROJECT's subject for both scopes — `PublishSoftAlertEvent` turns its first
  argument into `gateway.events.project.<id>.events`, and a member scope_id
  there builds a subject nothing subscribes to. The payload carries `scope`,
  `scope_id` and `user_id` instead; `project_id` stays the numeric project id on
  both scopes, so the three fields a project alert already had keep their old
  values. Guarded by `TestMemberSoftAlert_CrossingEmitsMemberScopedEvent`,
  `TestMemberSoftAlert_BelowThresholdEmitsNothing`,
  `TestMemberSoftAlert_NoMemberIDEmitsNothing` and
  `TestMemberSoftAlert_PlatformSwitchSuppressesMember`. *Not done:* spec §8.3
  still documents a project-only `budget.soft_alert` payload; it lives in
  `elitea-docs`, a different repository.
- **2026-09-06 (issue #304) — the gateway REFUSES TO START in the one unwired
  state that cannot recover and cannot be seen.** *Finding:* three states share
  the symptom "the budget gate is not wired", and only one of them had no
  control. (1) `GATEWAY_NATS_URL` is set and the dial failed: `/readyz` reports
  not ready and `startBudgetRecovery` re-dials, so the pod drains and returns to
  service on its own. (2) `GATEWAY_NATS_URL` is EMPTY while the database holds
  an enforcing budget row: nothing re-dials a URL that was never given, and
  `budgetEnforcementUnwired` is scoped to a CONFIGURED NATS, so `/readyz`
  answers ready. That pod serves `/llm` with every authored ceiling ignored,
  bills nothing, and reports healthy for its whole life. (3) nothing configured
  and nothing authored: the supported bootstrap and local-development posture.
  *Decision:* add `LLM_BUDGET_REQUIRE_ENFORCEMENT`, with three values, and
  refuse BEFORE the listener opens (`cmd/elitea-llm-gateway/
  budget_startup_gate.go`, called from `main` and asserted by the wiring gate).
  `auto` (the shipped default) refuses state 2 only. `on` refuses every unwired
  state, which is criterion 2 of the issue. `off` refuses nothing and is the
  documented opt-out; `deploy/docker-compose.standalone-full.yml` states it,
  because that stack runs no NATS on purpose. *Why `auto` does NOT refuse state
  1:* that would replace a pod which recovers by itself (issue #315) with a
  CrashLoopBackOff that cannot start until NATS does, and the outage and the
  restart never overlap. This is a startup policy and NOT a fourth fail mode:
  `LLM_BUDGET_NATS_FAIL_MODE` decides what a RUNNING gateway does when NATS
  breaks, and it can only act on a connection that once succeeded. *Rules that
  hold this up:* the probe counts a CEILING (`enabled AND NOT is_unlimited AND
  hard_limit_usd IS NOT NULL`, and the member equivalent) and not a row, because
  every project that opens a budget screen can get an unlimited row; a probe
  that could not READ answers "unknown" and never "no budgets", so a database
  blip cannot disarm the gate; and the table-existence probe is its own round
  trip, because PostgreSQL resolves relations at parse time and a `to_regclass`
  guard in the same statement guards nothing. The chart refuses the matching
  render-time shapes (`templates/llmGateway/_helpers.tpl`, guard #3): an empty
  effective `GATEWAY_NATS_URL`, a `LLM_BUDGET_REQUIRE_ENFORCEMENT` value the
  binary does not read, and `off` without
  `llmGateway.acknowledgeUnenforcedBudgets`. Guarded by
  `TestBudgetStartupRefusal_Matrix`, `TestRequireEnforcementRejectsATypo`,
  `TestProbeAuthoredBudgets`, `TestPostgresBudgetProbeReadsTheShippedSchema`,
  `TestGatewayRefusesToStartWithoutEnforcement` (which runs the real `main` in a
  subprocess and reads the exit status, with an `off` negative control), the
  `budgetStartupGate(` wiring-gate entry, and six cases in
  `deploy/helm/tests/render-llm-path.sh`.

- **2026-10-16 (live 4.45.1) — the boot window before the recovery install
  REFUSES spend; it no longer serves it unmetered. [human decision] (owner,
  2026-10-16: "Refuse with 503", chosen over fixing readiness, doing both, or
  keeping fail-open; it touches the fail-open/closed policy).** *Finding:* a gateway that booted
  while NATS was unreachable logged `READINESS GATED`, then `BUDGET ENFORCEMENT
  RECOVERED` ~15 s later. In between, `admissionVerdictFor` found no gate and
  admitted every request: no budget check, no rate limit (the limiter was
  unbound), and no billing (`updateUsageUnits` returned `billNotBillable`).
  Nothing charged that spend later. `/readyz` did not keep the traffic out:
  `/llm` shares the listener, the default chart probes the mTLS gateway with
  `tcpSocket` (the kubelet holds no client certificate), and a direct caller
  ignores readiness. #304 already states the intent ("a pod that boots during
  a NATS outage serves /llm unmetered" is the defect), and a NATS loss one
  second AFTER boot already refuses through the FSM's `Block503`.
  *Decision:* the composition root marks the handler pending
  (`llmproxy.WithBudgetEnforcementPending`) when enforcement is configured and
  unwired. Admission then answers 503 `service_unavailable`/`nats_unavailable`,
  the same body as `Block503`, on every spend route, before the provider.
  `InstallBudgetEnforcement` clears the flag in the same atomic publish that
  installs the gate. `LLM_BUDGET_REQUIRE_ENFORCEMENT=off` keeps the documented
  "serve unmetered on purpose" posture, and a gateway with no
  `GATEWAY_NATS_URL` is never pending. The decision lives in
  `budgetPendingOpts` (cmd/elitea-llm-gateway/main.go). With NATS configured
  and NO database pool, the recovery loop cannot run, so the 503 lasts until a
  restart with a working `DATABASE_URL`. It stays fail-closed, and the
  `BUDGET ENFORCEMENT PENDING` log says so and names the reason.
  Guarded by `TestBudgetPending_EveryInferenceRouteIsRefused` (every
  `inference` route in `internal/api/testdata/llm_route_classes.txt`, through
  `api.NewRouter`), `TestBudgetPending_RealtimeWebSocketHandshakeIsRefused`,
  `TestBudgetPending_InstalledGateDecidesEveryLaterRequest`,
  `TestBudgetPendingOpts_ComposesTheBootWindowDecision`,
  `TestBudgetPendingOpts_NoPoolStaysClosedAndSaysUntilRestart`, and the
  `budgetPendingOpts(` / `llmproxy.WithBudgetEnforcementPending(` wiring-gate
  entries.
- **2026-10-16 — a delta whose publish failed after a GOOD increment is written
  as a HEALTHY row, and the write-back consumer backs off its deferrals.
  [human decision] (owner, 2026-10-16: "Healthy write", option A, plus the
  consumer backoff).** *Finding:* when `PublishDelta` fails after a successful
  increment, nothing wrote the delta durably. The consumer never saw it, the
  outage write runs only on a failed increment, and recovery replays Postgres
  onto NATS, never the other way. The first fix wrote it as an OUTAGE row. The
  gateway review found the cost: with NATS healthy, the row stayed
  outage-owned until the next sweep (up to 30s). The scheduler consumer then
  deferred every other replica's healthy delta for the scope with a bare
  `Nak()`. With `MaxDeliver` 10 and no backoff, a busy stream spent the 10
  deliveries in about a second and dropped them from the accumulator and the
  usage ledger. A failed increment on `main` reaches the same storm.
  *Decision, gateway:* `failmode.Store.PersistHealthyDelta` does what the
  consumer would do, in one transaction. It claims `processed_event_ids`,
  applies the consumer's guarded UPSERT (`outage_mode=false`), and inserts the
  usage-ledger row. It falls back to the outage UPSERT only when the guard
  blocks, which happens only when a real outage already owns the row. The event-id claim keeps it
  exactly-once against a lost-ack redelivery of the same event.
  *Decision, scheduler:* the consumer defers with
  `NakWithDelay(redeliverDelay(NumDelivered))`: 5s, doubling, to a 60s
  ceiling. So one deferral spans the 30s sweep it waits for, and ten span more
  than seven minutes. The nats-bootstrap chart sets the `budget-writeback`
  consumer to `MaxDeliver` -1. With a delayed retry, the only bound a deferred
  delta needs is the stream's `MaxAge` (72h). A finite cap only decides when
  real money is dropped during a legitimate outage. Undecodable and invalid
  deltas are terminated, never redelivered. The runtime command consumers
  already run at -1. The scheduler warns when it binds a consumer that still
  has a finite cap. Guarded by
  `TestOutageWedge_PublishFailureAfterAGoodIncrementIsNotLost` (a MaxDeliver-
  capped modelled consumer, replica B's delta, the usage-ledger row). The test
  fails with the outage-path write. Also guarded by
  `TestOutageWedge_PublishFailureOntoAnOutageOwnedRowStaysOutageOwned` and the
  scheduler's `TestProcessBatch_DeferralBacksOffByDeliveryCount`. The
  `budget-writeback` consumer also gets an explicit `MaxAckPending` of 40000
  (`deltas.writeback.maxAckPending`, `NATS_WRITEBACK_MAX_PENDING`; the
  `--defaults` value was 1000).
  - **Slot accounting.** A delayed Nak keeps its pending slot across EVERY
    redelivery until the delta is acked or terminated.
  - **So the slots scale with outage time.** During an outage that defers every
    delta, slots = deferred deltas/s × outage seconds, not × the 60s delay
    (this corrects the third review's sizing).
  - **The rate.** A billed request publishes one delta per scope it bills: the
    project, AND the member when it carries a member id (budget_gate.go). The
    5k-user peak of about 50 billed requests/s is therefore about 100 deltas/s.
  - **What 40000 covers.** At that rate 40000 slots cover about 400 seconds of
    such an outage.
  - **Why 40000 stays.** A full window only DELAYS delivery: the deltas wait in
    the stream (72h MaxAge), and none is lost. The cost is a server-side
    pending-list entry per message.
  - **The page.** The scheduler chart's `EliteaBudgetWriteBackAckPendingNearlyFull`
    (`max(budget_writeback_num_ack_pending) / maxAckPending > 0.8` for 5m)
    pages before write-back stalls for every scope.
  - **Rendering.** Every numeric bootstrap value renders through the
    `nats-bootstrap.int` helper.
    - It accepts an integer or a whole-number float and FAILS the render on
      anything else ("40k", "1GiB", 1.5).
    - Plain `int64` would turn those into 0, which natscli reads as the server
      default: MaxAckPending 1000, MaxBytes unbounded.
    - A 7-digit YAML integer used to render as `1.073741824e+09`, which natscli
      refuses. So on default values the bootstrap Job could not create the
      deltas stream (live sets those two values with Argo CD `forceString`
      parameters, which is why it ran).
  - **Metrics.** The scheduler serves `budget_writeback_num_ack_pending` and
    `budget_writeback_num_redelivered` on `GET /metrics`.
  - **Upsert parity.** Both PersistHealthyDelta's statement and the consumer's must equal
  `libs/proto/contracts/budget-writeback-guarded-upsert-v1.sql`, and one
  parity test in each module checks that.
- **2026-10-16 — a delta that fails to apply PERMANENTLY is isolated, then
  dropped. [human decision] (owner, 2026-10-16: "Isolate, then drop").**
  *Finding:* with `MaxDeliver` -1, a delta that fails `Apply` the same way on
  every delivery retries every 60s for the stream's 72h `MaxAge`. It holds an
  ack-pending slot for all of that time. Re-coalescing then blocks every
  neighbour in its key group. The known trigger was the usage-ledger row: it
  rides the money transaction, and Postgres refuses an over-long VARCHAR.
  *Decision:* (1) remove the trigger. Every ledger writer trims provider to 64
  bytes, model to 128 and execution_id to 128, on a UTF-8 boundary: the
  gateway's `failmode.usageEventArgs` (both callers) and the scheduler's
  `usageEventSQL` arguments. (2) When a coalesced group's `Apply` fails with
  a PERMANENT SQLSTATE, the consumer applies each member alone. A group that
  fails transiently or environmentally is NOT isolated, because every member
  would fail the same way, and k members would cost k+1 doomed transactions.
  It is deferred as one. (3) A member that still fails with a PERMANENT SQLSTATE
  is `Term`ed. Permanent means class 22 (data) and class 23 (constraint) except
  the `processed_event_ids` dedup conflict. It is logged at ERROR with its
  event id and amount, and counted in
  `budget_writeback_dropped_total{reason="permanent_apply_error",sqlstate_class="22"|"23"}`
  on the scheduler's `/metrics`. A drop is real spend missing from the
  accumulator, so alarm on any increase.
  - **The alert, as fixed by the fourth review.**
    - Both drop series are pre-created at 0. A counter that first appears at 1
      shows no `increase()`, so the first drop never paged.
    - The rule is `increase(...[15m]) > 0 or (... unless ... offset 15m) > 0`.
      promtool proves that it fires on 0→1 and on a series that appears late.
    - Where the Prometheus Operator exists, the chart renders the
      `PrometheusRule` only with a scrape path: the `PodMonitor` (on by
      default there) or the opt-in scrape annotations.
  - **Errors that are not dropped.** Every other error stays a delayed `Nak`:
    connection 08, serialization or deadlock 40, lock 55P03, resources 53,
    operator 57, and an error with no SQLSTATE.
  - **Timeouts.**
    - Each `Apply` runs under a 20s timeout, below the 30s AckWait.
    - The group's messages get `InProgress` just before it, because AckWait
      runs from the batch fetch and groups apply one after another.
    - A redelivery that still races an apply is SAFE: the `processed_event_ids`
      claim in the same transaction makes it add nothing.
    - A timed-out `Commit` is a transient failure: it is deferred, never
      dropped.
  *Revision, [human decision] (owner, 2026-10-16: "Drop only 22/23, retry
  42"):* class 42 (42501 permission denied, 42P01 missing table, 42703
  missing column, 42P05, 42P10) is NOT dropped. It is the environment, not a
  delta. A scheduler that starts before the migrations, or a revoked grant,
  fails EVERY delta, and dropping them would empty the 72h stream. It is
  deferred and logged at ERROR with `reason=environmental`. Compose starts the
  scheduler only after `elitea-migrate` completes. In Helm the elitea-main
  migrations are a pre-install/pre-upgrade hook, so they finish before the
  scheduler Deployment is applied. Guarded by
  `TestApplyGroup_APermanentFailureIsTermedAndItsNeighboursApply`. It uses a
  fake with committed state: the group transaction rolls back, each neighbour
  commits its own delta, and the money is exactly goodA+goodC, once. It fails
  without the isolation. Also guarded by
  `TestApplyGroup_ATransientGroupFailureIsDeferredInOneTransaction` (it fails
  with isolation on any error),
  `TestApplyGroup_AnEnvironmentalFailureIsNeverDropped` (it fails when class
  42 is permanent), `TestApplyGroup_ATransientFailureIsDeferredNotDropped`,
  `TestPermanentApplyFailure_Classes`, `TestTruncateUTF8`,
  `TestApply_AnOverLongModelNameIsTrimmedAndTheMoneyLands`, and the gateway's
  `TestUsageEventArgs_TrimToTheColumnWidths` and `TestTruncate`.

## Authored governance (issue #218, 2026-08-23)

`gateway.governance_config` is the table elitea-main's admin surface writes and
this gateway now reads. Before #218 nothing read it: `internal/governance` is
the budget COUNTER engine over `gateway.project_budget`, and a rule saved on the
admin surface was enforced nowhere. The table's own migration header and the
admin schema each claimed otherwise, and both were wrong.

`internal/policy` is the new plane. It is a SEPARATE package from
`internal/governance`, deliberately: one enforces spend against a counter, the
other enforces what an operator wrote down. They share no state and meet in one
place — `BudgetDefaults`, wired in the composition root.

**Decisions that are policy, not mechanism. Do not change these without a human.**

- **Rate limits FAIL OPEN when the NATS counter is unreachable**, and every
  fail-open is counted (`Limiter.Degraded()`, served on `/governance/status`). A
  rate limit protects against overload; it is not the spend control. Failing
  closed would turn a NATS outage into a total outage, and the budget gate — which
  IS the spend control — has its own fail-mode FSM for that decision.
- **A failed definition refresh keeps the PREVIOUS snapshot.** Dropping to the
  empty snapshot on a transient database fault would silently lift every
  allowlist and every rate limit at the moment the platform is least healthy.
  The staleness is reported instead (`Store.Status().Error` alongside
  `last_success`).
- **An unreadable credential rate policy bills NORMALLY.** `billed` is the only
  safe default: the other two suppress accounting, and a definition that failed
  to load must never be the reason spend goes unrecorded. That is the one
  failure direction with no way back.
- **A routing rule that ERRORS is skipped, never treated as matching.** An
  erroring predicate says nothing about whether the rule applies, and defaulting
  it to "apply" would let a typo in one rule re-route a whole deployment.
- **Routing runs BEFORE the model allowlist**, both inside `mapModel`. A rule
  must not be able to route a request to a model the operator forbade; the
  routed target is what the allowlist judges. `TestRoutingCannotEscapeTheModelAllowlist`
  pins the order and was mutation-verified.
- **An authored budget is a FALLBACK only.** It is consulted on the branch that
  used to return "no row ⇒ unlimited", so a project gains a ceiling it did not
  have and never loses one it did. A per-project `gateway.project_budget` row
  always wins.

**Limits that are real, and are stated in the UI and in the schema rather than
in a release note.**

- **A token ceiling is enforced on the request AFTER the one that crossed it.** A
  request's token cost is unknown until the provider answers. Doing better needs
  a tokeniser for every provider dialect on the hot path.
- **There is NO warm reload.** The design offers "at load, or when a warm-reload
  event is issued"; only the poll is implemented (`LLM_GOVERNANCE_REFRESH_SEC`,
  default 30 s). The poll converges unconditionally — a replica that missed an
  event because it was starting, or because NATS was down, still picks the
  change up — and a second path that is usually redundant is a second path that
  can be silently broken. A definition takes effect within the interval.
- **`scope.team_ids` is refused on write and makes an existing row INERT.** This
  platform has no teams: no migration creates the table and no request carries
  one. The row is reported, not silently dropped.
- **Four CEL variables are declared and unevaluable** — `team_id`,
  `tokens_used`, `complexity_tier`, `headers` — and a rule naming one is refused
  at authoring with the reason. They stay DECLARED so the authoring and
  enforcement environments remain identical; `policy.UnevaluableCELVariables` and
  elitea-main's `unevaluableCELVariables` are pinned together by
  `TestUnevaluableCELVariablesMatchTheGateway`, which reads the gateway source.
- **`GET /governance/status`** is the operator's answer to "is the rule I saved
  in force?". It reports the snapshot's `loaded_at`, every row REJECTED with its
  reason, and every row that loaded but can match nothing. The admin SPA cannot
  reach it: the admin surface does not talk to the gateway (design §5), and a
  proxy for it is a separate decision.

## Trust boundary
- **[human decision] Deny-by-default trusted-proxy model.** `X-Auth-*` identity
  headers are honored only from `TRUSTED_PROXY_CIDRS` (matched on RemoteAddr, not
  the spoofable X-Forwarded-For); empty config = trust nothing. The edge strips
  all client-supplied auth material before proxying. Rationale: without the CIDR
  gate, any pod with network reach could assert an arbitrary project identity.
  Operators MUST set TRUSTED_PROXY_CIDRS to their ingress range.
- **[human decision] 2026-08-09 — `GATEWAY_IDENTITY_SECRET` is REQUIRED, and a
  default install without it does NOT boot (issue #11).** The old startup guard
  fired only when `GATEWAY_NATS_URL` was set, but the vault-backed Account is
  wired on `pool != nil`. `verifySignature` treats an empty secret as
  "verification disabled" and returns true, so a NATS-less deployment with a
  database took `X-Elitea-Project-Id` at face value and used *that* project's
  decrypted Fernet-vault provider credentials — unauthenticated cross-tenant
  credential use. The guard now also covers the Account path
  (`startupIdentityCheck`, `cmd/elitea-llm-gateway/main.go`), FATAL + exit(1)
  before `server.New` creates a listener.
  **Consequence, chosen deliberately over the alternatives:** `DATABASE_URL` has
  a non-empty default and `pgxpool.New` only parses the DSN (it never dials), so
  `credentialAccount` is true in effectively every deployment — the secret is now
  unconditionally required in practice. The chart therefore flips
  `secrets.GATEWAY_IDENTITY_SECRET.optional` to `false` in BOTH
  `deploy/helm/elitea-llm-gateway` and `deploy/helm/elitea-main` (the two sides
  must carry the same value; the edge signs what the gateway verifies). A
  `helm install` with no `identity-secret` key now fails at container creation
  with a message naming the Secret, instead of silently starting a gateway that
  hands any caller any tenant's credentials. Dev/compose/CI runs must set
  `GATEWAY_IDENTITY_SECRET` to any non-empty value.
  Rejected alternatives: (a) keep booting and merely drop the credential-backed
  Account — a silent, hard-to-diagnose loss of all provider calls that still
  leaves budget identity unverified; (b) keep `optional: true` and let the
  binary crash-loop — same outcome, worse diagnostics.
  Guarded by `TestStartupIdentityCheck` + the `startupIdentityCheck(` entry in
  `TestMainWiring`; both mutation-verified 2026-08-09.
  **2026-11-24 (issues #2958, #2959): the check is unconditional, and the
  verifier fails closed.** `startupIdentityCheck` now requires the secret
  whether or not a database or NATS is configured, and refuses a secret that
  is blank, shorter than 32 bytes, a placeholder or a value once committed to
  the repository (`libs/go/secretstrength`); `GATEWAY_HOP_SECRET` gets the
  same check when it is set. It runs right after the master-key gate, before
  any listener or pool. `verifySignature` with an empty secret now refuses
  every identity (no skip path), pinned by
  `TestVerifySignature_EmptySecretRefusesEveryIdentity` and
  `TestNewHandler_EmptySecretRefusesEveryIdentity`. The issue mandated this
  change of the fail-open/closed policy. "Any non-empty value" above no longer
  holds: dev and CI stacks generate 32 random bytes
  (`deploy/scripts/lib/stack-secrets.sh`).

- **[human decision] 2026-08-09 — Tenant-authored `api_base` may reach a private
  network ONLY through an operator egress allowlist (issue #13).** The previous
  `AllowPrivateNetwork = true` carve-out for the vLLM/Ollama classes was
  unconditional, and the URL those classes dial comes from the tenant's own
  `p_{id}.configuration` row — so any user who could author a credential could
  make the gateway open a connection to any address the pod can reach. Two
  modes now, and deliberately no third:
  - `GATEWAY_EGRESS_ALLOWLIST` empty (default): hosts unrestricted, but
    bifrost's SSRF-safe dialer stays armed for EVERY provider class. No tenant
    can reach RFC-1918. **Self-hosted vLLM/Ollama on a private network stops
    working until an operator opts in** — that is the accepted cost.
  - non-empty: every `api_base` must match an entry, and private destinations
    become reachable for the self-hosted classes only.
  It is a HOST-NAME allowlist, not an IP-range check, on purpose: an IP check
  here would be a check-then-dial race (DNS rebinding), whereas a name the
  operator sanctioned is sanctioned whatever it resolves to, and the dialer's
  own check happens at connect time with no race. The check runs BEFORE
  `vault.Resolve`, so a non-allowlisted destination never causes a decrypt of
  the tenant's `{{secret.NAME}}` key material.
- **2026-09-05 — The connection probe uses the DIALER's egress predicate, not a
  second one.** The egress-governance work (gap G6) split one question into two:
  `EgressAllowlistConfigured` answers "is an allowlist armed", and
  `allowsPrivateNetwork` answers "does an entry EXPLICITLY name a private host
  or CIDR". The dialer moved to the second question; `/llm/v1/check_connection`
  and `/llm/v1/list_provider_models` kept the first. With a name-only entry —
  the chart's own example — the two disagree. "Test connection" then reported
  success and wrote `status_ok`, and every chat turn died in the dialer.
  `EgressPolicy` now declares `EgressPrivateNetworkAllowed`, and
  `probeAllowsPrivateNetwork` (internal/llmproxy/checkconnection.go) is the ONE
  place both routes read it. Read it from the account's gate, never from the
  environment: the gate merges the authored `egress_allowlist` governance rows
  with the `GATEWAY_EGRESS_ALLOWLIST` floor. Guarded by
  `TestProbeEgressPredicate_MatchesTheDialer`, which drives the real account and
  compares the probe's decision with `GetConfigForProvider`; mutation-verified
  2026-09-05.
- **[human decision] 2026-08-09 — Upstream response bodies are NEVER echoed to
  callers (issue #13).** bifrost/core puts an unparsable non-2xx body verbatim
  into `Error.Message` (`core@v1.7.3 providers/utils/utils.go`, prefix
  `"provider API error: "`), and the gateway copied it into the client-visible
  envelope — turning a blind SSRF into a full read of anything the pod can
  reach. `sanitiseUpstreamMessage` (internal/llmproxy/httpio.go) replaces that
  form with a status-only message and caps every other upstream message at 256
  bytes as a second line of defence. Messages bifrost PARSED out of a structured
  provider error (quota text, rate-limit detail) are preserved — those are the
  tenant's own useful diagnostics.
  Guarded by `TestOpenAIErrorBody_DoesNotEchoUpstreamBody`,
  `TestGetConfigForProvider_PrivateNetworkGatedOnAllowlist` and
  `TestGetKeysForProvider_EgressGuardBeforeVault`; all mutation-verified
  2026-08-09.
  **Residual, NOT fixed here:** with no allowlist configured, a tenant can still
  ship its own vault-resolved secret to an arbitrary PUBLIC host as a Bearer
  token (`api_base: https://attacker.example/v1`). Setting the allowlist closes
  it; making that mandatory would break every cloud-provider install and is a
  separate human call. The chart's opt-in `networkPolicy` is defence in depth,
  not the primary control — see values.yaml for why it cannot default to on.

- **Provider secrets come from elitea-main; the gateway holds no vault key
  (issue #2974, 2026-12-10).** Decision: the gateway selects credential rows
  exactly as before (own scope, shared public rows, linked row, self-reference
  guard, egress gate, workload identity), then makes ONE batched
  `ResolveProviderCredentials` call to elitea-main's platform listener (`:9446`,
  mTLS with a runtime-CA client certificate whose SAN is
  `elitea-llm-gateway`). It forwards the GatewayService call's
  `x-elitea-credential-grant` byte for byte; Main verifies it and decides the
  owner rule. Guardrail secrets go through `ResolveGuardrailSecret` by row id,
  detector and field. `FernetVault`, the master key gate and every vault read
  are deleted; `no_vault_key_test.go` keeps them out. Why: before this a
  gateway with the master key could decrypt every project vault, and any
  defect in its selection logic was a cross-tenant secret read. Now Main
  answers only rows a call of the grant's project may use.
  **Cache**: in process, per replica, LRU of 4096 entries. Key (grant project,
  owner project, configuration id). TTL `GATEWAY_CREDENTIAL_CACHE_TTL`
  (default 30s, 0 off, cap 300s), and never past the fetching grant's
  expiry. An entry is served only when the request's verified project and its
  grant's project are the same (the grant payload is read unverified, ONLY to
  scope the cache; entries are stored only after Main ACCEPTED). A provider
  401 or 403 on a key drops its entry (bifrost's attempt trail). No refusal is
  cached. Why 30s: it removes the RPC from most calls of a busy project and
  bounds how long a rotated or revoked secret stays in use.
- **The grant binds the call's model; Main drops cached secrets by event
  (issues #3501, #3515, 2026-12-11).** Decision: a scope token beside the
  grant carries the scope (model, none, project) and the requested model
  under Main's grant key, with its own domain label, and names the grant's
  project and call id. The grant keeps its version 1 bytes. Why a separate
  token and not grant version 2: pods roll at different times, an old gateway
  parses only the 73-byte version 1 grant, and an old Main replica verifies
  only that shape, so a version 2 grant fails every mixed pairing. A
  capability advertisement does not help either: ProviderCredentialService
  load-balances over Main replicas, so the minting replica cannot know which
  replica verifies. With the token, an absent token is the project scope of
  the release before, and an old component skips the unknown metadata or
  field: every rollout order works. Refusing a grant without a token is
  issue #3558, once no component of the release before can run. A model
  that cannot be bound (above 255 bytes, or with a control character)
  binds "none", never the project: the caller writes the model.
  Main resolves only a row the bound model can use (its link, or the
  provider of its name's prefix or of a routing target). The cache key adds
  the grant binding, so a row Main admitted for one model is never served to
  a call of another; a guardrail entry is shared by every binding but
  "none". Main publishes `elitea.credentials.v1.changed` (core NATS, MAIN
  export to GATEWAY only) after a credential row or a project vault change
  (also the vault of a deleted project, after the delete commits); the
  gateway drops the matching entries of every project and flushes the
  cache on a NATS reconnect. A change of a model row or of any governance
  row (a routing rule) is a "models" event: the gateway drops every entry
  cached for a model scope, because the rows a model may use are decided
  from them. A drop moves a cache generation, and a fetch that started
  before the drop does not store its answer, so an event that arrives while
  the old secret is in flight is not undone. A publish that the NATS server
  refuses (no grant, no export) is reported asynchronously; Main counts it
  as `refused` from the connection's error handler. Why: a grant reached every row of its project
  for 15 minutes, and a rotated secret stayed in use for up to the TTL. Why
  NATS and not a gRPC stream from Main: the gateway already holds a NATS
  connection, the event is at most once with the TTL as backstop, and a
  stream would add a long-lived internal server, a client reconnect loop
  and a fan-out registry to Main for the same guarantee.
  **Failure**: Main unreachable, `Unimplemented` (an older Main during a
  rolling upgrade) or a refused client identity → 502
  `credential_resolver_unavailable`. A refused or missing grant, or a row Main
  refuses for the project → 403 `credential_not_permitted`. A row whose secret
  does not resolve → 400 `credential_secret_unresolved`. A per-row
  `not_permitted` is skipped when the request is unlinked and another row
  serves (it is the row's access, like a refused keyless row); every other
  per-row refusal fails the call, as a failed vault read did, so a broken
  secret never moves traffic and billing to another credential. Concurrent
  misses of the same rows for one grant project share one call
  (singleflight) when the cache is on; only resolved material is shared. The
  client certificate is read per handshake, so a cert-manager renewal
  applies without a restart; the gateway refuses to start without it, and
  the chart refuses an empty `llmGateway.credentialClientIdentity`. There is
  no fallback source. **Deferred**: invalidation by a NATS event when a secret
  changes (the gateway's NATS account may subscribe only to its own inbox;
  a MAIN→GATEWAY event needs a new cross-account flow and its guards), so the
  TTL is the bound; and binding the grant to the call's model or rows (#3501,
  a Main-side change). Rollout: Main (with #2973) before the gateway.

- **2026-12-15 — Keyless platform providers across clouds (issue #3887).**
  The keyless mode of #1340 (`auth_mode: workload_identity`, GKE only, for
  `vertex_ai` and `ai_dial`) now also serves `amazon_bedrock` and
  `azure_open_ai`, and `vertex_ai` outside GKE. The gateway proves who it is
  with a short-lived token from ONE configured source
  (`GATEWAY_WORKLOAD_IDENTITY_SOURCE`, chart `llmGateway.workloadIdentity.source`)
  and exchanges it with the model's cloud (`internal/workloadidentity`:
  `source.go`, `federation.go`, `aws.go`, `azure.go`, `google.go`).
  Rules kept from #1340: platform rows only (a shared row of the public
  project, decided from the row), the flag required, every refusal named
  (`WORKLOAD_IDENTITY_NOT_ALLOWED`, new `WORKLOAD_IDENTITY_SOURCE_UNSUPPORTED`
  and `WORKLOAD_IDENTITY_EXCHANGE_FAILED`), never a fallback to a key or to
  another identity.
  Design decisions:
  - **The gateway builds every provider key itself.** Bedrock gets
    `AccessKey` + `SecretKey` + `SessionToken` from the gateway's own STS
    exchange, and `RoleARN` is never set on the bifrost key (bifrost would
    then run its own AssumeRole from the pod's default chain). `buildKey`
    refuses a keyless Bedrock row whose exchange left any part empty, so the
    #454 protection (an incomplete Bedrock key never reaches core) holds for
    the new mode too. Azure OpenAI gets an Entra access token on the request
    context (`azure.AzureAuthorizationTokenKey`), with the DIAL rule: a
    keyless Azure key is served ALONE, or the request is refused
    (`WORKLOAD_IDENTITY_CREDENTIAL_AMBIGUOUS`).
  - **Plain HTTP exchanges, not the cloud SDK clients.** The AWS STS client
    and `azidentity` load shared config, endpoint overrides and credential
    chains from the environment. The exchanges are small, fixed HTTP calls
    (STS `AssumeRoleWithWebIdentity` / SigV4-signed `AssumeRole`, Entra client
    credentials with a federated assertion, Azure IMDS, the Pod Identity
    agent, Google STS + IAM Credentials `generateAccessToken`), with no
    redirects, bounded bodies and fixed timeouts.
  - **Egress.** Every public token endpoint (`sts.<region>.amazonaws.com`,
    `login.microsoftonline.com`, `sts.googleapis.com`,
    `iamcredentials.googleapis.com`) is checked against the account's egress
    allowlist BEFORE it is contacted, the same check a provider `api_base`
    gets; an unbound check refuses. The link-local identity endpoints (GKE and
    Azure metadata at 169.254.169.254, the EKS Pod Identity agent at
    169.254.170.23 / fd00:ec2::23) are the pod's own and are opened per source
    by the chart's NetworkPolicy, not by the allowlist. The container
    credentials URI is refused at startup and on every call unless it is the
    Pod Identity agent.
  - **Cache.** Exchanged credentials live in memory per provider credential,
    keyed by the credential AND every exchange input (an edited row never
    reuses the old row's credentials), until 5 minutes before expiry; one
    exchange per key at a time, on a context detached from the caller that
    started it (one disconnect must not fail the waiters); a failure is not
    cached. A refresh that fails while the cached entry is still unexpired
    serves that entry (same identity, still valid, so not a fallback). A
    full cache evicts the soonest expiry. A failed exchange fails a LINKED
    request; on an unlinked request the row is skipped, like a keyless row
    refused at admit. Material is held as
    byte slices and zeroed on replace or eviction; the string copies handed
    to bifrost are not zeroable (Go strings). Nothing is logged, returned or
    audited: errors carry fixed text, log lines add the HTTP status and the
    target's error code matched against `^[A-Za-z0-9_.:-]{1,64}$`.
  - **Field formats are strict** (role ARN, region, session name, GUIDs, SA
    email, federation provider): each goes into a URL or a signed request.
    elitea-main checks them on save; the gateway checks them again on read.
  - **Vertex AI outside GKE.** bifrost 1.20's Vertex provider takes no
    caller-minted access token. The gateway hands it an explicit Google
    `external_account` configuration it builds itself (the provider audience,
    `sts.googleapis.com`, the projected token FILE, the impersonation URL),
    not an ambient lookup, and it runs its OWN exchange first so a refused
    federation fails with `WORKLOAD_IDENTITY_EXCHANGE_FAILED` before bifrost
    tries. Known gap: bifrost 1.20 accepts no injected `http.Client`, no
    transport and no `oauth2.TokenSource` for Vertex (its auth client is
    built inside `NewVertexProvider` from `ProxyConfig` only), so its own
    token refresh skips the gateway's egress check. To close what we can
    without a bifrost patch, `VertexExternalAccount` checks the two URLs it
    writes (`sts.googleapis.com`, and `iamcredentials.googleapis.com` when
    the row names a service account) on EVERY key build, that is every
    request; the document names no other host. A host removed from the
    allowlist refuses the next request. Residual: a refresh inside a request
    already admitted. Operators must allow both hosts. Lift when bifrost
    accepts a token source.
  - **The egress check runs on every call, not only on a cache miss.** A
    cached credential is not served once its token endpoint is removed from
    the allowlist (Bedrock STS, Entra, Google STS and IAM Credentials).
  **The one deliberate "own identity" exception, per source.** Each source
  reads exactly the named inputs, never an SDK default chain:
  `gcp` the GKE metadata server (ADC; ID tokens for AWS/Azure targets);
  `kubernetes` projected service-account token files, one per target audience
  (`GATEWAY_WORKLOAD_IDENTITY_TOKEN_DIR/{aws,azure,gcp}`), re-read on every
  exchange; `aws-irsa` `AWS_ROLE_ARN` + `AWS_WEB_IDENTITY_TOKEN_FILE`
  (chained into the provider's role with `sts:AssumeRole` when it differs);
  `aws-pod-identity` the agent's credentials (optionally chained);
  `azure-workload-identity` `AZURE_FEDERATED_TOKEN_FILE` with the webhook's
  tenant and client as defaults; `azure-managed-identity` Azure IMDS, an
  optional user-assigned client id. Pairs a source cannot serve are refused
  (`WORKLOAD_IDENTITY_SOURCE_UNSUPPORTED`): an EKS Pod Identity credential is
  not an OIDC token, and IRSA/AKS tokens carry their own cloud's audience; the
  `kubernetes` source is the cross-cloud route. These sources put AWS and
  Azure variables into the pod that bifrost's own SDK fallbacks would read;
  they are unreachable because the gateway never hands bifrost an empty
  Bedrock, Azure or Vertex key (#454, the Azure empty-key rule, and the
  Vertex rule in `buildKey`). Deferred: Vertex from AWS through the GCP WIF
  AWS provider type (signed GetCallerIdentity); sovereign clouds (China
  partition, non-public Entra authority hosts).

## Shared/public project scope
- **[human decision] The public project id is OPERATOR CONFIGURATION
  (`ELITEA_AI_PROJECT_ID`), not a field on the signed identity.** Chosen
  2026-08-14 for issue #316, which allowed either shape and asked that the
  choice be recorded.

  *Context:* the gateway read `p_{caller}` only. Elitea has always had two
  sources of models for a project — its own rows, and the public project's
  `shared = true` rows. The UI pickers offer both (`include_shared`), so a user
  could select a platform model that the gateway then had no credential for. In
  the `ELITEA_ALLOW_PROJECT_OWN_LLMS=false` deployment mode that left no usable
  model at all.

  *Rationale for configuration over the identity header:*
  1. The value is a DEPLOYMENT-WIDE CONSTANT. elitea-main reads it from the
     environment too (`ELITEA_AI_PROJECT_ID`, default 1); it does not vary per
     request, per user or per tenant. Sending a constant per request only
     creates ways for it to be wrong.
  2. It selects a SECOND SCHEMA TO READ. A request-carried value would let
     anyone who can set headers name any project as "public" and read that
     project's rows — a cross-tenant read, and exactly the failure this issue
     warned against. Configuration removes that surface completely.
  3. Carrying it on the identity means changing the HMAC canonical string, which
     both modules must change in lockstep; a version skew either fails every
     request or, if the field is left unsigned, is forgeable. Changing the
     signing scheme is a trust-boundary change (see CLAUDE.md's autonomy
     boundary) and needs a human, which this issue did not ask for.

  *Accepted cost:* the id is set in two places and can drift. A gateway pointed
  at the wrong project serves a model set the UI does not offer. Mitigations:
  the chart documents that the value must match elitea-main's, and main() logs
  the resolved mode at startup — armed with the id, or an explicit warning that
  shared models are unreachable.

  *Default OFF (empty), not 1.* An id naming a schema that does not exist makes
  every credential read fail, so the operator opts in. An unset scope reproduces
  the previous project-local behaviour exactly.

- **Precedence: the caller's OWN row wins.** This matches the legacy resolver
  (`runtime_interface_litellm` `_map_model_name`), which probed
  `{project}_{model}` before `{public}_{model}`. Credentials from the caller's
  project are returned first; on a model-id collision the caller's row is kept
  and the shared row is dropped, so the id appears exactly once. Both rules are
  pinned by tests. NOTE the issue explicitly did NOT decide which credential
  should win where two rows share an id but carry different secrets — bifrost
  picks from the key list we return, and ordering is the only lever this change
  takes. Revisit if product wants shared credentials to override a project's own.

- **Two isolation invariants, and neither may be weakened without a human:**
  1. The public scope is read ONLY with `AND shared = true`. The predicate is a
     constant and is never built from caller-supplied input.
  2. Every row returned from the public scope is re-checked against its own
     `shared` column in Go before use, and the read FAILS if one escapes. This
     mirrors elitea-main's "escaped its authorized scope" check on the same
     table. It exists because the SQL predicate is the kind of thing a later
     refactor drops silently.

  A shared credential's `{{secret.NAME}}` reference resolves against the PUBLIC
  project's Fernet vault, not the caller's — the vault scope follows the
  credential's owner. Resolving against the caller would either fail or pick up
  an unrelated same-named secret of the caller's.

## Topology / build
- Gateway is a standalone Go 1.26.4 module, deliberately OUT of the root go.work
  (which stays 1.25.8 for elitea-main/scheduler). Build with GOWORK=off. Rationale:
  bumping the workspace floor to 1.26.4 broke elitea-main/scheduler CI lint on the
  1.25 runner (learned the hard way in review round 1's fix).
  Update 2026-10-09: go.work moved to the Go 1.26 series (floor go1.26.9), so the
  toolchain reason no longer holds. The gateway still builds standalone; joining
  the workspace is a separate decision.
  Update 2026-10-28 (Dependabot #1520): bifrost/core 1.13 requires go 1.27.3, so
  the gateway moved to the Go 1.27 series (go.mod 1.27.3, golang:1.27-trixie,
  ci-gateway `go-version: "1.27"`, golangci-lint v2.15.0, floor
  stdlibFloorGo127 = 1.27.2). The workspace stays on 1.26: nothing in it needs
  1.27. The toolchain reason to stay standalone holds again.

## Prevention gates (CI)
- Three enforcing gates guard the classes that recurred in review:
  1. **Wiring gate** (`cmd/.../main_test.go:TestMainWiring`) — lifecycle methods
     must be called from main.
  2. **Env-drift gate** (`scripts/env-drift-check.sh`) — code env reads must be
     chart-settable or allowlisted.
  3. **Coverage floor** (`scripts/coverage-floor.sh`) — enforcement packages must
     not regress below current coverage.

## Model-name mapping
- **The advertised model id and the provider model name are two different
  names, and the gateway maps one onto the other before dispatch (issue #317).**
  `GET /llm/v1/models` advertises `elitea_title`, a user-authored label. The
  provider only knows the row's `data.name`. The two are independent by
  construction, so the inference path sent the provider a name it does not know.
  LiteLLM did this mapping; nothing replaced it when LiteLLM was removed.

  `internal/llmproxy/modelmap.go` is the single resolution point. Every dialect
  calls `mapModel` after it decodes the request and BEFORE the budget gate. The
  order is load-bearing twice: the provider must never see an unmapped title,
  and the cost tables are keyed by the provider's model name.

- **The provider wire name stays inside the gateway.** `modelObject.providerModel`
  is unexported, so `encoding/json` cannot put it in a caller-facing response.
  Guarded by `TestModelMap_ListDoesNotLeakTheProviderWireName`.

- **The request accepts BOTH the advertised id and the row's own `data.name`.**
  Both name the same configuration row, so both map to the same dispatch. This
  is not a widening: a name that no configured row carries is still rejected.

  *Why both:* every caller that exists today sends `data.name`, not the title.
  elitea-main's model catalog exposes an `llm` row under `data->>'name'`
  (`internal/infra/db/repos/models.go`), the web model picker posts that string
  back as `llm_settings.model_name`, and the e2e seed gives the same row the
  title `e2e-mock-model-llm` and the name `E2E-MOCK-MODEL`. An id-only rule
  would 404 the whole chat path on the first request.

- **An id that matches nothing is 404 at the gateway** (`model_not_found`),
  not an opaque provider error. Guarded by
  `TestModelMap_UnknownModelIs404AndNeverReachesTheProvider`.

- **An UNREADABLE model set forwards the caller's model unchanged.** This is the
  degraded path only: no project on the request, no database, or a query failure
  with nothing cached. The gateway cannot prove the model is wrong, and a 404
  here would turn a database blip into a total inference outage. It is
  deliberately NOT the fail-closed rule the budget path uses — no money and no
  tenant boundary depend on this mapping, and a wrong name fails at the provider
  anyway. Do not change it to fail closed without a human.

  The resolver reports "read the set" and "could not read the set" as different
  answers (`ModelResolver.list`). `List` collapses both to an empty slice, which
  is correct for `/llm/v1/models` and WRONG for dispatch. Keep them distinct.

- **Which name SHOULD be the addressable one is still a product decision.**
  Issue #317 did not pick one, because it changes what external SDK users type.
  This change only makes the list and the request path agree.

- **The shared scope and the name mapping compose in one row loop (#316 + #317).**
  The scope decides WHICH rows come back. The mapping decides WHAT EACH ROW
  CARRIES. They are independent, so `queryScope` builds every row the same way
  in both scopes: a shared row carries `providerModel` exactly like an own row.

  A shared row that carries no provider model name sends the provider a
  user-authored title, and it prices the wrong model at the budget gate, because
  the cost tables are keyed by the provider's name. Both suites are blind to
  this on their own: the #316 tests assert model ids only, and the #317 tests
  seed one scope only.

  `shared_modelmap_test.go` pins the join. It asserts what the PROVIDER
  received, never the status. Three properties are guarded:
  - A shared model dispatches its `data.name`
    (`TestSharedModelDispatchesTheProviderWireName`).
  - On an id collision the CALLER's row supplies the dispatched name
    (`TestCollidingModelIDDispatchesTheOwnRowWireName`). The two rows share an
    id, so the dispatched name is the only evidence of which row won.
  - An unpublished row dispatches under NEITHER of its two names
    (`TestUnpublishedModelIsNotDispatchable`). #317 accepts `data.name` as an
    alias, so the wire name is a second way in if the predicate ever fails.

- **The model set is EVERY addressable configuration section, not the `llm`
  section.** `addressableModelSections` (`internal/llmproxy/models.go`) lists the
  `(section, type)` pairs the resolver reads: `llm`/`llm_model`,
  `embedding`/`embedding_model`, and
  `image_generation`/`image_generation_model`.

  *Why this is a correctness rule and not a preference:* `mapModel` gates EVERY
  dialect against this one set. While the resolver read `llm` rows alone, a
  project's `embedding`/`embedding_model` row was invisible to it, so
  `POST /llm/v1/embeddings` answered 404 `model_not_found` for a model the
  project had configured and whose credential resolved. Measured on the
  standalone stack: the index plane's embedding hop could not dispatch at all.
  `/llm/v1/images/*` had the identical defect. The `llm`-only read predates
  `mapModel` — it was written for `GET /llm/v1/models`, where it was harmless,
  and #317 turned it into a gate without widening it.

- **The fix is in the gateway, NOT in the seed.** Seeding an embedding model as
  an extra `llm`/`llm_model` row also makes it resolve, and it is a smaller
  change. It is rejected because those rows ARE the chat catalogue: elitea-main's
  `/configurations/models/{projectId}` selects `section = 'llm'`
  (`CurrentModelSectionLLM`), which is what the web chat model picker reads. An
  embedding model would become a selectable chat model in the product, for every
  project seeded that way. Keep each model in its own section and make the
  gateway read them all.

- **`asr` and `tts` joined the list with the audio routes (issue #323).** They
  were absent while the gateway mounted no audio route, because admitting a
  section with no route advertises a model no caller can reach. `vectorstorage`
  holds no model and stays out. Add a pair to `addressableModelSections` when,
  and only when, you add a route that dispatches it — `model_sections_test.go`
  covers each pair on its own route.

- **[2026-08-20, issue #323] The gateway serves `/llm/v1/audio/speech`,
  `/audio/transcriptions` and `/audio/translations`.** *Finding:* the retired
  LiteLLM proxy served the first two, and the legacy indexer's voice paths call
  them by absolute URL (`indexer_tts.py`, `indexer_asr_whisper.py`). Nothing
  replaced them, so that image kept a LiteLLM process of its own to answer them
  — a SECOND LLM data plane that applies no budget, bills nothing, and resolves
  credentials from a registry (`runtime_interface_litellm`, in the deleted
  legacy main service) that the platform no longer writes. The model registry it reads is
  therefore empty, so those calls already fail. *Decision:* implement the two
  routes here, on the same order every /llm route follows — decode, `mapModel`,
  `checkBudget`, dispatch, `updateUsage` — so the audio path is governed like
  every other. Two limits are deliberate and are stated in `audio.go`:

  | Limit | Why |
  |---|---|
  | Neither route streams | A streaming speech route needs the detached-drain billing machinery the chat stream has. The legacy TTS client reads the body with `iter_content`, so a unary body still arrives chunked to it; it loses first-byte latency, not audio. |
  | A response the catalog carries no rate for bills zero | `cost.Calculator` now prices three bases — tokens, seconds and characters (migration 0086) — but only from the catalog. There is no default per-second or per-character price and there must not be one: an invented rate reaches the authoritative budget counter as if it were measured. A model with no catalog audio rate is UNPRICED. The condition is counted on `gateway_audio_unpriced_total` and logged, not hidden. 2026-10-04: a project WITH a budget is refused such a model before dispatch (501 `audio_unpriced`, `gateway_audio_refused_unpriced_model_total`). The browser voice client calls these routes per utterance and per sentence, so bill-zero was an unbounded hole under a budget. A project without a budget keeps bill-zero-and-count. |

  **Two follow-up decisions, both from the adversarial review of this change:**

  | Question | Decision |
  |---|---|
  | The widened price `SELECT` names four columns migration 0086 adds. What happens on a pod that rolls out ahead of `elitea-migrate`? | Postgres answers 42703 for EVERY model, and `lookupCatalog` reads any non-`ErrNoRows` error as "uncatalogued" — so the WHOLE catalog would silently bill at the default price table for the length of the skew. `queryCatalog` now catches 42703 alone, latches, and re-reads the same row with the pre-0086 two-column statement. Token pricing survives; only the audio rates go missing, so audio is UNPRICED and counted. The latch expires after 5 minutes and lifts itself when the migration lands. `gateway_price_catalog_schema_behind` (gauge) and `..._total` (counter) are the signal: one for the process, not one log line per model per cache TTL. |
  | The speech route bills a character count bifrost computed from OUR request (`BackfillParams`), not one a provider reported. Is that legitimate? | Yes, and `audio.go` says so plainly. A character-billed TTS provider charges for the input text it was sent, so a rune count of that exact text IS the billable quantity, not an estimate of one. Contrast `BifrostTranscriptionResponse.Duration`, which bifrost DERIVES from word timestamps: that is an observation of something the provider never stated, and `transcriptionUnits` still refuses it. The rule is "bill the quantity the sale is priced on, never an inference about it". Because bifrost backfills that count on every speech response and refuses an empty input, the speech "no usable usage" branch is unreachable through the real router; it is marked as a guard for a non-bifrost router, and the test for that shape now runs against the transcription route, where it is real. |

- **[2026-09-07, issue 323] Voice listing is a TABLE, not a request, and it
  lives here.** *The question the 501 was waiting on:* which provider scope owns
  "which voices does this TTS model have". `GET /configurations/tts_voices`
  refused for every project, and the refusal was honest — no route in any
  dialect could ask a provider that question, and nothing wrote the
  `meta.voices` cache the reference falls back on, so both of its two sources
  were empty by construction.

  *Finding:* for every provider this gateway speaks, the answer is not a request
  at all. OpenAI publishes NO voices endpoint; its set is a fixed literal in the
  API documentation. Azure OpenAI and AI-DIAL accept the same identifiers
  because the proxy passes them through. Vertex maps only SIX of OpenAI's nine —
  `ash`, `coral` and `sage` are forwarded literally and answered with 400 by the
  Google API. Gemini accepts only its own native names, and nothing translates
  an OpenAI name onto that path. The reference reached the same conclusion and
  shipped a static table for exactly these families
  (`legacy/plugins/configurations/data/tts_voices.json`), calling a provider API
  only for the vendors it supported that DO publish a catalogue — ElevenLabs,
  Deepgram, AWS Polly, PlayHT, IBM Watson, Azure Cognitive Services. This
  gateway has an adapter for none of those six: `checkConnectionProviders`
  covers `open_ai`, `azure_open_ai`, `open_ai_azure`, `ai_dial`, `ollama`,
  `vllm`, `amazon_bedrock` and `vertex_ai`, and a voice lister without a checker
  entry would be an ungated dial.

  *Decision:* `POST /llm/v1/list_provider_voices`, beside `list_provider_models`
  and behind the same identity signature, resolving the voice set from a table
  keyed on the provider dialect and the model name
  (`internal/llmproxy/listprovidervoices.go`). It DIALS NOTHING today, and the
  route says so rather than implying a round trip it does not make. It is a
  gateway route regardless, because provider knowledge is what decides the
  answer: the day an enumerating provider gains a checker entry, it becomes a
  lister function in that file and no caller changes.

  *What a provider this build knows no catalogue for gets:* `success: true` with
  an EMPTY list and `reason: unsupported_type`. That is a real answer — the
  caller keeps its own default voice — and it must never be reported as a
  failure, because a user whose TTS works perfectly would then see an error.
  Nothing on this path answers 501 any more.

  *Where the cache is, and why not here:* on `meta.voices` of the project's tts
  configuration row, written by elitea-main
  (`internal/api/v2/configurations/handler.go`'s `TTSVoices`), which is where
  the reference put it. A TTL cache in this gateway would sit over a table
  lookup, measure nothing, and read as a cache that does work it does not do.
  When a live lister lands, the cache that matters is already in the right
  layer.

  **Realtime ASR was NOT covered then. It is now** — see "Realtime sessions"
  below (2026-08-20). `indexer_asr_realtime.py` opens a WebSocket to
  `/v1/realtime`, and the budget and billing design that entry records is what
  the sentence above said was missing.

- **The declared order is the precedence order.** `modelsSQL` joins the pairs
  with `WITH ORDINALITY` and orders by the ordinality before the row id, so a
  model id two sections both carry resolves to the earlier section, and `llm`
  first keeps the chat models in the positions they held before the set grew.
  The pairs travel as bind parameters: no part of the statement text is built
  from the section list.

- **Advertising the other sections on `GET /llm/v1/models` is intended.** OpenAI's
  own `/v1/models` lists embedding and image models, the legacy LiteLLM list did
  too (`preflight.StaticLegacyModels` carries `text-embedding-3-*`, and the BFF.3
  parity gate asserts they stay present), and the web pickers do not read this
  route. It also keeps the invariant `modelmap.go` states: list and dispatch
  agree.

- **[human decision] 2026-08-17 (issue #469) — an unreadable model set REFUSES
  the request. It does not forward the caller's model unmapped.** *Finding:* the
  three conditions in which the resolver cannot read a project's model set all
  produced one outcome: HTTP 200, with the caller's model name sent to the
  provider with no map. The deleted elitea-main handler refused the same
  condition with 502. Pull request #285 reversed that direction and recorded no
  reason. *Decision, per condition:*

  | Condition | Behaviour | Why |
  |---|---|---|
  | Empty project identifier | 404 `model_not_found` | A condition of the request, not a fault. A caller with no project has no configured model and no credential: `GetKeysForProvider` returns zero keys for an empty project. The budget gate also skips a request with no project, so an accepted request would be unmapped AND unmetered. |
  | Nil database handle | 502 `model_catalogue_unavailable` | A wiring fault. `main.go` gives a gateway with no pool NO resolver, and that posture forwards every model unchanged. A resolver that exists with no database can never map anything, so forwarding would make the degraded path permanent. |
  | Query failure, nothing cached | 502 `model_catalogue_unavailable` | A database fault, and the gateway has never read this project's list. |

  *Why no new permissive path is bounded and kept:* the bounded permissive path
  already exists one layer down. A query failure WITH a cached list serves the
  last good list and reports the set as known, so the request maps and dispatches
  as normal (`models.go`, `List`). That list is bounded because every name in it
  came from a real configuration row. The three conditions above are exactly the
  ones in which no list exists, so "permit only a cached name" would permit
  nothing. `TestModelMap_QueryFailureWithACachedListStillDispatches` pins the
  stale path; delete it and a database blip becomes a total outage.

  *Accepted cost:* a project whose model set has never been read gets 502 for
  every request during a database outage, instead of a provider error. The
  counters below make that state visible.

- **A refusal an operator cannot count is a refusal nobody sees.** Each condition
  above increments its own `expvar` counter
  (`gateway_model_map_refused_no_project_total`, `..._no_database_total`,
  `..._lookup_failed_total`). `llmproxy.ModelMapMetricNames` is the ONE named
  path by which they reach `GET /metrics`, so the package that publishes a
  counter also states its name. No name is copied into a second file.

## Realtime sessions
- **[2026-08-20] The gateway serves `/llm/v1/realtime`** (`internal/llmproxy/
  realtime.go`). *Finding:* the audio routes removed two of the three reasons
  the legacy indexer still runs a LiteLLM process of its own; the third is
  `indexer_asr_realtime.py`, which opens a WebSocket to
  `/v1/realtime?model=…&intent=transcription` and pumps PCM16 audio at it. That
  process is a SECOND LLM data plane: no budget, no billing, credentials from a
  registry the platform no longer writes. *Decision:* serve the route here, on
  the same order every /llm route follows — mapModel, then the budget gate, then
  dispatch, then bill.

  **What is different from every other route, and why each difference is a rule
  rather than a preference.** An HTTP request is gated once because it ENDS. A
  realtime session does not end: the tenant holds the socket, the turns keep
  coming, and a hijacked connection has its deadlines CLEARED, so no
  `ReadHeaderTimeout` and no `IdleTimeout` can ever reap it.

  | Property | Rule |
  |---|---|
  | Admission | mapModel → price gate → budget gate, ALL before `websocket.Accept`. After the hijack there is no `http.ResponseWriter` left to write an OpenAI-shaped body with. `checkBudget` was split into `admissionVerdict` (writer-free) and a thin HTTP wrapper so the session re-check asks the SAME question, not a second weaker one. |
  | Billing | Per TURN, never once per session. `updateUsageUnits` → `spawnBillingGoroutine`, which ALREADY mints a fresh uuid per call — so one call per turn is one event id per turn and that function needs NO change. One id per session would make turns 2..N look like redeliveries to the NATS duplicate window and to `gateway.processed_event_ids`' primary key, and they would contribute nothing. |
  | Not `streamSettler` | It ASSIGNS usage, because SSE counts are cumulative over one response. Realtime `response.done` usage is per RESPONSE and must be summed across turns; assigning would bill only the last one. |
  | Keepalive | The gateway's own job, because the hijack cleared the deadlines. Both peers are pinged. |
  | Shutdown | Its OWN phase and its own wait group, NOT the stream drain's (see below). |
  | Read limit | 1 MiB on BOTH sockets. The library default is 32 KiB, realtime frames carry base64 audio well past it, and the failure is a mid-session close with status 1009 rather than an error at setup. |

- **[2026-08-20] The route dispatches the `asr` section. No `realtime` pair is
  added, and that is a finding.** elitea-main writes exactly five model types —
  `llm_model`, `embedding_model`, `asr_model`, `tts_model`,
  `image_generation_model` (`internal/api/v2/configurations/handler.go`) — and
  no `realtime` section exists for a project to put a row in. Declaring one in
  `addressableModelSections` would admit a pair no row can carry, so every
  realtime call would answer 404 for a model nobody could configure. A realtime
  ASR model IS an ASR model, and the `asr` pair joined the list with the audio
  routes. `TestRealtime_DispatchesTheAsrSectionWireName` asserts the pair covers
  the new route, because a missing pair is exactly how `/llm/v1/embeddings`
  broke. Putting a realtime model in the `llm` section is NOT the alternative:
  those rows are the chat catalogue the web model picker reads.

- **[human decision] 2026-08-20 — a mid-session budget-store outage REFUSES THE
  TURN and KEEPS THE SOCKET OPEN. N consecutive outages then close the
  session.** *Decision (H1):* when a live session's re-check returns Block503,
  the turn is not forwarded to the provider and a realtime `error` event is sent
  to the client; the socket stays open. After
  `maxConsecutiveBudgetOutages` = 4 consecutive such re-checks the session is
  closed with status 1008. *Rationale:* fail CLOSED on spend, because no
  un-gated turn reaches the provider for the whole window, without dropping a
  live call on a transient blip. *Why 4:* 4 × the 15 s re-check is about a
  minute — deliberately longer than a NATS reconnect or a leader election, which
  are seconds, and far shorter than the FSM's own continuous-outage ceiling
  (`LLM_BUDGET_NATS_DEGRADED_MAX_DURATION_MIN`, default 10 minutes), so a real
  outage cannot hold an un-gated socket open for as long as that ceiling would
  allow. Turns are refused throughout either way; what the window buys is that
  the caller's session survives a blip. An exhausted budget (402) is NOT a blip
  and closes on the FIRST refusal. The counter counts a 503 and NOTHING else:
  see the 2026-08-20 entry below on the loop breaker.

- **[human decision] 2026-08-20 — an UNPRICED realtime model is REFUSED AT THE
  UPGRADE.** *Decision (H2):* a session opens only when the price CATALOG
  carries a rate for that exact model — a real catalog price, which
  `cost.Cost.FromCatalog()` reports, and NOT a default-table or fallback price.
  Otherwise the gateway answers 502 `model_not_priced` before the upgrade, while
  an `http.ResponseWriter` still exists. Either basis admits: a conversational
  session is sold by the token and a transcription session can be sold by the
  second, and refusing the second shape would refuse every whisper-style model.
  *Rationale:* `cost.Calculator`'s default table PREFIX-MATCHES, so
  `gpt-4o-realtime-preview` resolves onto the plain `gpt-4o` text row and bills a
  confident, roughly 10x-too-small amount that no "unpriced" counter can fire
  on. For a single audio request the answer to an unpriced model is "bill zero
  and count it", and the loss is bounded by one call. A socket the tenant holds
  open has no natural bound, so the same answer caps nothing.
  *Accepted cost:* a project that configures a realtime model the price sync has
  not reached cannot open a session at all, and sees a 502 rather than a working
  call. `gateway_realtime_refused_unpriced_model_total` is the number that makes
  that state visible. On a gateway with NO budget gate wired the check is
  skipped, for the same reason `checkBudget` is skipped there: nothing is metered
  on any route in that posture, and this is not a second policy.

- **[2026-08-20] The mid-session refusal event is a NEW contract, not a
  compatibility requirement.** No elitea-sdk realtime client exists, so nothing
  constrains this shape today; it is written down here so the first client does
  not have to guess. The frame is the provider's own `error` event, and its
  error object carries the EXACT three fields the HTTP budget refusal carries:

  ```json
  {"type":"error","error":{"type":"budget_exceeded","code":"insufficient_quota","message":"…"}}
  ```

  `type` is always `budget_exceeded` and the SCOPE rides in `code`
  (`insufficient_quota` for the project ceiling, `member_budget_exceeded` for
  the member one) — the same rule `budgetErrorType` states for the HTTP path, so
  a future SDK reader reuses the one matcher it already has. A non-budget
  refusal carries its own type and code (`service_unavailable` /
  `nats_unavailable` for a gate outage). A client that only understands the
  provider's `error` event still reads it.

- **[2026-08-20] A realtime session is NOT a stream drain, and shutdown gives it
  its own phase.** `drainWg` / `drainClosing` / `StopStreamGrace` mean "stop
  waiting for a usage trailer on a response that already finished". Their cut is
  one second, which is not a close budget for a live call, and sharing the pool
  would make a session compete for slots with abandoned SSE streams. The session
  group is separate (`sessionWg`, `sessionClosing`, `Handler.
  CloseRealtimeSessions`), with the same Add-after-Wait mutex guard `trackDrain`
  uses. The sequence is:

  `ShutdownHTTP → StopStreamGrace → CloseRealtimeSessions → DrainBilling →
  govStore.Drain → Close`

  AFTER `ShutdownHTTP` because `http.Server.Shutdown` neither closes nor waits
  for a hijacked connection, so nothing else ends a session at all. BEFORE
  `DrainBilling` for the reason the three-phase entry above gives for a
  recovered stream trailer: a session's LAST turn spawns its billing goroutine
  as it closes, and that goroutine needs billing open and NATS live. Move it
  after `DrainBilling` and every session's final turn is refused with
  `billing_refused` on every rolling deploy. `TestShutdownSequence` asserts the
  order by EXECUTING it, and `TestMainWiring` asserts the call exists.

- **[2026-08-20] The accept-side Origin policy is same-origin by default and
  `InsecureSkipVerify` is never used.** A WebSocket handshake is NOT subject to
  CORS, so this is the first /llm path a browser could open cross-site with the
  user's ambient credentials. `websocket.AcceptOptions.OriginPatterns` is left
  EMPTY by default, which is the library's same-origin rule and not "no policy":
  a handshake is admitted when its `Origin` matches the gateway's own host, or
  when it carries no `Origin` at all — which is every non-browser client,
  including the legacy relay this route exists for. An operator widens it, per
  origin, through `LLM_REALTIME_ALLOWED_ORIGINS`, and `logRealtimeMode` states
  the resulting mode at startup so a widened policy is never silent.
  **Still open, and it is NOT in this module:** the edge (elitea-main) performs
  no Origin check of its own, and the gateway's check compares against the
  GATEWAY's host, not the edge's. A browser reaching the route through
  `https://dev.elitea.ai/llm/v1/realtime` therefore has to be admitted by name
  here, which also admits it for a caller that reaches the gateway directly. An
  edge-side check is the right place for a browser-facing policy; it lives in a
  different module and is left as a follow-up.

- **[2026-08-20] The TLS listener advertises `http/1.1` and nothing else.**
  `buildTLSConfig` set no `NextProtos`, and `ListenAndServeTLS` adds `h2` when
  the field is empty — so the listener negotiated HTTP/2 with any client that
  offered it. A WebSocket upgrade needs the raw connection, and net/http gets it
  by hijacking the `ResponseWriter`; an HTTP/2 `ResponseWriter` serves ONE STREAM
  of a multiplexed connection and is not an `http.Hijacker`. RFC 8441 extended
  CONNECT is the HTTP/2 answer and neither net/http nor this gateway implements
  it. Production survived only because elitea-main's proxy transport pins
  http/1.1; a direct in-cluster h2 client failed at an opaque non-Hijacker
  assertion, after the caller believed the handshake had started. Pinning ALPN
  turns that into a clear negotiation failure.

- **[2026-08-20] The dependency is `github.com/coder/websocket` v1.8.15 (ISC).**
  It is net/http-native (`Accept(w, r, opts)` / `Dial(ctx, url, opts)`), every
  operation takes a context, and it serialises writes internally — which is what
  lets the keepalive pinger share a socket with the forwarding goroutine without
  a lock of ours. Its own `require` block is empty, so it costs exactly one
  module. bifrost/core owns NO socket for this surface: there is no realtime
  request method, the provider supplies a URL, a header set and a subprotocol,
  and the CALLER dials, frames and pumps (core's own reference use is
  `internal/llmtests/realtime.go`).

- **[2026-08-20] The route forwards an ALLOWLIST of caller query parameters onto
  the provider URL. `intent` is on it; `model` is not.** *Finding:* the one
  client this route has —
  `legacy/plugins/indexer_worker/methods/indexer_asr_realtime.py` — dials
  `/v1/realtime?model=<m>&intent=transcription`, and `intent` selects the
  provider's TRANSCRIPTION session mode. bifrost's `RealtimeWebSocketURL` builds
  `<base>/v1/realtime?model=<model>` and core@v1.7.3 holds ZERO occurrences of
  "intent", so the parameter was dropped: the provider opened a CONVERSATIONAL
  session for the only caller the feature has. *Decision:* forward the
  allowlisted parameters (`realtimeForwardedParams`, today exactly `intent`),
  never the caller's whole query. A passthrough would let the caller rewrite
  `model` — undoing `mapModel` and the price gate — or name `api-key`,
  `api-version` or `deployment` and pick the credential or the Azure deployment
  the gateway dials. A parameter already on the provider URL is never
  overwritten, so the gateway's own values win whatever the allowlist grows to.
  Add a name only when it selects a provider session MODE.

- **[2026-08-20] A client frame that changes the session model re-runs the WHOLE
  admission sequence, and the session is CLOSED when it fails.** *Finding:*
  `mapModel`, the price gate and `checkBudget` all ran against the `model` QUERY
  parameter, but the model the provider serves is changed by a client frame:
  `session.update` carries `session.model` (`schemas.RealtimeSession.Model` is a
  first-class field) and `transcription_session.update` carries
  `session.input_audio_transcription.model`. The uplink forwarded both verbatim,
  so an admitted, priced model became an UNPRICED one one frame after the
  upgrade, and `billTurn` kept pricing the ORIGINAL. Everything H2 refuses at the
  upgrade was reachable through that hole. *Decision:* re-run `mapModel` → price
  gate → budget gate for the new name; on success ADOPT it (so billing follows
  the model the provider serves) and REWRITE the frame to carry the mapped
  provider name; on failure close the session with 1008 and the OpenAI-shaped
  refusal. *Why not refuse the frame:* `indexer_asr_realtime.py` opens EVERY
  session with `transcription_session.update`, and that frame carries the audio
  format, the language and the VAD settings as well as the model. Dropping it
  leaves the session with no transcription configuration at all — a silent,
  total failure of the only caller. *Why close instead of stripping the model:* a
  session that quietly kept serving the old model would answer a request the
  caller never made, and the caller could not tell.
  A session therefore holds TWO model slots — the response model and the
  input-transcription model — and each turn bills against the model that
  produced it. Pricing a transcription turn with the conversation model's rate
  is a wrong number, not a missing one.

- **[2026-08-20] A live session bounds every gate call itself.** *Finding:*
  `regate` and `gateTurn` called `admissionVerdict` with the SESSION context,
  which has no deadline by design. `admissionVerdict` bounds each store read
  with `budgetGateTimeout` — but that is a context DEADLINE, and a store that
  STALLS while it ignores its context returns nothing at all. The re-check
  goroutine then parked for ever: the ticker never fired again and the session
  ran un-gated for the life of the process. *Decision:* `gateVerdict` runs the
  verdict on its own goroutine and waits `realtimeGateTimeout`
  (`2 x budgetGateTimeout + 1 s`, so a merely SLOW store still answers). A
  timeout is an OUTAGE and decision H1 applies to it: refuse the turn, keep the
  socket, count it toward `maxConsecutiveBudgetOutages`.

- **[2026-08-20] A session ends in ONE order: REFUSE, then CLOSE, then CANCEL.**
  *Finding (F):* the 402 path closed the client socket BEFORE cancelling and
  never set the refusing flag, so the uplink kept forwarding client events to
  the provider for the whole close handshake — which coder/websocket runs for up
  to a HARDCODED 5 s. An exhausted budget paid for five more seconds of
  inference. *Finding (G):* the same order made `Close` wait for the peer's close
  reply while the uplink held the connection's `readMu`; one silent peer burned
  5.001 s of the 5 s `RealtimeCloseTimeout`, and `CloseRealtimeSessions`
  returned with the session STILL LIVE — so `DrainBilling` closed billing while
  that session's last turn was in flight. *Decision:* `realtimeSession.end` sets
  `refusing` FIRST (spend stops at once), then closes, then cancels; and
  `wsSocket.Close` waits `realtimeCloseHandshakeBudget` (1 s) for the peer's
  reply and then walks away. The close FRAME is written before that wait, so the
  caller still learns WHY the session ended.
  **The reviewers' literal prescription — cancel first, then close — was
  MEASURED and rejected.** The session context is the context the uplink reads
  the CLIENT socket with, and coder/websocket arms a `context.AfterFunc` that
  closes the connection ABRUPTLY when it fires (`conn.go`, `setupReadTimeout`).
  Cancel-then-close delivered the close status on 8 runs out of 30 and an
  unexplained EOF on the other 22, so the caller usually could not tell a budget
  refusal from a crash. `end()` records the first reason a session ends, so
  `run()`'s tidy close can no longer race it either.

- **[2026-08-20] The provider is dialled AFTER `websocket.Accept`, and a
  non-upgrade request gets an OpenAI-shaped 426.** *Finding:* the dial ran
  first, so every plain GET, every scan and — because the Origin allowlist lives
  INSIDE `Accept` — every REFUSED cross-site handshake opened one outbound
  WebSocket to a paid provider before it was refused. *Decision:* accept the
  client socket first. The price is that a dial failure has no status line left,
  so it is reported on the socket as the same OpenAI-shaped `error` object every
  other refusal carries, followed by close 1011. The gateway also detects a
  non-upgrade request itself (`isWebSocketUpgrade`) and answers 426 with the
  nested error body, because the library's own 426 is plain text and every /llm
  route refuses in the OpenAI shape (spec 2.5). The client socket is accepted
  with this surface's one subprotocol, `realtime`, because the provider's answer
  is not known yet; the two sides negotiate separately and both are logged.

- **[2026-08-20] Four counters were added because the money path had no signal
  where it needed one.**

  | Counter | The silence it ends |
  |---|---|
  | `gateway_realtime_frames_dropped_total` | `..._turns_refused_total` had its only `Add` in `refuseTurns`, which `regate` calls once per re-check TICK. At the shipped 15 s interval an operator read "1" while a caller streaming 20 audio frames a second had 300 thrown away. The drops are counted where they happen now, and `turns_refused` counts TURN STARTS only. |
  | `gateway_realtime_turn_basis_mismatch_total` | H2's probe admits EITHER basis, and a turn bills on whatever the provider reports. A token-priced model that reports DURATIONS bills nothing, and `updateUsageUnits` answers `billNotBillable`, which no realtime counter saw. The session was H2 admitted and billed zero for its whole life. |
  | `gateway_realtime_turns_unbilled_total` | `billTurn` DISCARDED `billRefused` — real, provider-reported spend dropped because billing was draining. It now publishes `budget.unbilled_stream` with the existing `billing_refused` reason and a `realtime_turn` outcome, exactly as `streamSettler` does, so the one alarm covers both surfaces. |
  | `gateway_realtime_sessions_closed_model_total` | The mid-session model refusal above. |

  `billTurn` also no longer returns silently when the codec cannot DECODE a
  terminal frame. The type is read from the raw frame instead, so such a turn is
  billed when its usage is still readable (`ExtractRealtimeTurnUsage` takes the
  raw bytes) and counted as unpriced when it is not. A turn is also billed when
  the forward to the CALLER fails: the provider had already done the work, and
  returning before `billTurn` was the free-inference-on-disconnect class
  `stream_drain.go` exists to prevent.

- **[2026-08-20] A turn that reports no usable usage is COUNTED, never billed as
  zero.** `ExtractRealtimeTurnUsage` reads `response.usage` off `response.done`
  ONLY. A transcription-intent session emits neither, so bifrost returns nil for
  the event that DOES carry a well-formed top-level `usage` object — this
  gateway parses that envelope itself. Worse, the same extractor returns a
  NON-NIL, ALL-ZERO struct for a duration-shaped envelope, so `if u != nil {
  bill(u) }` bills zero and reports success. Every reader here discriminates on
  the QUANTITY, never on the pointer. A turn with no usable quantity raises
  `gateway_realtime_turns_unpriced_total` and bills nothing; no number is
  invented for it. A `total_tokens`-only envelope is unpriced for the same
  reason: input and output are priced at different rates, so splitting a total
  between them would be a figure the gateway made up.

- **[2026-08-20] A mid-session budget re-check is NOT a request, and it no longer
  feeds the amplification backstop.** *Finding:* `gateVerdict` called
  `admissionVerdict`, and `admissionVerdict` records a hit in the
  per-(project, model) loop breaker. The re-check runs on a ticker for the whole
  life of every session, so the gateway's own gating work arrived in that
  sliding window as if it were tenant traffic. Enough long sessions on one
  project and model opened the circuit for that project's REAL /llm requests —
  an availability defect the gateway caused itself. *Decision:* the verdict
  function takes an `admissionMode`. An ARRIVAL calls `loopBreaker.allow`, which
  reads the circuit and records the hit. A RE-CHECK calls `loopBreaker.observe`,
  which reads the circuit and records nothing. `recheckVerdict` is the re-check
  entry point and the realtime route is its only caller. The re-check still
  RESPECTS an open circuit: dropping the read would put a live session outside a
  control every other path obeys. Tests:
  `TestRealtime_TheBudgetRecheckIsNotCountedAsARequest`,
  `TestRecheckVerdict_ObservesTheBackstopWithoutFeedingIt`,
  `TestLoopBreaker_ObserveReportsTheCircuitAndRecordsNothing`.

- **[2026-08-20] Decision H1's outage counter applies to a 503 ONLY.**
  *Finding:* `regate`'s default branch counted EVERY non-Allow, non-402 verdict
  toward `maxConsecutiveBudgetOutages`. H1 was authored for one condition — the
  budget store did not answer — and a tripped loop breaker is a different
  condition with a different lifetime (`DefaultLoopBreakerOpenFor` is 5 s). A
  live call was therefore torn down under a policy nobody wrote for it, and for
  a condition that had usually already cleared. *Decision:* the branches are
  separated. A 503 refuses the turn, keeps the socket and counts toward H1. Any
  other refusal refuses the turn, keeps the socket and counts NOTHING — the
  counter is left unchanged rather than reset, because such a verdict says
  nothing about whether the store is reachable. Only an Allow ends an outage
  run. Test: `TestRealtime_ATrippedBackstopRefusesTurnsButKeepsTheSession`.

- **[2026-08-20] The upstream reports the NEGOTIATED subprotocol, not the
  declared one.** *Finding:* `RealtimeUpstream.Subprotocol` carried
  `RealtimeWebSocketSubprotocol()`, which is only what the dial OFFERED. A
  provider is free to answer with none, so the session log named a negotiation
  that may not have happened. *Decision:* read the value off the opened
  connection (`conn.Subprotocol()`). Test:
  `TestOpenRealtimeSocket_ReportsTheNegotiatedSubprotocol`.

- **[2026-08-20] Each keepalive ping gets its OWN deadline.** *Finding:* the two
  pings shared one context and ran one after the other. `coder/websocket`'s
  `Ping` waits for the pong, so a caller that was slow to answer spent the whole
  shared budget; the provider ping then started on an expired context, answered
  "context deadline exceeded", and the session was torn down on a FALSE liveness
  verdict about a healthy provider. *Decision:* `pingPeers` pings both peers at
  the same time, each under its own deadline (`realtimePingBound`, default
  `realtimeWriteTimeout`). The two sockets are different connections, so a
  concurrent ping on each is safe. Test:
  `TestRealtime_EachKeepalivePingGetsItsOwnDeadline`.

- **[2026-08-20] The production dialer is tested, and the split that made it
  testable.** *Finding:* `DialRealtime` and all four `bifrostRealtimeCodec`
  methods measured 0.0% coverage, because every realtime test injects a fake
  dialer. The one piece of the route that touches the bifrost realtime API — an
  API nobody here had used before — was the one piece nothing ran. *Decision:*
  `openRealtimeSocket` holds everything below the key selection (URL, headers,
  dial, read limit, negotiated subprotocol); it takes the two optional provider
  interfaces, so a stub `schemas.RealtimeProvider` and a real WebSocket listener
  drive all of it. `DialRealtime` itself is also driven end to end against a
  real embedded core whose account points one provider at a test listener
  (`TestDialRealtime_ThroughTheEmbeddedCore`). Coverage went 0.0% → 100%
  (`openRealtimeSocket`, all four codec methods) and 86.7% (`DialRealtime`; the
  two remaining statements need a provider that implements one optional
  interface but not the other). The provider-side `SetReadLimit` is pinned by
  `TestOpenRealtimeSocket_PinsTheProviderSideReadLimit` — deleting the call left
  the whole suite green before.

- **[2026-08-20] A URL parse failure no longer repeats the URL.** *Finding:*
  `realtimeProviderURL` returned `url.Parse`'s own error, and that error QUOTES
  the URL it failed on. The base URL comes from the credential and can carry
  userinfo, so the one function every caller is careful not to log put the URL
  back into the error text. *Decision:* return the REASON only. Test:
  `TestOpenRealtimeSocket_UnparsableProviderURLIsReported`.

- **[2026-10-21] `/llm/v1/realtime` is GET only.** *Finding:* a POST alias was
  mounted beside the GET for a legacy relay that posted to the same path. That
  relay is gone, and a WebSocket handshake is a GET by definition, so the alias
  only ever produced the 426 "not an upgrade" refusal. *Decision:* GET only, at
  every layer: the HTTP router mounts GET (a POST answers chi's 405), the gRPC
  bridge's `routeRealtime` admits GET, and elitea-main's edge route table
  answers a POST with the same 405 body.

## Observability
- **[human decision] 2026-08-17 (issue #465) — `GET /metrics` serves a named
  allowlist. `/debug/vars` stays unpublished.** *Finding:* the
  `gateway_budget_enforcement_enabled` gauge had no route for its whole life.
  `expvar` registers `/debug/vars` on `http.DefaultServeMux`, and this process
  serves its own multiplexer. The comment said operators could alarm on the
  value 0, and no operator could read the value at all. This mattered most for
  issue #304: a gateway that starts while NATS is unreachable enforces nothing
  for the life of the process, and this gauge is the control that reports it.

  *Decision:* mount `/metrics` on the gateway multiplexer, in the Prometheus
  text exposition format, serving the variables `gatewayMetrics` names and
  nothing else. `expvar.Handler()` is NOT used: it writes every variable the
  process publishes, `cmdline` (the process arguments) and `memstats` included,
  on the same listener that serves `/llm`. The wiring gate in `main_test.go`
  forbids the call, and requires the `mux.Handle("/metrics"` mount.

  *Exposure:* the shipped Service is ClusterIP with mutual TLS, and the edge
  proxies only the `/llm` paths, so `/metrics` is reachable from inside the
  cluster and not from a tenant.

  *Proof rule for this route:* a test that reads the variable in the same
  process does not prove a route exists. `TestMetricsRoute_IsServedByTheRunningGateway`
  builds the binary, starts it, and scrapes it over HTTP. Remove the mount and
  that test answers 404, while every handler-level test still passes.

- **2026-12-21 (issue #4298) — `X-Elitea-Client-Session` is a log label, and
  only that.** A client names the session its calls belong to, and the request
  log stores the name in `client_session` (shared migration 0402). The value is
  client input, so:

  - *It is not identity.* elitea-main does not sign it, the gateway takes it
    from the request head and not from the identity metadata, and no
    authorization, budget or routing code reads it.
  - *It is bounded.* 1 to 128 characters of `A-Z a-z 0-9 . _ : -`, first a
    letter or a digit, exactly one value. elitea-main and the gateway each apply
    the rule. A bad value is dropped and the call is served. No log line prints
    a bad value.
  - *The provider never gets it.*
    `TestTheClientSessionNeverReachesTheProvider` proves this through the real
    bifrost core.

  *Why a column and not a log line:* the question is "which session caused this
  spike", and the admin request log answers it. *Why no index:* every read is
  bounded by `occurred_at`, and an index build would hold the lock of the
  hottest table (the rule of 0365).

- **[human decision] 2026-07-26, implemented 2026-08-28 (issue #17) —
  `X-Elapsed-Ms` measures INSIDE the router, up to the resolved credential.**
  *Finding:* the header fed the BFF.9d overhead gate (design §10.2) with
  PRE-DISPATCH time alone. It missed the per-request credential resolution —
  the Account's Postgres read plus the Fernet decrypt — and it missed core
  routing, both of which §10.2 counts as gateway overhead. The staging result
  (p99 17.1 ms) therefore understated the real cost.

  *Decision:* "Move measurement inside the router." bifrost v1.7.3 gives no
  seam around the provider round-trip (`ProviderConfig.NetworkConfig` takes no
  RoundTripper), so "overhead = total minus provider" stays unavailable. The
  boundary is the credential instead: core dials the provider only after it
  holds the key.

  *Mechanism:* the /llm Chat handler puts an `overhead.Meter`
  (internal/overhead) on the `BifrostContext` before dispatch.
  `account.GetKeysForProvider` marks it, because bifrost/core passes the
  caller's own context to that method. The handler stamps the header AFTER the
  router returns — after `ChatCompletionRequest`, and before `beginStream` on
  the streaming path. The Meter keeps the EARLIEST mark: a later mark comes
  from a retry or a fallback, which runs after a provider round-trip. Marks are
  atomic, because core resolves credentials from its provider workers.

  *What the header now covers:* decode, identity verification, loop breaker,
  budget check, the wait in the core provider queue, core routing, and the
  credential read. *What it still excludes:* the provider round-trip and the
  gateway's own response marshalling. A request that resolves no credential (a
  direct key, a plugin short-circuit) reports the pre-dispatch time alone.

  *Consequence:* the number gets LARGER, and it now moves with Postgres and
  with core queue depth. `internal/llmproxy/testdata/p99_overhead_benchmark.json`
  records the OLD, narrower metric; do not read it as a measurement of this one.

## Error mapping
- **2026-10-04 — a provider's status-less `unsupported_operation` refusal
  answers 501 on EVERY route, not only on the audio routes.** bifrost's
  `NewUnsupportedOperationError` carries no HTTP status. It used to fall
  through `statusAndType` to 500 `api_error`, which reads as a gateway crash.
  `statusAndType` serves every handler, so the 501 `invalid_request_error`
  applies to chat, embeddings, rerank, images and audio alike. That is
  deliberate: in each case the provider cannot do the operation, and a retry
  does not help. A 501 is still a 5xx, so the request-log error class does not
  change. The OpenAI SDKs retry every status of 500 or more, so their retry
  behaviour does not change either. A refusal
  that carries an upstream status keeps that status.
  `TestUnsupportedOperation_Is501OnEveryRoute` pins the non-audio routes.

## Resolved follow-ups
- ✅ `SECRETS_MASTER_KEY` + `GATEWAY_IDENTITY_SECRET` now wired via the chart's
  `secrets:` block (valueFrom.secretKeyRef, optional:true default) — provision the
  `elitea-llm-gateway-secrets` Secret out-of-band. env-drift gate updated to read
  `.secrets` keys; allowlist entries removed.
- ✅ `internal/llmproxy` coverage raised 84.2% → 91.5% (coverage_boost_test.go);
  coverage-floor bumped to 85.
- ✅ `/llm/v1/messages/count_tokens` now budget-gated (was the 4th "unmetered path"
  found — by dogfooding the saved gateway-review workflow on PR#6, after 3 manual
  rounds missed it). `checkBudget(...,0)` before `CountTokensRequest`; no updateUsage
  (count_tokens has no billable usage). Guarded by TestBudgetGate_CountTokens_Block402.
- ✅ Wiring gate now guards `llmproxy.WithBudgetGate(` — the point that attaches the
  gate to the handler was the single most critical UNasserted wiring; mutation-verified.
- ✅ env-drift regex `[a-zA-Z]+Or` → `[a-zA-Z0-9]+Or` (was blind to `uint32Or`, so the
  `LLM_BUDGET_CB_*` vars were silently skipped); CB vars added to values.yaml.
- ✅ (elitea-platform storage-migration-plan.md S17) env-drift-check.sh's own
  `_test.go` exclusion was a no-op: `grep -rho` strips filenames before the
  next stage's `grep -v '_test.go'` filter ever sees them, so every
  integration-test-only env var (e.g. `ELITEA_TEST_DATABASE_URL`) was
  misreported as a production FAIL for BOTH services. Fixed by dropping `-h`.
  Also added detection for elitea-main's `lookup("VAR")`-parameter indirection
  (storage.ConfigFromEnv's injectable-lookup pattern, distinct from the
  existing `fooEnv = "VAR"` const-indirection case), which no existing
  pattern matched — every var read that way was misreported as dead chart
  config. elitea-main's chart now wires the S17 storage vars (S2/S5/S12) for
  real and the allowlist was trimmed to match; the check now also runs as
  its own `env-drift` job in `ci-go.yml` (previously it was only reachable
  via `ci-gateway.yml`'s path-scoped trigger, which never fires for an
  elitea-main-only or chart-only change — see the next line).

## Known follow-ups (not blocking, need a human)
- Re-baseline the BFF.9d threshold against the wider `X-Elapsed-Ms` (issue
  #17). 50 ms was set against the pre-dispatch-only metric. The new value adds
  a Postgres round-trip, a Fernet decrypt and the core queue wait, and a cold
  pool can exceed 50 ms. The number needs a k6 run on staging
  (`cmd/cutover-ctl/testdata/overhead_loadtest.js`); it cannot be measured from
  a unit test, so the threshold is unchanged for now.
  **The direction of the error is safe, and that is why this waits for #19
  rather than blocking it (2026-09-06).** The header is a strict SUPERSET of
  what it reported before: the same start instant, a later stop instant. An
  unchanged threshold over a larger measurement can therefore produce a FALSE
  FAILURE and never a false pass, so the gate cannot sign off a hop it did not
  measure. `parseK6SummaryForOverhead` already refuses the two ways a run could
  report a flattering number it did not earn — a summary with no
  `gateway_overhead_ms` metric, and one whose `gateway_overhead_fallback`
  counter shows the header never arrived. What remains is a tuning decision on
  real staging numbers, and it needs a deployed gateway (#19).
  The measurement itself cannot silently narrow again:
  `TestElapsedHeaderIsAlwaysFedByAMeter` reads the source and fails a stamp
  that is not fed by `overhead.Meter.Overhead`, or a handler that stamps the
  header without attaching a Meter.

  **[2026-09-07] A local sample, not the BFC.1 staging measurement.** This
  entry records `X-Elapsed-Ms` values from the standalone-full compose stack
  (`ghcr.io/elitea-ng/elitea-llm-gateway:standalone`, built 2026-09-07T01:12Z,
  the mTLS listener at `:8083`). It does not close this follow-up: BFC.1 still
  needs the k6 p99 from the ArgoCD staging playground named in issue #19.

  `/metrics` on this deployed image publishes no overhead or
  credential-resolution series. It exposes only the allowlist in
  `gatewayMetrics()` (budget-enforcement gauge, SSE gauge, model-map/audio/
  realtime/budget-outage counters). The BFF.9d value stays a per-request
  response header, read by k6 into the `gateway_overhead_ms` trend metric, by
  design (bifrost v1.7.3 gives no round-trip seam, so a Prometheus histogram
  cannot isolate the hop either).

  20 unary `POST /llm/v1/chat/completions` requests carried project 1's real
  `platform-qwen` configuration: provider `vllm`, `api_base
  http://192.168.29.60:8000/v1`, model `Qwen/Qwen3.5-35B-A3B-FP8`. Credential
  resolution ran for every request — each one reached the real vLLM host and
  got back `"The model \`Qwen/Qwen3.5-35B-A3B-FP8\` does not exist"` (that vLLM
  host now serves `unsloth/Qwen3.8-27B-NVFP4`; the model name drifted after
  someone configured project 1, and it is not an issue-#17 defect). A 200
  response needs a stored-configuration edit, and the read-only mandate on
  this stack forbids that edit, so this sample has no successful completion in
  it.

  `X-Elapsed-Ms` (credential resolution included, provider round-trip
  excluded): min 0.648 ms, avg 0.915 ms, max 2.313 ms, n=20. Every value stays
  one to two orders of magnitude under the unchanged 50 ms default. This
  single-process, single-connection sample cannot stand in for the k6 p99 that
  BFC.1 needs, and it does not carry concurrent load. It does confirm the
  SUPERSET direction argued above in a live deployment. The full sample and the
  request recipe are on issue #17.
- ~~Set `secrets.*.optional: false` ... for `GATEWAY_IDENTITY_SECRET`~~ — DONE
  2026-08-09 (issue #11, see the Trust-boundary entry above): it is `false` in
  the base chart for both the gateway and elitea-main. `SECRETS_MASTER_KEY`
  is mandatory too since 2026-10-09: the binary refuses to start without it
  (`cmd/elitea-llm-gateway/master_key_gate.go`, elitea-main's rule and opt-out
  `ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS=true`), and the chart renders the reference
  `optional: false` and refuses a values set with none
  (`deploy/helm/tests/render-gateway-master-key.sh`).
- elitea-main env-drift is still WARN-heavy for vars read via a default
  (`ELITEA_RUNTIME_ENABLED`, `REDIS_URL`, and ~19 others) with no chart
  override knob at all — real, now-visible (the two bugs above previously
  hid most of it), and left as accepted debt: wiring 20+ unrelated knobs
  into values.yaml was out of scope for the storage-migration work that
  surfaced this. WARN does not fail CI.

## 2026-12-23: ids of projects and other moved objects are GUIDs (ADR-0068, #4477)

- A project id is the canonical GUID text everywhere the gateway holds it: the
  `X-Elitea-Project-Id` header, the budget `scope_id` (`<project GUID>` for a
  project, `<project GUID>:<user number>` for a member), the counter subjects,
  the rate-limit bucket keys, the request log and the policy scopes
  (`scope.project_ids`, `scope.agent_ids`, `scope.team_ids` are lists of GUID
  strings). The user id stays a number.
- Reading is strict. Upper case, no dashes, an old number and the all-zero GUID
  name no object. A policy row whose scope lists such an id is rejected instead
  of being read as a wider scope.
- A request with no usable project is not billed and is not capped, as before.
  The "no project" value is the zero value of the type, never a number.
- `ELITEA_AI_PROJECT_ID` is read strictly at start (see `config.PublicProjectIDFromEnv`).
- The credential grant and the scope token are version 2 (16 GUID bytes for the
  project), see `internal/credentialgrant`.


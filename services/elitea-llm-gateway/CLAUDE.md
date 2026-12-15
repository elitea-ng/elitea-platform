# CLAUDE.md — elitea-llm-gateway

Standing rules for any agent working in this module. These are decisions already
made (see DECISIONS.md for rationale) — apply them WITHOUT re-asking. They exist
because each was a real bug found across 3 review rounds.

## Build / test (non-negotiable)
- This is a **standalone Go 1.27 module (go 1.27.5), NOT in the root go.work** (also Go 1.27). ALWAYS build
  and test with `GOWORK=off` (e.g. `GOWORK=off go test -race ./...`,
  `GOWORK=off golangci-lint run ./...`). Plain `go test` from the workspace fails.
  golangci-lint must be built with Go 1.27 (v2.13 or later; CI pins v2.15.0).
- Before claiming done, BOTH must be green: `GOWORK=off go test -race ./...` AND
  `GOWORK=off golangci-lint run ./...`. `go vet`/`go test` alone is not enough —
  CI runs golangci-lint and it has caught real bugs (ineffassign, errcheck).

## Money path (correctness-critical)
- Money is **int64 nano-USD end to end**. NEVER introduce a float on the money
  path. Prices are **per-1M tokens** (guard the 1000× denomination bug).
- Use `math/big` where an int64 multiply could overflow; guard `big.Int.Int64()`
  with `IsInt64()`.
- **A cut stream settles from the provider's ACCUMULATED count, read off the
  context handle** (`schemas.BifrostContextKeyStreamAccumulatedUsage`,
  `streamSettler.accumulatedUsage`, issue #79). Three rules hold that path
  together, and each one was a real defect first:
  1. Read the HANDLE, never the cancellation chunk. bifrost delivers that chunk
     with a `select` against a context the gateway has already cancelled, so
     both cases are ready and delivery is a coin flip (~half the streams).
  2. Reject a count at or below `placeholderOutputTokens`. Anthropic's
     `message_start` reports `output_tokens: 1` before it generates anything,
     and the accumulator MAX-merges, so a mid-stream cut sees that value
     unchanged. Billing it is an ~89% underbill reported as a success.
  3. A partial bill STILL publishes `budget.unbilled_stream`, with reason
     `partial_provider_usage`. A partial count is a floor, not the total.
  Precedence is terminal trailer > partial > nothing, and it only moves up.
  Read the handle ONLY after the provider closed the channel: the provider
  mutates it in place, and the close is the sole happens-before edge.
- **A CALLER disconnect on a stream cancels the provider AT ONCE and bills an
  estimate** (issue #1201, human decision 2026-11-02, `stream_disconnect.go`).
  It is the ONE exit where an estimate reaches the money path. Keep its rules:
  the trailer still wins when it arrived; output is never below what was
  RELAYED (count after a successful write, never before); the prompt estimate
  counts text only, never inline media; the row is marked
  `client_disconnected_usage_estimated` and the event `estimated_on_disconnect`.
  Every other early exit keeps the grace drain and the no-estimate rule.

## Enforcement policy (do not weaken without a human)
- **Fail CLOSED** on a budget-store / Postgres read error while NATS is up — never
  substitute a zero/unlimited snapshot. A DB blip must not grant unlimited spend.
- **The gateway REFUSES TO START when it can enforce nothing and nothing else
  would say so** (issue #304, `cmd/elitea-llm-gateway/budget_startup_gate.go`).
  `LLM_BUDGET_REQUIRE_ENFORCEMENT` selects the posture: `auto` (default) refuses
  when `GATEWAY_NATS_URL` is empty AND the database holds an enforcing budget
  row, `on` refuses whenever the gate is not wired, `off` is the documented
  opt-out. Do NOT make `auto` refuse to START on a CONFIGURED-but-unreachable
  NATS: that state recovers by itself (issue #315). But until it recovers, the
  gateway REFUSES every spend route with 503 `nats_unavailable` (human
  decision, DECISIONS.md 2026-10-16): `/readyz` does not keep traffic out,
  because the mTLS chart probes with `tcpSocket` and direct callers ignore
  readiness. So a boot during a NATS outage must not serve unmetered. Do not
  revert this to serving without a human. Do NOT let a probe that FAILED to
  read the budget tables be read as "no budgets".
- **The NATS-down degraded cap is a FLEET bound** (human decision, the owner
  approved it on 2026-10-22, DECISIONS.md). Each replica admits
  `failmode.PerReplicaShare(cap, ExpectedReplicas)` = `floor(cap / N)`, minimum
  0, in FRESH_SAFE and FRESH_NEAR alike. Do NOT round up and do NOT add a
  positive minimum: either lets N replicas spend more than the cap. A set
  `LLM_BUDGET_EXPECTED_REPLICAS` that is not digits-only and ≥ 1 makes
  `config.FromEnv` return an error and `main` refuse to start; do not let it
  fall back to 1 (an empty value is refused too). A pod that starts during an
  outage gets no share because the boot window refuses it (503, 2026-10-16).
- **A NATS-down admission RESERVES against the share** (human decision,
  2026-10-22, supersedes 2026-08-09 for the degraded states only).
  `CheckBudget` reserves with `DegradedCounters.TryReserve` (atomic); a share
  smaller than the reservation refuses (402), do NOT cut the reservation to
  the share. The request carries the hold in `failmode.Holds`, which the
  router-root middleware `DegradedHoldsScope` creates. The holds go when the
  LAST pin drops: the request's own pin drops when the HTTP handler returns,
  and each biller pins before it hands a cost to a goroutine and unpins after
  the cost is on the counter. NEVER tie a release to a context cancel: a
  client disconnect cancels before the bill. A new billing path MUST pin
  (`failmode.HoldsFrom(ctx).Pin()`) and unpin after its bill; a stream settler
  MUST pin in the handler's goroutine (`pinHolds`). A mid-session re-check
  MUST stay check-only (`recheckVerdict` wraps `failmode.CheckOnly`): it
  reserves nothing and does not count the session's own hold.
  A metered admit (`/llm/v1/metered/admit`, #1238) is followed by provider
  spend AFTER its handler returns, so it pins its holds itself
  (`meteredHolds`): the pin drops when that admission's settle has billed on
  this replica, or when the admission expires. Do NOT drop it at the admit.
- Budget gate runs **before** the provider on EVERY /llm endpoint (chat,
  responses, text, embeddings, images, messages). Adding a new endpoint? It MUST
  call checkBudget before dispatch and updateUsage after.
- **Read the budget path with `h.budget()`, ONCE per operation.** The gate, the
  price calculator, both event publishers and the `budget_used` reader are one
  immutable value behind one `atomic.Pointer`
  (`internal/llmproxy/budget_plane.go`), because a gateway that boots during a
  NATS outage installs them later, while it serves traffic (issue #315). Do NOT
  add a plain `Handler` field for anything on that path, and do NOT load the
  plane twice in one operation — pass the snapshot down, as `admissionVerdictFor`
  and `spawnBillingGoroutine` do. `InstallBudgetEnforcement` installs ONCE: it
  refuses a nil gate and refuses to replace one. Keep both refusals; they are
  what makes the snapshots safe and what stops a transport error from turning
  enforcement off.
- The model a caller sends is **mapped to the provider's own model name before
  dispatch** (`mapModel`, internal/llmproxy/modelmap.go). Adding a new endpoint
  that carries a model? It MUST call `mapModel` after the decode and BEFORE
  `checkBudget` — the provider must not see an unmapped id, and the cost tables
  are keyed by the provider's name.
- An **unreadable model set REFUSES the request** (issue #469, 2026-08-17; this
  line replaces the earlier "do not fail closed without a human"). The three
  conditions get three behaviours: an empty project identifier answers 404
  `model_not_found`; a nil database handle and a query failure with no cache
  answer 502 `model_catalogue_unavailable`. Do not make any of them forward the
  caller's model unmapped again without a human (DECISIONS.md, "Model-name
  mapping"). The permissive path is the STALE CACHE in `List`: a query failure
  with a cached list still maps and dispatches, so a database blip is not an
  outage. Do not delete that path.
- `mapModel` gates every dialect against ONE model set, built from the
  `(section, type)` pairs in `addressableModelSections`
  (internal/llmproxy/models.go). Add the pair there when you add a route that
  dispatches a new kind of model, and add its case to
  `addressableSectionCases()` in `model_sections_test.go`. A missing pair makes
  the gateway answer 404 `model_not_found` for a model the project configured
  correctly — that is how /llm/v1/embeddings and /llm/v1/images/* broke. Do NOT
  work around it by seeding the model as an `llm`/`llm_model` row: those rows are
  the chat catalogue the web model picker reads.
- Error bodies are **OpenAI-shaped on ALL /llm routes** (spec §2.5): nested
  `{"error":{"message","type","code"}}`. 402=budget_exceeded/insufficient_quota,
  429=rate_limit_error/rate_limit_exceeded, 503=service_unavailable/nats_unavailable.
  Do NOT emit Anthropic-shaped errors on /llm/v1/messages.
- **A realtime session is gated MORE than once.** `/llm/v1/realtime` hijacks the
  connection, so every admission step (mapModel, the price gate, `checkBudget`)
  MUST run before `websocket.Accept` — after it there is no `http.ResponseWriter`
  to refuse with. A live session re-asks the SAME verdict on a ticker
  (`recheckVerdict`, `LLM_REALTIME_BUDGET_RECHECK_SEC`); that ticker is the
  MANDATORY bound, because bifrost's turn-start signal is one the only known
  caller never sends. Use `recheckVerdict` and NOT `admissionVerdict` for any
  mid-session gate call: `admissionVerdict` records a hit in the loop breaker,
  and a ticker that records one turns the gateway's own gating work into tenant
  traffic (DECISIONS.md, 2026-08-20). Bill per TURN, never once per session. An UNPRICED
  realtime model is refused at the upgrade (DECISIONS.md, human decision H2) and
  a mid-session gate outage refuses the turn while keeping the socket open (H1).
  H1's consecutive-outage counter counts a 503 and NOTHING else; a refusal that
  is not an outage refuses turns and keeps the socket without counting.
  Do NOT reuse `streamSettler`, `drainWg`, `drainClosing` or `StopStreamGrace`
  for it — DECISIONS.md "Realtime sessions" says why each is wrong.
- **Admission does not end at the upgrade.** A client `session.update` or
  `transcription_session.update` can change the model the provider SERVES, so
  `admitFrameModels` re-runs mapModel, the price gate and the budget gate for
  the new name, adopts it when it passes, and closes the session when it does
  not. Keep it: without it, H2 is bypassed one frame after the handshake. The
  provider URL receives only the ALLOWLISTED caller query parameters
  (`realtimeForwardedParams`; `intent` is on it, `model` is never).
- **A session ends through `end()` only, in the order refuse → close → cancel.**
  Do NOT reorder it. Cancelling first destroys the close frame, because
  coder/websocket closes the connection abruptly when the read context fires,
  and the caller then cannot tell a budget refusal from a crash (measured: 8
  close frames delivered out of 30). Every mid-session gate call goes through
  `gateVerdict`, which bounds it: a budget store that STALLS rather than fails
  would otherwise park the re-check goroutine for ever and leave the session
  un-gated.
- A budget refusal puts the SCOPE in `error.code` and always keeps
  `error.type = "budget_exceeded"` (`budgetErrorType` /  `budgetCodeProject` /
  `budgetCodeMember` in internal/llmproxy/budget_gate.go). elitea-sdk matches on
  the type alone, then reads the scope from the code. A refusal typed with its
  scope is not read as a budget refusal at all, and the SDK then feeds the
  policy rejection back to the model as message content. The member ceiling is
  the one refusal whose code is not the OpenAI canonical one; the project
  ceiling keeps `insufficient_quota` because the cutover gate asserts it and the
  SDK resolves an unknown code to the project scope.
- **Every ceiling that refuses sends a soft alert first.** `trySoftAlert` is
  scope-generic (issue #510): pass `scope` + `scopeID`, and run it for the
  member ceiling as well as the project one. Give each scope its OWN
  pre-increment snapshot; the crossing test compares that scope's before with
  that scope's after. Add a new ceiling? It MUST get a crossing check too.
  Publish the event on the PROJECT's subject for every scope —
  `PublishSoftAlertEvent` builds `gateway.events.project.<id>.events` from its
  first argument, so a member scope_id there reaches nobody. Put which budget
  crossed in the payload (`scope`, `scope_id`, `user_id`).

## Security / trust boundary
- **CORS does not apply to a WebSocket handshake.** `/llm/v1/realtime` is the
  first /llm path a browser could open cross-site. The accept-side Origin
  allowlist (`LLM_REALTIME_ALLOWED_ORIGINS`) is EMPTY by default, which is the
  same-origin rule and not "no policy". NEVER set `InsecureSkipVerify`.
- The edge (elitea-main) trusts `X-Auth-*` / `X-Elitea-*` ONLY from a configured
  trusted proxy (`TRUSTED_PROXY_CIDRS`, checked against RemoteAddr, deny-by-default).
  Strip client-supplied Cookie/Authorization/X-Api-Key/X-Auth-*/X-Elitea-* before
  proxying; the gateway sees only edge-signed identity.
- Never log credentials/tokens/master keys or a URL containing userinfo (redact).
- **The gateway holds no vault key** (issue #2974). Provider and guardrail
  secrets come ONLY from elitea-main's `ProviderCredentialService`
  (`internal/account/remote_resolver.go`, mTLS client cert
  `GATEWAY_CREDENTIAL_TLS_*`), with the call's `x-elitea-credential-grant`
  forwarded unchanged. Select rows first, every guard first, then ONE batched
  call; a refused row is never sent. Only a `not_permitted` row is skipped
  (unlinked); a broken secret fails the call. No fallback source when Main fails: the
  typed `credential_resolver_unavailable` (502) or `credential_not_permitted`
  (403). Never add a vault read, a key variable or `centry.secrets_*` SQL:
  `internal/account/no_vault_key_test.go` fails the build. Never log material,
  the grant or a field value; never cache a refusal. The cache key carries the
  binding of the grant's scope token (#3501: the model, or "none", or
  project scope; no token is project scope, for a Main of the release before): never serve
  an entry across bindings. A credential change event from Main
  (`elitea.credentials.v1.changed`, #3515) drops entries; the TTL is the
  backstop only.
- **The pod's Google identity is the platform's** (`auth_mode: workload_identity`,
  `internal/account/workload_identity.go`). Admit it ONLY when
  `GATEWAY_WORKLOAD_IDENTITY_ENABLED=true` AND the row is a shared row of the
  public project — decide from the row's project and `shared`, never from the
  `shared:` key prefix. Refuse every other case with a named reason; never fall
  back to a key or to bifrost's `DefaultAzureCredential`. A DIAL ID token is
  served with its key ALONE, because the context token reaches every key bifrost
  picks. The probe routes admit it only for the signed public project.
  Since #3887 the mode also covers Bedrock, Azure OpenAI and Vertex outside
  GKE through ONE configured source (`internal/workloadidentity`). Build every
  provider key yourself from the gateway's own exchange; never set a bifrost
  `RoleARN` and never rely on an SDK default chain. Check every token endpoint
  against the egress allowlist before you contact it; never log or return a
  token, a key or a token endpoint's body.
- **The hop marker is the loop detector; the loop breaker is not** (issue #164).
  The gateway sets `X-Elitea-Llm-Hop` on every outbound provider request
  (`internal/account`) and refuses an inbound request that carries this
  deployment's own marker (`internal/llmproxy/hopguard.go`, mounted on the
  ROUTER ROOT in `internal/api/router.go`). Keep three rules:
  1. Key it from `GATEWAY_HOP_SECRET` ONLY. Never use `GATEWAY_IDENTITY_SECRET`
     and never derive one from the other. The marker goes to every upstream, and
     a provider `api_base` is tenant-authored.
  2. Keep detection STATELESS. Read the header, compare it, refuse that request,
     record nothing. Any upstream can harvest the marker, so a refusal that fed
     a counter or opened a circuit would become a cross-tenant denial of
     service.
  3. Mount it on the router root, not per route. A loop can aim at a path the
     gateway does not serve, and a 404 never reaches admission.
  The browser edges delete every other `X-Elitea-*` name; this one is exempt on
  purpose. `mustForwardHeaders` in `services/elitea-main/tests/deployedge/
  edge_identity_strip_test.go` holds the exemption, and
  `internal/hopmarker/path_pin_test.go` fails when the two modules drift.

## Wiring (the bug class that recurred 3×)
- Any lifecycle method (Start/Drain/DrainBilling/Close) that must run to be
  effective MUST be called from the composition root (`cmd/.../main.go`) AND
  guarded by the wiring test in `cmd/elitea-llm-gateway/main_test.go`
  (`TestMainWiring`). A unit test proving the method works in ISOLATION does not
  prove main() calls it. When you add such a method, add its assertion there.
- Any env var the code reads (config.go) MUST either be settable by the
  Helm chart (`deploy/helm/elitea-llm-gateway/values.yaml`) or be on
  `scripts/env-drift-allowlist.txt` with a justification. `scripts/env-drift-check.sh`
  enforces this in CI.
- An operator control MUST have a route. A published `expvar` variable has none:
  `expvar` registers `/debug/vars` on `http.DefaultServeMux`, and this process
  serves its own multiplexer (issue #465). Add the variable to `gatewayMetrics()`
  in `main.go`, and it reaches `GET /metrics`. Do NOT mount `expvar.Handler()`:
  it publishes every variable, `cmdline` and `memstats` included, and
  `TestMainWiring` forbids the call. Prove such a route with an HTTP request to
  a RUNNING gateway; a test that reads the variable in the same process proves
  nothing.

## Budget refusal body (the defect that shipped)
- A budget refusal puts the SCOPE in `error.code` and keeps `error.type =
  "budget_exceeded"`. A client that matches on the type and reads the scope from
  the code (elitea-sdk did, and OpenAI-style clients do) cannot recognise a
  refusal that puts the scope in the type: the policy rejection then reaches the
  model as message content. That shipped once while every Go test passed. The
  SDK compatibility gates that caught it went with the Python worker, so keep
  the Go assertions on the refusal body strict.

## Language (ASD-STE100)
Write ALL agent-authored text in ASD-STE100 Simplified Technical English: GitHub
issues, PR bodies, review comments, commit messages, and documentation edits.
Rules that apply here:
- Write short sentences (max 20 words for an instruction, max 25 for a description).
- Give one instruction per sentence. Use the active voice and the present tense.
- Use one approved term for one thing; do not switch between synonyms.
- Start an instruction with the verb (e.g. "Set GOWORK=off before you build").
Code identifiers, file paths, log excerpts, and quoted output are exempt.

## Autonomy boundary (for agent-driven review/fix loops)
An agent may run review→fix→verify→push autonomously ONLY within these limits:
- Fix only findings tagged **autoFixable** (mechanical: wiring, error handling,
  test strengthening, doc/lint). 
- **NEVER** change, autonomously, any of: the fail-open/closed policy, the trust
  boundary / CIDR model, the money denomination, the async-billing overshoot
  bound, or anything in DECISIONS.md marked "human decision". Escalate those.
- Only advance while CI stays green; if a gate goes red, stop and report.
- Verify every fix against its own gate (`-race`, lint, the wiring/env/coverage
  gates) before committing — do not trust a subagent's self-report.

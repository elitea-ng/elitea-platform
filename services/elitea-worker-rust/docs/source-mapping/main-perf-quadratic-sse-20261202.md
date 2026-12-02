# Go Main Quadratic Persistence & SSE Auth/DB Bottlenecks (PR 2A)

## Business behavior taken from the current platform (and what was deliberately not ported)

- Preserved observable Go Main behavior for chat agent trace persistence (`chat_message_trace_step` + `elitea_runtime.tool_call_records`), durable node-event replay projection (`execution_replay_events` + `execution_replay_state`), SSE execution event streaming (`GET .../executions/{executionID}/events`) with 2-second revocation bounding, MCP external toolkit catalogue assembly (`tools/list`), and `ApplicationsRepo.List` / version tool copy / agent deletion compatibility probes.
- Deliberately **not** ported or retained:
  - Per-`partial_message` `O(K^2)` unconditional row-by-row `UPDATE`s across all existing `chat_message_trace_step` rows and `O(K^2)` per-tool-call `RecordToolCall` upserts (`agent_trace.go`).
  - Unconditional `ranked_progress` window scan + `DELETE` on every `ProjectNodeEvent` append regardless of retained event/byte counts (`node_events.go`).
  - Per-wake SSE `AuthorizeExecutionEvents` reauthorization (5 DB queries per NATS wake per active viewer) and 2-round-trip `Replay` bounds + fetch queries (`events.go`, `replay_events.go`).
  - Unbounded/sequential `toolkitDiscovery.AvailableTools` fan-out across up to 512 MCP-exposed toolkits (`mcp/catalog.go`).
  - Uncached per-request `to_regclass` / `information_schema.columns` schema probes and `SELECT v.*` lateral TOAST reads in `ApplicationsRepo.List` (`applications.go`).

## Changed paths

- `services/elitea-main/internal/infra/db/repos/agent_trace.go`: `reconcileCurrentAgentTraceRowsDiff` diffs `desired` against `existingByKey` using `currentAgentTraceRowsEqual` (field + canonical JSON byte comparison), skips unchanged rows (`0` SQL writes), batches multi-row `DELETE` (`id = ANY($2::bigint[])`), multi-row `UPDATE ... FROM unnest(...)` (verifying `RowsAffected() == len(toUpdate)`), and multi-row `INSERT ... SELECT FROM unnest(...)`; `recordAgentToolCalls` accepts only changed/inserted rows whose `ToolCallRecord` fields changed (`currentAgentToolCallRecordEqual`) and calls `RecordToolCalls`.
- `services/elitea-main/internal/infra/db/repos/tool_call_records.go`: adds `RecordToolCalls(ctx, exec, records)` validating every record, deduplicating `(project_id, source, source_ref)` conflict targets, and executing a single `UNNEST` `INSERT ... ON CONFLICT DO UPDATE` statement.
- `services/elitea-main/internal/infra/db/repos/node_events.go`: adds `defaultReplayPruneInterval = 64` and `shouldPruneProgress(state, seq, eventBytes)`, routing non-threshold appends to `projectNodeEventFastSQL` (no `ranked_progress` / `DELETE`) while running `projectNodeEventWithPruneSQL` whenever `RetainedProgressEvents >= maxProgressEvents`, `RetainedProgressBytes + len > maxProgressBytes`, or `RetainedProgressEvents > 0 && seq % 64 == 0`.
- `services/elitea-main/internal/api/v2/executions/events.go`: adds `defaultSSEReauthorizeInterval = 2 * time.Second`, injectable `now` clock, and `lastAuthCheck` time-gating inside `EventHandler.Stream` so `reauthorize()` executes on the first post-wake check and at most once per 2-second window during rapid NATS bursts while preserving immediate fail-closed revocation on full-batch boundaries and as soon as `>= 2s` elapses.
- `services/elitea-main/internal/infra/db/repos/replay_events.go`: combines `Replay` bounds/cursor validation (`matching_execution`, `replay_bounds`, `validated`) and row fetch (`replay_rows`) into a single SQL `Query` via `LEFT JOIN replay_rows ON TRUE`, preserving `execution.replay_reset`, unprojected terminal visibility barrier, and SHA-256 digest checks.
- `services/elitea-main/internal/api/v2/mcp/catalog.go`: extracts `assembleToolkitTools` with `errgroup.WithContext` and `group.SetLimit(externalCatalogDiscoveryConcurrency)` (`8`), writing per-instance results into disjoint `perInstance[index]` slots for deterministic `id`-ordered output, enforcing `maxExternalSchemaBytes` (`4 MiB`) and `maxExternalCatalogTools` (`4096`), and failing closed with sibling cancellation on error.
- `services/elitea-main/internal/infra/db/repos/applications.go`: adds `atomic.Bool` caches (`marketplaceListingsReady`, `lifecycleRegistryReady`) and per-schema `sync.Map` caches (`entityToolIDReady`, `memoryOrphansReady`) caching positive `true` schema probes only (failing closed on DB error without caching), and narrows `ApplicationsRepo.List` lateral join projection from `SELECT v.*` to `SELECT v.meta, v.agent_type, v.author_id`.
- Regression tests & benchmarks:
  - `services/elitea-main/internal/infra/db/repos/agent_trace_perf_test.go`
  - `services/elitea-main/internal/infra/db/repos/node_events_test.go`
  - `services/elitea-main/internal/infra/db/repos/replay_events_test.go`
  - `services/elitea-main/internal/infra/db/repos/applications_probe_cache_test.go`
  - `services/elitea-main/internal/api/v2/executions/events_test.go`
  - `services/elitea-main/internal/api/v2/mcp/catalog_concurrency_test.go`

## Tests, benchmarks, vet, and dependency advisories

- **Targeted `-race` test run (`go test -race -count=1 ./internal/api/v2/executions/... ./internal/api/v2/mcp/... ./internal/infra/db/repos/...`):**
  - `internal/api/v2/executions`: `42` top-level passed (`78` incl. subtests), `0` skipped, `0` failed (`2.253s`).
  - `internal/api/v2/mcp`: `193` top-level passed (`378` incl. subtests), `73` top-level PG integration tests skipped (`77` incl. subtests; require `ELITEA_TEST_DATABASE_URL`), `0` failed (`13.339s`).
  - `internal/infra/db/repos`: `566` top-level passed (`1233` incl. subtests), `1207` top-level PG integration tests skipped (`1282` incl. subtests; require `ELITEA_TEST_DATABASE_URL`), `0` failed.
- **Full module `-race` sweep (`go test -race -count=1 ./...` prior to adding 3 microbenchmarks):**
  - `356` packages `ok`, `43` `[no test files]`; `1` pre-existing environment failure in untouched `internal/api/v2/eliteacore` (`TestBlueprintsImportRoundTrip`: `blueprints_roundtrip_postgres_integration_test.go:79: the blueprints hold 0 agents` when `ELITEA_TEST_DATABASE_URL` is unset).
- **Benchmarks (`go test -run '^$' -bench ... -benchmem -count=3` on Apple M4 Max, `darwin/arm64`):**
  - `BenchmarkReconcileCurrentAgentTraceRowsDiff60Unchanged-16`: `481277` / `479911` / `398525 ns/op`, `~134983 B/op`, `2233 allocs/op` (`0` SQL writes across 60 unchanged trace rows vs `60` `UPDATE` + `60` `RecordToolCall` statements before).
  - `BenchmarkApplicationsRepoCachedSchemaProbes-16`: `15.57` / `8.677` / `10.60 ns/op`, `0 B/op`, `0 allocs/op` (`0` DB round trips after positive cache warm-up vs `2` SQL probes per `List` call before).
  - `BenchmarkAssembleToolkitTools32Bounded8-16`: `244631` / `245500` / `282240 ns/op`, `~114974 B/op`, `1076 allocs/op` (`32` toolkits across bounded `8`-worker `errgroup`).
- **`go vet ./...`:** PASS (`0` diagnostics).
- **`govulncheck ./...`:** PASS (exit `0`; `0` vulnerabilities affecting service code, `0` in imported packages, `1` pre-existing uncalled vulnerability in required modules; `go.mod`/`go.sum` untouched).
- **Secret scan (`git diff` + new test files):** `0` secrets/tokens/credentials found.

## Performance / Durability / Resilience / Security

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Performance | `reconcileCurrentAgentTraceRowsDiff` (`agent_trace.go:1404`) + `RecordToolCalls` (`tool_call_records.go:169`) + `shouldPruneProgress` (`node_events.go:539`) + `Replay` single CTE (`replay_events.go:34`) + 2s SSE reauth gate (`events.go:321`) + bounded `errgroup` `8` (`mcp/catalog.go:487`) + `atomic.Bool`/`sync.Map` probes & narrow lateral projection (`applications.go:41-102,272`) | `TestReconcileCurrentAgentTraceRowsDiffSkipsUnchangedAndBatches`, `TestRecordAgentToolCallsOnlyWritesChangedAndBatches`, `TestNodeEventsRepositoryPrunesOnlyAtThresholdOrCap`, `TestReplayEventsRepositoryBoundsStaleReconnectStorm`, `TestEventHandlerTimeGatesReauthorizeDuringRapidBurstWithinTwoSeconds`, `TestAssembleToolkitToolsBoundsConcurrencyAtEightAndPreservesOrder`, `TestApplicationsRepoCachesSchemaProbesOnlyAfterPositiveResult` | `60` unchanged trace rows: `0` writes (vs `120`); `10` new tool calls: `2` `UNNEST` statements (vs `20`); non-threshold `ProjectNodeEvent`: `0` prune `DELETE`s (`63/64` skipped); `Replay`: `1` SQL query/call (`50%` reduction, `128` vs `256`); rapid `<2s` burst of `19` wakes: `1` `reauthorize()` (vs `19`); MCP discovery: `1 < maxInFlight <= 8` in deterministic order; cached `ApplicationsRepo` probes: `0` DB queries (`~10 ns/op`, `0 B/op`) |
| Durability | Transactional `RowsAffected` check on batched `UPDATE`/`INSERT` (`agent_trace.go:1671,1796`); `RecordToolCalls` `LEAST(started_at)`/`COALESCE(finished_at)` (`tool_call_records.go:258`); bounded replay retention triggers on cap (`node_events.go:544-550`); `Replay` terminal visibility barrier + SHA-256 digest check (`replay_events.go:88-184`) | `TestReconcileCurrentAgentTraceRowsDiffSkipsUnchangedAndBatches`, `TestRecordToolCallsDeduplicatesAndValidatesBatch`, `TestNodeEventsRepositoryPrunesOnlyAtThresholdOrCap`, `TestReplayEventsRepositoryHidesAgentTerminalUntilProjectionCommits`, `TestReplayEventsRepositoryRejectsTamperedDurableData` | Unprojected terminals remain blocked; tampered digests fail closed with `ErrInvalidEventStream`; count/byte caps still invoke `ranked_progress` + `deleted_progress` |
| Resilience | Bounded `SetLimit(8)` + `maxExternalSchemaBytes` (`4 MiB`) + `maxExternalCatalogTools` (`4096`) + `errgroup.WithContext` sibling cancel (`mcp/catalog.go:486-546`); `RecordToolCalls` conflict deduplication (`tool_call_records.go:177-190`) | `TestAssembleToolkitToolsFailsClosedAndCancelsSiblings`, `TestAssembleToolkitToolsEnforcesToolLimitDeterministically`, `TestRecordToolCallsDeduplicatesAndValidatesBatch` | Sibling discovery cancels on first failure; `4097`th tool fails with `errExternalCatalogLimit`; invalid `ToolCallRecord` fails before SQL execution |
| Security | SSE `reauthorize()` still fires on initial request, full-batch boundaries, first wake, and immediately when `>= 2s` elapses (`events.go:299-327`), terminating revoked streams before `Replay()` or heartbeat; `ApplicationsRepo` caches positive `true` schema presence only and fails closed on probe error (`applications.go:41-102`) | `TestEventHandlerRevokesStreamImmediatelyAfterTwoSecondWindowExpires`, `TestEventHandlerAuthorizesBeforeDurableLookup`, `TestEventHandlerRejectsPrincipalWithoutServerAuthenticationProvenance`, `TestApplicationsRepoCachesSchemaProbesOnlyAfterPositiveResult` | Revoked membership at `t=1.5s` closes SSE stream immediately at `t=2.1s` (`>= 2s`) with `0` post-revocation replays/heartbeats; probe errors never cache and fail closed |

### `security.md` category check

- **Trust boundaries & identity:** Checked — no changes to auth parsing or header stripping; `events.go` preserves `sseOwningPrincipalID` provenance check before `authorizeInitial`.
- **Authorization (object level):** Checked — `EventHandler.Stream` preserves initial authz, full-batch authz, and 2s-bounded revocation (`TestEventHandlerRevokesStreamImmediatelyAfterTwoSecondWindowExpires`); `mcp/catalog.go` passes authenticated `schema` and `access.actorID` identically into `toolkitInstanceSchemas`.
- **Input, parsing & amplification:** Checked — `assembleToolkitTools` enforces `maxExternalSchemaBytes` (`4 MiB`), `maxExternalCatalogTools` (`4096`), and `<= 512` instances.
- **Injection & construction:** Checked — all new SQL uses parameterized `$n` / typed `unnest($n::type[])` arrays; schema identifiers continue through validated `currentProjectSchema` / `tenantSchema` / `projectSchema`.
- **Egress & SSRF / Secrets / Supply chain:** Checked — no outbound HTTP or dependency changes; `govulncheck ./...` clean (`0` affected); secret scan clean.
- **Cross-layer differentials, delegation, TOCTOU/replay, sandbox, AuthN/RCE:** Checked — `Replay` keeps server-side `output_inbox` terminal visibility barrier and digest verification; `RecordToolCalls` deduplicates conflict keys inside the caller's transaction; `ApplicationsRepo` caches only monotonic positive table/column existence and never caches negative results or authorization state.

## Recovery guarantees (§2)

| Component × Phase | Guarantee | Enforcing code | Proving test |
| --- | --- | --- | --- |
| Main × tool call / trace projection (`agent_trace`, `tool_call_records`) | `I` — Idempotent diff + batched `UNNEST` upsert inside replay TX | `agent_trace.go:1404-1490`, `tool_call_records.go:169-265` | `TestReconcileCurrentAgentTraceRowsDiffSkipsUnchangedAndBatches`, `TestRecordAgentToolCallsOnlyWritesChangedAndBatches` |
| Main × node event projection (`node_events`) | `I` — Sequence-linearized replay append with conditional bounded prune | `node_events.go:190-241,539-551` | `TestNodeEventsRepositoryProjectsThroughLiveAuthorityAndReplayLog`, `TestNodeEventsRepositoryPrunesOnlyAtThresholdOrCap` |
| Main × output delivery (`Replay`, SSE `Stream`) | `R` / `F` — Single-query durable cursor replay; fail-closed stream termination on 2s revocation | `replay_events.go:34-213`, `events.go:265-339` | `TestReplayEventsRepositoryBoundsStaleReconnectStorm`, `TestEventHandlerRevokesStreamImmediatelyAfterTwoSecondWindowExpires` |
| Main × MCP catalogue discovery (`tools/list`) | `F` — Bounded `8`-way discovery with deterministic order and typed limit/error failure | `mcp/catalog.go:471-565` | `TestAssembleToolkitToolsBoundsConcurrencyAtEightAndPreservesOrder`, `TestAssembleToolkitToolsFailsClosedAndCancelsSiblings` |
| Main × application list / version / delete (`ApplicationsRepo`) | `I` — Read-only / tx-scoped schema probes cached only on positive `true` | `applications.go:41-102,272` | `TestApplicationsRepoCachesSchemaProbesOnlyAfterPositiveResult`, `TestApplicationsRepoCachesTenantSchemaProbesPerSchema` |

## Real-browser & fixture honesty

- **Unit & component fixtures:** All new tests use in-process `scriptedExecutor` SQL doubles (`runtime_sql_test.go`), deterministic fake clock (`scriptedClock`) + `burstWaiter` (`events_test.go`), and stubbed `toolkitSchemaResolver` (`catalog_concurrency_test.go`) — no response mocks on live HTTP servers, and no live PostgreSQL (`ELITEA_TEST_DATABASE_URL` unset) or disposable Docker/browser stack was started for this standalone Go PR 2A branch.
- **Live PostgreSQL & real-browser status:** `1280` top-level `*_postgres_integration_test.go` tests across `mcp` (`73`) and `repos` (`1207`) skipped because `ELITEA_TEST_DATABASE_URL` was not configured; real-browser SSE/UI verification on a disposable real-model stack remains pending integration with the rest of the perf wave.

## Follow-ups

- Run `ELITEA_TEST_DATABASE_URL=... go test -race ./internal/infra/db/repos/... ./internal/api/v2/mcp/... ./internal/api/v2/eliteacore/...` against PostgreSQL 18 to exercise the `UNNEST` trace batches, `Replay` single-query CTE, and `node_events` prune CTEs against real PG, plus disposable real-model stack browser acceptance.
- Remaining findings from `ec2662d9.md` (`#1`, `#5`–`#9`, `#11`, and gRPC `VerifyActiveSession` stream-cache in `#2`) belong to their respective Worker/Web/Main PRs.

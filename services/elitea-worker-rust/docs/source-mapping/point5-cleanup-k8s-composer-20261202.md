# Point 5 Cleanup: K8s Standalone Gateway URL (`K8S-F1`), K8s Finalizer 409 Retry & Cleanup Sweeper (`K8S-F4`), and Pipeline `"To completion"` Composer Guard

**Branch:** `fix/p5-k8s-cleanup-and-composer` (from `origin/main` `0647686b5`)  
**Date:** 2026-12-02

---

## 1. Business Behavior Reference & Deliberate Deviations

- **`K8S-F1` (Gateway gRPC mTLS Endpoint):** Current/replatform Helm deployments serve `/llm` over the headless gRPC mTLS listener (`llmGateway.service.grpcName`, `elitea-llm-gateway-grpc:8443`, verified by `templates/llmGateway/certificates.yaml:25-32` and already configured in `values-gke.yaml:319`). `values-standalone.yaml:302` still pointed at `https://elitea-llm-gateway:8443` (observed during `p5k8s` `k8s-happy-1/2` runs in `p5k8s-evidence.json:2454-2457`). Updated `values-standalone.yaml:302` to `https://elitea-llm-gateway-grpc:8443` and added a rendered ConfigMap assertion in `deploy/helm/tests/render-capabilities.sh:172`.
- **`K8S-F4` (Terminal Pod Finalizer Retention & Cleanup Retry):** Current-platform `arbiter` / `pylon_indexer` jobs do not provide durable finalizer-fenced Kubernetes Pod cleanup or crash-safe reconciliation; completed/orphaned containers were simply left behind or dropped. In the replatform supervisor:
  1. `KubernetesClient` retains Pods with `sandbox.elitea.ai/receipt` until the receipt is durably persisted in `elitea_runtime.sandbox_jobs`, then deletes the Pod and patches out the finalizer with UID + `resourceVersion` preconditions (`client.rs:344-405`). Previously, a single `409 Conflict` (observed during `K8S-NODE-DRAIN` in `p5k8s-evidence.json:2471`) failed `cleanup()` immediately, and `DockerSupervisor::terminal` logged `"Sandbox receipt is durable; stopped runtime cleanup needs retry"` without retrying.
  2. Added bounded `409 Conflict` re-observe + retry (`CONFLICT_ATTEMPTS = 5`) on both `request_stop` and `cleanup` finalizer removal (preserving `other.example/*` finalizers, failing closed on replacement UID, and skipping redundant `DELETE` if `deletionTimestamp` is already set).
  3. Added a bounded stopped-runtime cleanup retry sweeper (`DockerSupervisor::reconcile_stopped_runtime_cleanup_tick` in `recover_cancellations`, backed by `PendingRuntimeCleanups` in-memory exponential-backoff queue + `JobLedger::confirm_runtime_cleanup` / `pending_runtime_cleanup` using the existing `runtime_cleanup_confirmed_at` column from migration `0011` — zero new SQL migrations).
- **Composer `"To completion"` (`RunToCompletionControl`) for Pipelines:** In `EliteaUI` / Cloud Chat (ADR-0045), `"To completion"` starts an unattended run chain (`run_brief` / `goal_check` / automatic step & output-limit continuations) intended for interactive **agents**, not deterministic **pipelines**. Previously, `ChatBox.tsx:109` passed `offered = !editorTest` unconditionally, so pipeline conversations rendered `"To completion"` ON by default, reset it to pressed on reload, and sent `unattended` grants on submit. Now `isPipelineParticipant` checks both target participant and fetched `versionDetails` for `pipeline` / `state_graph`, hiding `<RunToCompletionControl>` (`offered = !editorTest && !isPipelineTarget`) and stripping `unattended` in `useChatBoxSend.ts:203` (including `@Pipeline` / `#Pipeline` addressed messages).

**Deliberately NOT ported / deferred:**
- Legacy "best-effort ignore failure / force-delete running pod" behavior is **not** ported: `confirmed_terminated` and original UID checks remain mandatory before any deletion or finalizer patch.
- Cross-reload persistence of off-toggles for non-pipeline **agents** in `useChatBoxUnattended.ts:42` (`kept` in-memory `Map`) is unchanged and out of scope.

---

## 2. Changed Paths

| Component | Path | Purpose |
|---|---|---|
| Helm | [`deploy/helm/elitea/values-standalone.yaml`](../../../../deploy/helm/elitea/values-standalone.yaml#L302) | Fix `LLM_GATEWAY_URL` to `https://elitea-llm-gateway-grpc:8443` (`K8S-F1`) |
| Helm Tests | [`deploy/helm/tests/render-capabilities.sh`](../../../../deploy/helm/tests/render-capabilities.sh#L166-L173) | Assert `LLM_GATEWAY_URL` renders `https://elitea-llm-gateway-grpc:8443` |
| Rust Supervisor | [`services/elitea-worker-rust/src/sandbox/kubernetes/client.rs`](../../src/sandbox/kubernetes/client.rs) | Bounded `409 Conflict` retry on `request_stop` and `cleanup` finalizer removal + 3 unit tests (`K8S-F4`) |
| Rust Supervisor | [`services/elitea-worker-rust/src/sandbox/docker_supervisor.rs`](../../src/sandbox/docker_supervisor.rs) | Wire `PendingRuntimeCleanups` into `terminal()` and `recover_cancellations()` (`K8S-F4`) |
| Rust Supervisor | [`services/elitea-worker-rust/src/sandbox/docker_runtime_cleanup.rs`](../../src/sandbox/docker_runtime_cleanup.rs) | Bounded cleanup retry queue, exponential backoff, DB recovery sweep, and 2 unit tests (`K8S-F4`) |
| Rust Supervisor | [`services/elitea-worker-rust/src/sandbox/ledger.rs`](../../src/sandbox/ledger.rs) | Derive `Hash` on `JobScope` and declare `ledger_runtime_cleanup` submodule |
| Rust Supervisor | [`services/elitea-worker-rust/src/sandbox/ledger_runtime_cleanup.rs`](../../src/sandbox/ledger_runtime_cleanup.rs) | `confirm_runtime_cleanup` and `pending_runtime_cleanup` using `runtime_cleanup_confirmed_at` |
| Web UI | [`apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxUnattended.ts`](../../../../apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxUnattended.ts) | Add `isPipelineParticipant` helper (`pipeline` / `state_graph`) |
| Web UI | [`apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxParticipant.ts`](../../../../apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxParticipant.ts) | Compute and expose `isPipelineTarget` from resolved target and `versionDetails` |
| Web UI | [`apps/elitea-web/src/widgets/chat-box/ui/ChatBox.tsx`](../../../../apps/elitea-web/src/widgets/chat-box/ui/ChatBox.tsx#L104-L110) | Pass `offered = !editorTest && !isPipelineTarget` to `useChatBoxUnattended` |
| Web UI | [`apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxSend.ts`](../../../../apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxSend.ts#L203) | Omit `unattended` grant whenever `isPipelineParticipant(sendTarget.participant)` |
| Web Tests | [`apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxUnattended.test.ts`](../../../../apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxUnattended.test.ts) | Unit tests for `isPipelineParticipant` (`pipeline`, `state_graph`, agents, models) |
| Web Tests | [`apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxSend.unattended.test.tsx`](../../../../apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxSend.unattended.test.tsx) | Hook tests for agent vs pipeline target and `@`/`#`-addressed pipeline turns |
| Web Tests | [`apps/elitea-web/src/widgets/chat-box/ui/ChatBox.unattendedPipeline.test.tsx`](../../../../apps/elitea-web/src/widgets/chat-box/ui/ChatBox.unattendedPipeline.test.tsx) | Widget integration test across mount/unmount reload for pipeline vs agent |
| Docs | [`services/elitea-worker-rust/docs/source-mapping/point5-cleanup-k8s-composer-20261202.md`](point5-cleanup-k8s-composer-20261202.md) | This delivery-gate document |
| Docs | [`services/elitea-worker-rust/docs/source-mapping/README.md`](README.md) | Ledger index entry |

---

## 3. Verification, Test Counts & Dependency Advisories

| Check | Command | Result |
|---|---|---|
| Helm dependencies + render capabilities | `PATH="/opt/homebrew/bin:$PATH" bash deploy/helm/tests/render-capabilities.sh` | **Passed** (`render-capabilities: all checks passed`, asserts `LLM_GATEWAY_URL="https://elitea-llm-gateway-grpc:8443"`) |
| Helm LLM path render checks | `PATH="/opt/homebrew/bin:$PATH" bash deploy/helm/tests/render-llm-path.sh` | **Passed** (`render-llm-path: all checks passed`) |
| Rust `sandbox::` tests (default features) | `cargo test --offline --locked -p elitea-worker-rust sandbox` | **Passed**: 98 passed, 0 failed, 1 ignored (`postgres_checkpointer_tests::sandbox_dispatch_journal_preserves_exact_pending_identity`, requires `ELITEA_TEST_DATABASE_URL`) |
| Rust `sandbox::` tests (`sandbox-supervisor` feature) | `cargo test --offline --locked -p elitea-worker-rust --features sandbox-supervisor --lib sandbox::` | **Passed**: 312 passed, 0 failed, 64 ignored (Docker/K8s-cluster/PG-env gated tests) |
| Rust Clippy (`sandbox-supervisor` + default) | `cargo clippy --offline --locked -p elitea-worker-rust --features sandbox-supervisor --lib --tests -- -D warnings` and `cargo clippy --offline --locked -p elitea-worker-rust --lib --tests -- -D warnings` | **Passed**: 0 errors, 0 warnings |
| Rust dependency advisories | `cargo deny --offline --all-features check advisories` | **Passed**: `advisories ok` (0 new findings; pre-existing ignored entries in `deny.toml` unchanged) |
| Web typecheck | `npm run typecheck` (`tsc --noEmit`) | **Passed**: 0 errors |
| Web oxlint (targeted & full repo) | `npm run lint -- --deny-warnings` (`oxlint -c .oxlintrc.json --deny-warnings`) | **Passed**: 0 warnings, 0 errors across 7,020 files |
| Web Vitest (targeted chat-box suite) | `npx vitest run --config vitest.config.ts --project node src/widgets/chat-box/ui/hooks/useChatBoxUnattended.test.ts src/widgets/chat-box/ui/hooks/useChatBoxSend.test.ts src/widgets/chat-box/ui/hooks/useChatBoxSend.grantsOff.test.tsx src/widgets/chat-box/ui/hooks/useChatBoxSend.unattended.test.tsx src/widgets/chat-box/ui/ChatBox.stickyTarget.test.tsx src/widgets/chat-box/ui/ChatBox.unattendedPipeline.test.tsx` | **Passed**: 6 test files passed, **49 tests passed (49)**, 0 failed, 0 skipped |
| Web dependency advisories | `npm audit --omit=dev` | **3 pre-existing high** in transitive `ws` (`GHSA-37g9-w4hg-h9qr` via `engine.io-client` -> `socket.io-client`); 0 new dependencies or findings added |

---

## 4. Enforcement & Proof: Performance / Durability / Resilience / Security

| Property | Mechanism (`path:line`) | Proving Test | Measured Result |
|---|---|---|---|
| **Performance** | `PendingRuntimeCleanups` caps in-memory entries at `MAX_PENDING_RUNTIME_CLEANUPS = 1024`, drains `RUNTIME_CLEANUP_BATCH = 32` per sweep, and runs DB backlog discovery every `RUNTIME_CLEANUP_DB_SWEEP_TICKS = 15` (30s) (`docker_runtime_cleanup.rs:10-12,170-182`); `ledger_runtime_cleanup.rs:5-6,62-75` bounds `LIMIT <= 32` and `excluded_job_keys <= 256` | `pending_cleanups_queue_dedups_bounds_capacity_and_applies_backoff`, `sweeper_retries_pending_stopped_runtime_cleanup_and_clears_once_deleted` (`docker_runtime_cleanup.rs:367-452`) | Memory bounded at 1024 entries; per-tick DB sweep skipped when idle between 30s ticks; backoff skips unready entries |
| **Durability** | Terminal receipt (`JobLedger::finish` / `finish_with_detail`) is persisted before `terminal()` runs cleanup (`docker_supervisor.rs:764-800`); initial cleanup failure records scope in `PendingRuntimeCleanups` and leaves `runtime_cleanup_confirmed_at IS NULL`, while success writes `confirm_runtime_cleanup` (`ledger_runtime_cleanup.rs:13-47`). Restart recovery queries `pending_runtime_cleanup` (`ledger_runtime_cleanup.rs:54-103`) | `sweeper_retries_pending_stopped_runtime_cleanup_and_clears_once_deleted` (`docker_runtime_cleanup.rs:412-452`) | Initial cleanup failure does not discard terminal receipt; retry succeeds and clears entry; `confirm_runtime_cleanup` degrades cleanly on pre-0011 test schemas (`MissingColumn`) |
| **Resilience** | Bounded `CONFLICT_ATTEMPTS = 5` retry on `409 Conflict` in `request_stop` (`client.rs:185-213`) and `cleanup` (`client.rs:360-405`); skips `DELETE` when `deletion_timestamp` is set (`client.rs:353`); exponential backoff `2s..60s` (`retry_backoff`, `docker_runtime_cleanup.rs:144-149`); `stop_capacity.try_acquire()` prevents stop/cleanup storms from starving execution (`docker_runtime_cleanup.rs:198`); `isPipelineParticipant` guards both UI offer (`ChatBox.tsx:109`) and send payload (`useChatBoxSend.ts:203`) | `cleanup_retries_finalizer_patch_on_409_conflict_with_fresh_resource_version`, `cleanup_stops_after_bounded_409_conflicts_and_rejects_replacement_uid`, `cleanup_retries_delete_on_409_and_skips_delete_when_deletion_timestamp_is_set` (`client.rs:868-1086`); `ChatBox.unattendedPipeline.test.tsx:125-162` | 3-attempt `409` patch retry succeeds with fresh `resourceVersion`; 5-attempt cap returns `ControlError::Api`; pipeline UI hides `"To completion"` and omits `unattended` before and after reload |
| **Security** | `cleanup` and `request_stop` re-verify `observe(identity, Some(uid))` + `confirmed_terminated` on every `409` retry (`client.rs:189,361-367`), preserving non-Elitea finalizers (`client.rs:376-379`) and failing closed on UID mismatch (`ControlError::Identity`); `pending_runtime_cleanup` parameterizes `owner_id`, `excluded`, and `limit` (`ledger_runtime_cleanup.rs:63-79`) | `cleanup_stops_after_bounded_409_conflicts_and_rejects_replacement_uid` (`client.rs:975-1014`), `cleanup_preserves_other_finalizers_and_requires_terminal_state` (`client.rs:799-846`) | Replacement Pod UID during `409` retry is rejected on attempt 1 with `ControlError::Identity` before any second `PATCH`; other finalizers remain untouched |

---

## 5. `§2` Recovery-Guarantee Rows

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Test / Evidence |
|---|---|---|---|
| **Sandbox supervisor × Code preparation / execution cleanup (`409 Conflict` during Pod drain)** | **I — Idempotent retry** | `services/elitea-worker-rust/src/sandbox/kubernetes/client.rs:185-213,344-405` | `cleanup_retries_finalizer_patch_on_409_conflict_with_fresh_resource_version`, `cleanup_retries_delete_on_409_and_skips_delete_when_deletion_timestamp_is_set` |
| **Sandbox supervisor × Stopped runtime cleanup after initial deletion failure** | **R — Resume** | `services/elitea-worker-rust/src/sandbox/docker_supervisor.rs:413-430,764-800`, `docker_runtime_cleanup.rs:170-296`, `ledger_runtime_cleanup.rs:13-103` | `pending_cleanups_queue_dedups_bounds_capacity_and_applies_backoff`, `sweeper_retries_pending_stopped_runtime_cleanup_and_clears_once_deleted` (in-memory); DB sweep across supervisor restart backed by `pending_runtime_cleanup` (unit-compiled, live PG sweep marked follow-up) |
| **Sandbox supervisor × Code Pod replacement during cleanup retry** | **F — Typed failure** | `services/elitea-worker-rust/src/sandbox/kubernetes/client.rs:361-367` | `cleanup_stops_after_bounded_409_conflicts_and_rejects_replacement_uid` (fails closed with `ControlError::Identity`) |
| **Web/browser × Admission (pipeline vs agent `"To completion"` toggle)** | **I — Idempotent retry** | `apps/elitea-web/src/widgets/chat-box/ui/hooks/useChatBoxUnattended.ts:59-93`, `ChatBox.tsx:109`, `useChatBoxSend.ts:203` | `ChatBox.unattendedPipeline.test.tsx`, `useChatBoxSend.unattended.test.tsx`, `useChatBoxUnattended.test.ts` (widget test with unmount/remount reload) |

---

## 6. Security Checks (`rules/security.md` & `§3a`)

- **Trust boundaries & identity / Forged identity:** Not touched; `useChatBoxSend` reads target participant metadata from conversation state (`targetForAddressed`), and `KubernetesClient` validates exact Pod `namespace`, `name`, annotations, and `uid` on every retry (`client.rs:81-94,361`).
- **Authorization (object level):** Not touched; no new routes or RPCs added. `pending_runtime_cleanup` scopes strictly to `owner_id = $1`.
- **Input, parsing, amplification:** `PendingRuntimeCleanups` bounded (`1024`), `pending_runtime_cleanup` bounded (`limit <= 32`, `excluded <= 256`), `CONFLICT_ATTEMPTS = 5`.
- **Injection & SQL:** `ledger_runtime_cleanup.rs` uses `sqlx` parameterized bindings (`$1`..`$5`) only.
- **Egress / SSRF / Secrets / Cross-layer / Sandbox escape:** No new egress paths; `LLM_GATEWAY_URL` targets the existing mTLS headless Service `elitea-llm-gateway-grpc:8443`; `tracing` logs only `job = ?identity` and error display without secrets, payloads, or SQL.
- **Supply chain:** Zero new Cargo or npm dependencies; `cargo deny --offline --all-features check advisories` passed; `npm audit --omit=dev` showed only 3 pre-existing transitive `ws` advisories.

---

## 7. Real-Browser & Fixture Honesty

- **No live Kubernetes cluster (`kind` / `p5k8s`) or live browser session was launched in this PR.**
  - `K8S-F1` was verified via `helm template` in `render-capabilities.sh` and `render-llm-path.sh` against shipped templates (`build-deps.sh` fetched pinned chart archives into gitignored `deploy/helm/elitea/charts/`).
  - `K8S-F4` was verified via `tower::service_fn` fake Kubernetes API responses in `kubernetes/client.rs` and `FlakyCleanupRuntime` + lazy `PgPool` in `docker_runtime_cleanup.rs` (`64` Docker/K8s-live/Postgres-gated tests in `sandbox::` remained `ignored`).
  - `"To completion"` composer behavior was verified via Vitest (`jsdom` + MSW + `TestEventSource` + `ChatBox` unmount/remount simulating page reload), not a live Playwright browser against deployed `elitea-main`.

---

## 8. Follow-Ups

1. Re-run `K8S-HAPPY` and `K8S-NODE-DRAIN` on a disposable `kind` cluster (`p5k8s`) with images built from this branch to verify live `K8S-F1` default gateway routing and `K8S-F4` drain cleanup with zero stranded Pods.
2. Run the Postgres-backed supervisor tests with `ELITEA_TEST_DATABASE_URL` set (and add a dedicated `ELITEA_TEST_DATABASE_URL` test exercising cross-restart `reconcile_db_runtime_cleanup()` against `0011_rust_compiled_snapshots.sql`).
3. Verify `"To completion"` absence on a pipeline chat in a real browser (`playwright` / manual reload) on the next disposable rehearsal stack.

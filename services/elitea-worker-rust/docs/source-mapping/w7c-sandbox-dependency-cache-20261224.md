# Source Mapping: Content-Addressed Cross-Script Dependency Cache (`Wave 7C`, 2026-12-24)

## 1. Business Behaviour & Deliberate Differences
- Adds a project-scoped, content-addressed sandbox dependency bundle cache so distinct scripts sharing identical dependencies and security/runtime profiles reuse already-published dependency bundles instead of re-running preparation containers.
- **Cross-script coverage (zero breaking `PreparedJob` / `NativeRecord` v2 wire changes):**
  - **Python** (`cpython-3.12-skill-wheels` and `pyodide-0.29.0`) across Pipeline `Code` nodes, `run_code`, and `run_skill_script`: full cross-script and cross-timeout caching.
  - **Rust** (`cargo`): full cross-script caching (because `NativeRecord` v2 hashes `dependencies_toml`, not script source).
  - **JS/TS** (`deno`): same-script / repeated-node / fan-out caching today; cross-script JS/TS caching follows in Wave 7D alongside the Node.js 26 native bundle migration.
- **Deliberately not ported from legacy runtime:** no global cross-project cache sharing, no caller-supplied tenant/project/metadata writes, and no skipping allowlist/platform verification on cache hits.

## 2. Changed Paths
- **Protobuf contract & generated bindings**
  - `libs/proto/elitea/runtime/v1/content.proto` (`LookupSandboxDependencyCache`, `RecordSandboxDependencyCache`)
  - `libs/proto/gen/go/elitea/runtime/v1/content.pb.go`, `content_grpc.pb.go`
  - `libs/proto/gen/python/elitea/runtime/v1/content_pb2.py`, `content_pb2.pyi`
- **Go Main & SQL (`services/elitea-main/`)**
  - `migrations/shared/0418_sandbox_dependency_cache.sql`
  - `migrations/id_columns.json`
  - `internal/infra/db/migrate/manifest_test.go` (shared head `417 -> 418`)
  - `internal/infra/db/repos/sandbox_dependency_cache.go` (+ `_test.go`, `_postgres_integration_test.go`)
  - `internal/infra/storage/sandbox_bundle.go` (`DeleteBundle`)
  - `internal/infra/storage/sandbox_dependency_cache_content.go` (+ `_test.go`)
  - `internal/infra/storage/content_server.go` (`WithSandboxDependencyCache`)
  - `internal/infra/storage/content_refusal_signal_test.go`
  - `internal/runtimecomposition/composition.go` (wiring + `executionReplayRetentionJanitor` sweep)
- **Rust Worker & Supervisor (`services/elitea-worker-rust/`)**
  - `src/sandbox/dependency_cache.rs` (domain-separated cache key, strict Python scanner, PEP 508 allowlist validator, unique-key lock platform parser)
  - `src/sandbox/mod.rs`, `src/sandbox/dependency_bundle.rs`, `src/sandbox/preparation.rs`
  - `src/transport/sandbox_dependency_cache.rs`, `src/transport/input_content.rs`, `src/transport/content_fake.rs`
  - `src/config.rs` (optional `native_platform` on `cpython` Python preparation)
  - `src/sandbox/process.rs`, `src/sandbox/docker_supervisor.rs` (optional `native_platform` on Python-only supervisors with `native_workspace_bytes: None`)
  - `src/sandbox/docker_preparation.rs`, `src/sandbox/docker_preparation_tests.rs`, `src/sandbox/docker_hydration.rs`, `src/sandbox/kubernetes/runtime.rs`
  - `src/agents/graph/code_preparation.rs`, `src/agents/graph/code_remote.rs`

## 3. Properties Table

| Property | Mechanism (`path:line`) | Proving Test | Result |
| --- | --- | --- | --- |
| Performance | Partial GC indexes `sandbox_dependency_cache_expiry` (`WHERE state = 'ready'`) and `sandbox_dependency_cache_gc_ready` (`WHERE state = 'evicting'`) in `migrations/shared/0418_sandbox_dependency_cache.sql:46-52`; 5m throttled `last_hit_at` touch, starvation-free `ORDER BY MIN(gc_after) ASC`, and set-based `unnest` LRU eviction in `repos/sandbox_dependency_cache.go:487-670, 739-747`; 5s RPC timeout in `transport/sandbox_dependency_cache.rs` | `TestSandboxDependencyCachePostgresAuthzIsolationAndQuota` (PG-gated); unit suites | Pass (unit/race); PG execution pending CI |
| Durability | First-writer-wins `Record` (`repos/sandbox_dependency_cache.go:487-527`) prevents overwriting `R1 -> R2`; `DeleteBundle` (`storage/sandbox_bundle.go:417-464`) deletes file blobs before `metaRef` so partial failures retry idempotently without orphaned blobs; GC refuses deleting referenced roots and fences cleanup on `(eviction_owner, eviction_epoch)` | `TestDeleteBundleOrderAndErrors`, `TestSweepSandboxDependencyCacheSkipsCompleteOnDeleteError`, `TestSandboxDependencyCachePostgresAuthzIsolationAndQuota` | Pass (`storage` `-race`); PG execution pending CI |
| Resilience | Aligned `142737408` byte cap (`136 MiB + 128 KiB`) across SQL CHECK, repo, and storage; per-project quota (`256` entries, `2 GiB`), 7d TTL, 15m grace window; `Unimplemented` and transient `Unavailable`/`DeadlineExceeded` fall back to fresh preparation (`code_preparation.rs`, `transport/sandbox_dependency_cache.rs`); best-effort `Record` never fails completed preparation | `code_remote::preparation::dependency_cache_step_tests`, `TestSandboxDependencyCacheRPCUnimplementedAndValidation` | Pass |
| Security | Live-claim DB authz derives `(tenant_id, project_id)` strictly from verified mTLS peer + `execution_jobs`/`execution_claims` (`repos/sandbox_dependency_cache.go:100-238`); constant-time SHA-256 fence check; `Record` authorizes claim before opening object storage and derives metadata/size from committed bundles; outer + nested `scope` unknown protobuf fields rejected; domain-separated length-prefixed SHA-256 key (`sandbox/dependency_cache.rs`); strict Python horizontal-whitespace/CRLF/bare-CR/case-sensitive-`.py` scanner; unconditional PEP 508 check before `policy.admit`; duplicate `"platform"` JSON key rejection; K8s in-memory tar check rejects symlinks/duplicates/non-`linux` | `TestRecordSandboxDependencyCacheAuthorizesBeforeObjectRead`, `TestSandboxDepCacheLockAccessChecks`, `python_scanner_handles_ws_crlf_bare_cr_and_case_sensitive_py_ext`, `cached_python_bundle_rejects_non_pep508_requirements_even_in_open_or_mirror_mode`, `skill_script_pods_reject_mismatched_wheels_platform_before_api_calls`, `python_preparation_supervisor_enforces_exact_native_platform` | Pass; Round 2 clean-context 4-pass security review **PASS WITH FOLLOW-UPS** |

## 4. Recovery Guarantee Matrix (§2)

| Component | Phase | Class | Enforcing Code (`path:line`) | Proving Test / Evidence |
| --- | --- | --- | --- | --- |
| Main / PostgreSQL | Cache lookup / record | **I — Idempotent retry** | `storage/sandbox_dependency_cache_content.go`, `repos/sandbox_dependency_cache.go:487-527` | `TestSandboxDependencyCacheRPCUnimplementedAndValidation`; exact-root refresh preserves `R1` |
| Worker | Code preparation (cache hit) | **I — Idempotent retry** | `agents/graph/code_preparation.rs`, `agents/graph/code_remote.rs` | `code_remote::preparation::dependency_cache_step_tests` (hit skips prepare; `Unimplemented`/transient falls back cleanly) |
| Worker | Code preparation (cache miss / record) | **C — Reconcile** | `agents/graph/code_preparation.rs`, `agents/graph/code_remote.rs` | Existing dispatch-journaled preparation/publication flow unchanged; best-effort `Record` after `Completed` |
| Main / ObjectStore | Garbage collection (`DeleteBundle`) | **I — Idempotent retry** | `storage/sandbox_bundle.go:417-464`, `repos/sandbox_dependency_cache.go:739-885` | `TestDeleteBundleOrderAndErrors` (files before metadata; retry after transient blob error clears remaining blobs + `metaRef`) |
| Sandbox supervisor | Python platform verification | **F — Typed failure** | `sandbox/docker_preparation.rs:155-165`, `sandbox/docker_hydration.rs`, `sandbox/kubernetes/runtime.rs:959-977` | `python_preparation_supervisor_enforces_exact_native_platform`, `skill_script_pods_reject_mismatched_wheels_platform_before_api_calls` |

## 5. Verification Evidence
- **Proto codegen & ID checks:**
  - `./scripts/contract/generate_proto.sh` (`buf 1.71.0`, `protoc-gen-go v1.36.11`, `protoc-gen-go-grpc 1.5.1`, `grpcio-tools 1.86.1`, `protobuf 7.37.1`) — clean (unrelated doc-comment drift in `agent.pb.go` reverted).
  - `node scripts/ci/check-numeric-ids.mjs` — exit `0` (only pre-existing warning on `services/elitea-main/api/openapi/v2.yaml`).
- **Go (`services/elitea-main/`):**
  - `gofmt -w`, `go vet ./...` — PASS.
  - `go test -race -count=1 ./internal/infra/db/repos/... ./internal/infra/storage/... ./internal/runtimecomposition/... ./internal/infra/db/migrate/...` — `1490` passed, `1535` skipped (require `ELITEA_TEST_DATABASE_URL`, run in CI), `0` failed.
  - `go test -race -count=1 ./internal/infra/storage/...` re-run after removing duplicate `WarnContext` — PASS.
  - `govulncheck` not installed locally; deferred to CI.
- **Rust (`services/elitea-worker-rust/`):**
  - `cargo fmt --all -- --check` — PASS.
  - `cargo clippy --offline --lib --tests -- -D warnings` — PASS (`0` warnings in crate; `2` pre-existing warnings in vendored `sqlx-postgres`).
  - `cargo clippy --offline --lib --tests --features sandbox-supervisor -- -D warnings` — PASS (`0` warnings in crate; `2` pre-existing warnings in vendored `sqlx-postgres`).
  - `cargo test --offline --lib` targeted Wave 7C filter — `46` passed, `0` failed, `0` ignored.
  - `cargo test --offline --lib --features sandbox-supervisor` targeted Wave 7C filter — `81` passed, `0` failed, `0` ignored.
  - `cargo deny --all-features check advisories` — `advisories ok` (no Cargo manifests/lockfiles modified).
- **Live 2-script air-gapped Docker E2E proof (`WAVE_7C_CACHE_HIT_E2E_PASSED`):**
  - Built temporary image `elitea-code-runner:w7c-verify` (`sha256:c16b437ac4fade170344c300993e54dbcb4bed8e4a9641392adb7b333e8136eb`, `linux/arm64`, removed immediately after run).
  - Container 1 (Script A, `import yaml`, timeout `30s`): `prepare_skill_python.py --prepare-dir` produced `pyyaml==6.0.5`, `platform: {"abi":"gnu","arch":"arm64","os":"linux"}`, `skill-wheels.tar` (`3,143,680` bytes), bundle SHA-256 `6072655e70b47121ffdef60a60ea1f688f46b75bac9e0cec776b64f54eef4a81`, zero `source_sha256`/`preparation_sha256`.
  - Container 2 (different Script B, timeout `90s`, **0 preparer runs for Script B**, `--network=none --read-only --user 10001:10001 --cap-drop=ALL`, Script A's wheels mounted `:ro` at `/workspace/wheels`): stdout emitted strictly `{"revision":1,"result":{"script":"B","marker":"WAVE_7C_CACHE_HIT_E2E_PASSED","count":7,"ro_blocked":true}}`; stderr captured `USER_NOISE_TO_STDERR` and `FORGED_FD1_NOISE`.
  - Fixtures were synthetic inline scripts; no database or browser fixtures were created. Real-browser verification is N/A (backend/runtime contract only, zero UI changes).
- **Secret scan:** `/usr/bin/grep` across modified + untracked files clean.

## 6. Rollout Order & Follow-Ups
- **Rollout order:** Upgrade Python supervisors **before** enabling `native_platform` on Python workers (older supervisors reject rev-3 jobs with `platform: Some(...)`). Set `native_platform` on workers/supervisors and `kubernetes.io/arch` node selectors on mixed-architecture clusters to avoid cross-arch wheel cache hits.
- **Accepted bounded-grace behaviour:** A cache hit followed by GC eviction past the 15-minute grace window prior to hydration fails execution with a typed failure rather than re-preparing.
- **Intra-project trust boundary:** `RecordSandboxDependencyCache` trusts the authenticated claim-holding worker's `cache_key` within its own verified `(tenant_id, project_id)` scope (cross-project read/poisoning is strictly prevented). `author_lock` wheel SHA-256s are enforced during preparation and bound into `cache_key` because `elitea-python-bundle.json` does not carry `resolved_packages`.
- **Follow-ups:**
  1. Install `StrictProtoCodec` listener-wide on `RuntimeContentService` to also reject duplicate singular protobuf tags (unknown fields on both new RPCs are already rejected).
  2. Add Wave 7D Node.js 26 cross-script native bundle caching on top of this contract.
  3. Optionally add real-PostgreSQL `NODE_RECOVERY` and concurrent `Lookup`/`Record`/`ClaimGarbage` stress tests.

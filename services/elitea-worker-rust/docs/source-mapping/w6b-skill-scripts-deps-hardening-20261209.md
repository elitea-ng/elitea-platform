# Wave 6B — Skill Script Air-Gapped Dependency Wheels (`prepare_skill_python.py`), Untrusted Skill HITL UI & PR 7 Hardening

**Date:** 2026-12-09  
**Base (`origin/main`):** `2aa1eec59`  
**Scope:** End-to-end hardening across `services/elitea-code-runner`, `libs/proto`, `libs/rust/agent-runtime`, `libs/rust/vendor/adk-sandbox`, `services/elitea-main`, `services/elitea-worker-rust`, and `apps/elitea-web`.

---

## 1. Behavior Ported / Changed vs. Deliberately Not Changed

| Track | Gap Addressed | Implementation Summary |
| --- | --- | --- |
| **1. Zero-Execution 3-Tier Static Discovery & Binary-Wheels-Only Preparation** | Plain `scripts/*.py` skills without `requirements.txt` / `pyproject.toml` could not prepare third-party Python dependencies offline without executing untrusted setup/user code. | Created `services/elitea-code-runner/adapters/prepare_skill_python.py` & `prepare_skill_python_test.py` (copied into `Containerfile` `verification` stage with `chmod -R a+rX /opt/elitea-code`, inherited by `deno-runtime`/`default`). Never executes skill code (`ast.parse` only): Tier 1 (`requirements.txt` / `pyproject.toml`), Tier 2 (PEP 723), Tier 3 (bounded `ast.parse` <= `40,000` AST nodes/file, <= `256 KiB`/file, <= `128` requirements, subtracting `sys.stdlib_module_names`, local `scripts/` stems, `importlib.machinery.PathFinder.find_spec`, mapping all 13 `IMPORT_TO_PYPI_ALIASES`). Runs `pip install --only-binary=:all: --no-compile --target` (`<= 4096` files, `<= 256 MiB`), emits raw-UTF-8 (`ensure_ascii=False`) canonical sorted SHA-256 `bundle.json` + `dependency_bundle_sha256` matching Rust `serde_json::to_vec`, and provides `--verify`. Wired Go storage (`"cpython-3.12-skill-wheels"` in `sandbox_bundle{,_content}.go`), Rust `PreparationJob::new_skill_python` (`revision == 3`), Worker admission/hydration (`dependency_bundle.rs`, `preparation.rs`, `code_remote.rs`, `skill_script_runtime.rs`), read-only `/workspace/wheels` + `noexec` `/workspace` & `/workspace/tmp` tmpfs mounts in Docker (`adk-sandbox/src/workspace/docker_code_jobs.rs`) and Kubernetes (`kubernetes/{mod.rs, client.rs, runtime.rs}`), and fail-closed verification + `PYTHONPATH=/workspace/wheels` in `skill_script_exec.rs`. |
| **2. Untrusted Skill HITL Confirmation Card** | Worker emitted `skill_script_confirmation` metadata on `sensitive_tool` HITL pauses, but `apps/elitea-web` did not render untrusted skill provenance. | Extended `apps/elitea-web` live/reload wire schemas and HITL normalizers (`entities/{message,conversation}/lib/{wire.ts, normaliseHitlInterrupts.ts, chat.helpers.ts}`, `features/chat-messages/lib/hitlInterrupts.ts`) and added `SensitiveSkillProvenance` in `ChatHitlActions.tsx` (`SensitiveSkillProvenance.tsx`) using design tokens & i18n keys (`en.json`) to render `skill_name`, `publisher_project_id`, `script_path`, bounded `script_sha256`, and `input_artifacts` safely as text (XSS-safe). |
| **3. Frontmatter `allowed-tools` & `run_settings` Runtime Enforcement** | `SkillExecutionItemV1` did not transport or enforce frontmatter `allowed-tools` ceilings or skill `run_settings` (`ignore_project_context`, `model_name`, `temperature`, `max_tokens`, `reasoning_effort`). | Added `SkillRunSettingsV1` (`5` fields) and `SkillExecutionItemV1.{allowed_tools=21, run_settings=22}` in `libs/proto/elitea/runtime/v1/agent.proto`, regenerated Go + Python stubs (`agent.pb.go`, `agent_pb2.py`, `agent_pb2.pyi`) via `scripts/contract/generate_proto.sh`, populated & validated in Go Main (`input_bundle.go`, `project_skills.go`, `skills.go`, `repos/project_skills.go`), and enforced in Rust (`instruction_authority.rs`, `tool_envelope.rs`, `agents/{protocol.rs, assembly.rs, ordinary.rs}`): `allowed_tools` is a strictly monotonic narrowing filter (`narrow_toolsets_by_allowed_tools`) over already-granted tools, while `run_settings` applies ONLY from active **trusted** (`!untrusted`) skills and reconciles `model.model_provider` / `model_project_id` from admitted `subagent_policy` / `summary_model` or `openai_compatible` + `anthropic_model_name`. |
| **4. Orphan Skill Blob GC (`SweepOrphanSkillFiles`)** | `SkillsRepo.SweepOrphanSkillFiles` existed in `repos/skills_package_files.go` with no scheduled background routine calling it. | Added `DefaultSkillSweepBatchLimit = 128`, `SkillFileTenantProjects`, and error-preserving `store.Delete` ref cleanup in `skills_package_files.go`; wired bounded `main.skill_blob_gc` `routines.Loop` (`cmd/elitea-main/skill_blob_gc.go`, `main.go`) with maintenance fail-closed gate, per-project short transactions, and conflict-skipping (`http.StatusConflict`). |
| **5. Durable Cross-Replica / Post-Crash `FetchSkillScriptOutputs`** | `DockerSupervisor` staged `/workspace/out` onto local disk only, failing across supervisor restarts or replica shifts. | Added `services/elitea-main/migrations/agentstate/0018_sandbox_skill_outputs.sql` (`elitea_runtime.sandbox_skill_outputs`, `manifest_test.go` head `18`), `JobLedger::{stage_skill_outputs, read_skill_outputs}` (lease-fenced write before `Phase::Completed` and full SHA-256 + manifest re-verification on read), and `DockerSupervisor` DB-lease staging before local cache staging (`reconcile_execution_skill_receipt` & `reconcile_runner_skill_receipt`) + cross-replica fallback in `read_staged_skill_outputs`. |
| **6. Configurable Docker `runsc` OCI Runtime** | `DockerCodeJobs` did not allow explicit `oci_runtime` / fail-closed `require_runsc` gating across Linux gVisor vs. local macOS Docker Desktop hosts. | Added `oci_runtime: Option<String>` and `require_runsc: bool` across `adk-sandbox/src/workspace/docker.rs` (`with_oci_runtime`, `check_oci_runtime_ready`, `validate_code_job_policy`) and `services/elitea-worker-rust/src/sandbox/process.rs`: fails closed when `require_runsc=true` without `"runsc"`, forbids `oci_runtime`/`require_runsc` on Kubernetes backend, and permits unset runtime on macOS dev hosts. |

Deliberately **not changed**: runtime `--network=none`, `env: []`, and non-root `65534:65534` execution isolation remain intact.

---

## 2. Changed & Added Paths

- **Code Runner (`services/elitea-code-runner/`):** `adapters/prepare_skill_python.py` *(added)*, `adapters/prepare_skill_python_test.py` *(added)*, `Containerfile`, `src/lifecycle.rs`, `src/skill_script_exec.rs`.
- **Proto (`libs/proto/`):** `elitea/runtime/v1/agent.proto`, `gen/go/elitea/runtime/v1/agent.pb.go`, `gen/python/elitea/runtime/v1/{agent_pb2.py, agent_pb2.pyi}` *(regenerated via `generate_proto.sh`)*.
- **Rust Runtime & Sandbox (`libs/rust/`):** `agent-runtime/src/{instruction_authority.rs, instruction_authority_untrusted_tests.rs, tool_envelope.rs, tool_envelope_tests.rs}`, `vendor/adk-sandbox/src/workspace/{docker.rs, docker_code_jobs.rs}`.
- **Go Main (`services/elitea-main/`):** `migrations/agentstate/0018_sandbox_skill_outputs.sql` *(added)*, `cmd/elitea-main/{main.go, skill_blob_gc.go, skill_blob_gc_test.go}`, `internal/infra/db/migrate/manifest_test.go`, `internal/infra/db/repos/{project_skills.go, skills_package_files.go}`, `internal/infra/storage/{sandbox_bundle.go, sandbox_bundle_content.go}`, `internal/application/agentexecution/{input_bundle.go, input_bundle_test.go, project_skills.go, skills.go, skills_test.go}`.
- **Rust Worker (`services/elitea-worker-rust/`):** `src/protocol/sandbox_authority.rs`, `src/agents/{assembly.rs, assembly_tests.rs, ordinary.rs, protocol.rs, skills_runtime_tests.rs, graph/code_remote.rs}`, `src/sandbox/{dependency_bundle.rs, docker_compiled.rs, docker_dependency_delivery.rs, docker_hydration.rs, docker_hydration_deadline_tests.rs, docker_preparation.rs, docker_preparation_tests.rs, docker_supervisor.rs, kubernetes/client.rs, kubernetes/dependency_content.rs, kubernetes/mod.rs, kubernetes/runtime.rs, ledger.rs, ledger_failure_detail_postgres_tests.rs, ledger_schema_tests.rs, preparation.rs, process.rs, request.rs, runtime.rs, service_compiled.rs, skill_script.rs, skill_script_runtime.rs}`.
- **Web UI (`apps/elitea-web/`):** `src/entities/{conversation,message}/lib/{wire.ts, chat.helpers.ts, normaliseHitlInterrupts.ts}`, `src/features/chat-messages/lib/{hitlInterrupts.ts, hitlInterrupts.test.ts}`, `src/features/chat-messages/ui/chat-hitl-actions/{ChatHitlActions.tsx, SensitiveSkillProvenance.tsx, ChatHitlActions.parity.test.tsx}`, `src/shared/i18n/en.json`.

---

## 3. Observed Checks & Counts

| Component / Gate | Command | Observed Result |
| --- | --- | --- |
| **Python Wheel Preparer** | `python3 -m unittest discover -s adapters -p "*_test.py" -v` (`services/elitea-code-runner`) | `10/10` passed (exit `0`) |
| **Code Runner Rust** | `cargo fmt --all -- --check && cargo clippy --locked --offline --all-targets -- -D warnings && cargo test --locked --offline -- --test-threads=1` | `24 + 43 + 62 + 20 = 149` passed (`2` ignored native cargo tests, exit `0`) |
| **Protobuf Contract** | `bash scripts/contract/generate_proto.sh` (idempotent) + `buf format --diff --exit-code . && buf lint . && buf build .` (`libs/proto`) | Passed (`agent.pb.go`, `agent_pb2.py`, `agent_pb2.pyi` verified, exit `0`) |
| **Rust `agent-runtime`** | `cargo fmt --all -- --check && cargo clippy --locked --offline --all-targets -- -D warnings && cargo test --locked --offline` | `1979 passed; 0 failed` (exit `0`) |
| **Rust `adk-sandbox`** | `cargo fmt --all -- --check` (`libs/rust/vendor/adk-sandbox`) + compiled/linted as path dep of `elitea-worker-rust` | Passed (exit `0`; standalone `cargo test` in `vendor/adk-sandbox` requires network crates / has no vendor `Cargo.lock`) |
| **Rust Worker Clippy** | `cargo fmt --all -- --check && cargo clippy --locked --offline --features sandbox-supervisor --lib --tests -- -D warnings` | Passed (`0` errors / `0` warnings in worker crates, exit `0`) |
| **Rust Worker Targeted Suites** | `cargo test --locked --offline --features sandbox-supervisor --lib ...` | `skills_runtime` (`5`), `skill_script` (`23`), `docker_supervisor` (`46` passed / `43` ignored live Docker/PG), `kubernetes` (`41` passed / `9` ignored live cluster), `instruction_authority` (`4`), `events_tests` (`71`), `code_remote` (`78`), `assembly_tests` (`48`), `ledger::schema_tests` (`4`), `skill_wheels_tests` (`2`), `skill_script_runtime` (`6`), `sandbox::process` (`16`) — all exit `0` |
| **Go Main Race Suite** | `go test -count=1 -race ./internal/api/v2/skills/... ./internal/application/agentexecution/... ./internal/infra/db/repos/... ./internal/infra/db/migrate/... ./internal/infra/storage/... ./internal/transport/... ./cmd/elitea-main/...` | All `26` packages passed (`ok`, exit `0`; PG-gated integration tests skipped without `ELITEA_TEST_DATABASE_URL`) |
| **Web Static Gates & Theme** | `npm run typecheck`, `npm run lint -- --deny-warnings` (`7208` files), `check-budgets.mjs` (`8170` files), `check-layer-cycle.mjs` (`6557` modules), `check-dead-code.mjs` (`8293` project / `1854` entry files), `i18n-backfill.mjs --check`, `check-testid-namespace.mjs` (`3621` ids), `theme-gate -- --base <ratchet>` (`10/10` PASS, `0` ratchet regression), `npm run build:app` | All passed (exit `0`) |
| **Web Targeted Vitest** | `npx vitest run --config vitest.config.ts --project node src/features/chat-messages/ui/chat-hitl-actions/ChatHitlActions.parity.test.tsx src/features/chat-messages/lib/hitlInterrupts.test.ts src/features/skills ... src/pages/skills` | `36/36` test files, `227/227` tests passed (exit `0`) |
| **Legacy Runtime Name Check** | `node scripts/ci/check-legacy-runtime-name.mjs` | Passed (`25770` tracked files clean, exit `0`) |

---

## 4. Performance, Durability, Resilience & Security (§1)

| Pillar | Enforced Mechanism & Evidence |
| --- | --- |
| **Performance** | Three-tier dependency discovery avoids container starts for pure-stdlib/local skills (`skill_requires_wheel_preparation`); binary-only wheels (`--only-binary=:all: --no-compile`) skip compilation; `SweepOrphanSkillFiles` bounds batches to `128` rows/tx (`<= 2048`/pass) without holding long DB transactions across tenant scans or object deletes. |
| **Durability** | `/workspace/out` skill outputs are staged into `elitea_runtime.sandbox_skill_outputs` (`0018_sandbox_skill_outputs.sql`) inside a lease-fenced PG transaction **before** committing `Phase::Completed` and reaping the container/Pod, surviving supervisor restarts and replica failover. |
| **Resilience** | `prepare_skill_python.py` bounds file sizes (`<= 256 KiB`), AST nodes (`<= 40,000`), requirement specs (`<= 128`), unpacked files (`<= 4096`), and bytes (`<= 256 MiB`) with `limit` and `limit+1` coverage; `SkillBlobGC` skips conflicted projects (`409 Conflict`) and preserves object-store delete retries on transient errors. |
| **Security (§3a / `rules/security.md`)** | Zero Python code execution during static discovery; zero `setup.py`/sdist builds during prepare; deterministic SHA-256 verification of `bundle.json`, `skill-wheels.tar`, and `/workspace/wheels` before execution (`--network=none`, `env: []`, `ro` mounts); `allowed_tools` is strictly monotonic narrowing (`narrow_toolsets_by_allowed_tools`), never widening grants; `run_settings` from `untrusted` skills is always ignored; `SensitiveSkillProvenance` renders React text nodes only (XSS-proof); `DockerCodeJobs` fails closed when `require_runsc` is enabled without `"runsc"`. |

---

## 5. Recovery Matrix (§2)

| Component × Phase | Class | Enforcing Code | Proving Test / Oracle |
| --- | --- | --- | --- |
| **Sandbox × Skill Output Staging (`FetchSkillScriptOutputs`)** | **R — Resume (cross-replica durable)** | `ledger.rs` (`stage_skill_outputs`, `read_skill_outputs`), `docker_supervisor.rs` (`reconcile_*_skill_receipt`, `read_staged_skill_outputs`), `0018_sandbox_skill_outputs.sql` | `stage_skill_outputs_rejects_bad_manifest_or_path_before_db_tx`, `postgres_skill_outputs_stage_fence_read_and_tamper_detection` (PG18 gated) |
| **Sandbox × Skill Python Wheel Preparation & Delivery** | **I — Idempotent deterministic bundle** | `prepare_skill_python.py`, `preparation.rs` (`new_skill_python`), `skill_script_runtime.rs` (`verify_skill_wheels_tar_against_lock`), `skill_script_exec.rs` (`verify_wheels_bundle_dir`) | `prepare_skill_python_test.py` (`10/10`), `skill_wheels_tar_verification_accepts_valid_and_rejects_tampered_or_symlinked`, `verifies_and_imports_wheels_and_fails_closed_on_tampering` |
| **Agent × Skill `allowed-tools` & `run_settings` Authority** | **R — Resume (immutable snapshot)** | `instruction_authority.rs`, `tool_envelope.rs` (`narrow_toolsets_by_allowed_tools`), `assembly.rs`, `ordinary.rs` | `skill_allowed_tools_strictly_narrows_and_never_widens`, `untrusted_skill_run_settings_are_ignored_while_trusted_are_honored`, `trusted_skill_run_settings_apply_while_untrusted_are_ignored` |
| **Main × Orphan Skill Blob GC (`main.skill_blob_gc`)** | **I — Idempotent bounded GC** | `skills_package_files.go` (`SweepOrphanSkillFiles`, `SkillFileTenantProjects`), `cmd/elitea-main/skill_blob_gc.go` | `TestRunSkillBlobGCPassMaintenanceAndBoundedSweeps` |

---

## 6. Honest Notes & Follow-Ups

- PG18-backed integration tests (`postgres_skill_outputs_stage_fence_read_and_tamper_detection`, Go PG integration suites) and live Docker/K8s cluster tests remain `ignored`/gated without `ELITEA_TEST_DATABASE_URL` or live runtimes.
- Real container build of `services/elitea-code-runner/Containerfile` and live stack browser verification of untrusted skill HITL approval remain for coordinator stack verification.

# Wave 6B — Skill Script Air-Gapped Dependency Wheels (`prepare_skill_python.py`), Untrusted Skill HITL UI & PR 7 Hardening

**Date:** 2026-12-09 (rebased & browser/DB evidence recorded 2026-12-13)  
**Base (`origin/main`):** `1ec96cb4933bc7e5a283ace085ccd4104c9fd641`  
**Scope:** End-to-end hardening across `services/elitea-code-runner`, `libs/proto`, `libs/rust/agent-runtime`, `libs/rust/vendor/adk-sandbox`, `services/elitea-main`, `services/elitea-worker-rust`, and `apps/elitea-web`.

---

## 1. Behavior Ported / Changed vs. Deliberately Not Changed

| Track | Gap Addressed | Implementation Summary |
| --- | --- | --- |
| **1. Zero-Execution 3-Tier Static Discovery & Binary-Wheels-Only Preparation** | Plain `scripts/*.py` skills without `requirements.txt` / `pyproject.toml` could not prepare third-party Python dependencies offline without executing untrusted setup/user code. | Created `services/elitea-code-runner/adapters/prepare_skill_python.py` & `prepare_skill_python_test.py` (copied into `Containerfile` `verification` stage with `chmod -R a+rX /opt/elitea-code`, inherited by `deno-runtime`/`default`). Never executes skill code (`ast.parse` only): Tier 1 (`requirements.txt` / `pyproject.toml`), Tier 2 (PEP 723), Tier 3 (bounded `ast.parse` <= `40,000` AST nodes/file, <= `256 KiB`/file, <= `128` requirements, subtracting `sys.stdlib_module_names`, local `scripts/` stems, `importlib.machinery.PathFinder.find_spec`, mapping all 13 `IMPORT_TO_PYPI_ALIASES`). Runs `pip install --only-binary=:all: --no-compile --target` (`<= 4096` files, `<= 256 MiB`), emits raw-UTF-8 (`ensure_ascii=False`) canonical sorted SHA-256 `bundle.json` + `dependency_bundle_sha256` matching Rust `serde_json::to_vec`, and provides `--verify`. Wired Go storage (`"cpython-3.12-skill-wheels"` in `sandbox_bundle{,_content}.go`), Rust `PreparationJob::new_skill_python` (`revision == 3`), Worker admission/hydration (`dependency_bundle.rs`, `preparation.rs`, `code_remote.rs`, `skill_script_runtime.rs`), read-only `/workspace/wheels` + `noexec` `/workspace` & `/workspace/tmp` tmpfs mounts in Docker (`adk-sandbox/src/workspace/docker_code_jobs.rs`) and Kubernetes (`kubernetes/{mod.rs, client.rs, runtime.rs}`), and fail-closed verification + `PYTHONPATH=/workspace/wheels` in `skill_script_exec.rs`. |
| **2. Untrusted Skill HITL Confirmation Card** | Worker emitted `skill_script_confirmation` metadata on `sensitive_tool` HITL pauses, but `apps/elitea-web` did not render untrusted skill provenance. | Extended `apps/elitea-web` live/reload wire schemas and HITL normalizers (`entities/{message,conversation}/lib/{wire.ts, normaliseHitlInterrupts.ts, chat.helpers.ts}`, `features/chat-messages/lib/hitlInterrupts.ts`) and added `SensitiveSkillProvenance` in `ChatHitlActions.tsx` (`SensitiveSkillProvenance.tsx`) using design tokens & i18n keys (`en.json`) to render `skill_name`, `publisher_project_id`, `script_path`, bounded `script_sha256`, and `input_artifacts` safely as text (XSS-safe). |
| **3. Frontmatter `allowed-tools` & `run_settings` Runtime Enforcement** | `SkillExecutionItemV1` did not transport or enforce frontmatter `allowed-tools` ceilings or skill `run_settings` (`ignore_project_context`, `model_name`, `temperature`, `max_tokens`, `reasoning_effort`). | Added `SkillRunSettingsV1` (`5` fields) and `SkillExecutionItemV1.{allowed_tools=21, run_settings=22}` in `libs/proto/elitea/runtime/v1/agent.proto`, regenerated Go + Python stubs (`agent.pb.go`, `agent_pb2.py`, `agent_pb2.pyi`) via `scripts/contract/generate_proto.sh`, populated & validated in Go Main (`input_bundle.go`, `project_skills.go`, `skills.go`, `repos/project_skills.go`), and enforced in Rust (`instruction_authority.rs`, `tool_envelope.rs`, `agents/{protocol.rs, assembly.rs, ordinary.rs}`): `allowed_tools` is a strictly monotonic narrowing filter (`narrow_toolsets_by_allowed_tools`) over already-granted tools, while `run_settings` applies ONLY from active **trusted** (`!untrusted`) skills and reconciles `model.model_provider` / `model_project_id` from admitted `subagent_policy` / `summary_model` or `openai_compatible` + `anthropic_model_name`. |
| **4. Orphan Skill Blob GC (`SweepOrphanSkillFiles`)** | `SkillsRepo.SweepOrphanSkillFiles` existed in `repos/skills_package_files.go` with no scheduled background routine calling it. | Added `DefaultSkillSweepBatchLimit = 128`, `SkillFileTenantProjects`, and error-preserving `store.Delete` ref cleanup in `skills_package_files.go`; wired bounded `main.skill_blob_gc` `routines.Loop` (`cmd/elitea-main/skill_blob_gc.go`, `main.go`) with maintenance fail-closed gate, per-project short transactions, and conflict-skipping (`http.StatusConflict`). |
| **5. Durable Cross-Replica / Post-Crash `FetchSkillScriptOutputs`** | `DockerSupervisor` staged `/workspace/out` onto local disk only, failing across supervisor restarts or replica shifts. | Added `services/elitea-main/migrations/agentstate/0019_sandbox_skill_outputs.sql` (`elitea_runtime.sandbox_skill_outputs`, `manifest_test.go` head `19`), `JobLedger::{stage_skill_outputs, read_skill_outputs}` (lease-fenced write before `Phase::Completed` and full SHA-256 + manifest re-verification on read), and `DockerSupervisor` DB-lease staging before local cache staging (`reconcile_execution_skill_receipt` & `reconcile_runner_skill_receipt`) + cross-replica fallback in `read_staged_skill_outputs`. |
| **6. Configurable Docker `runsc` OCI Runtime** | `DockerCodeJobs` did not allow explicit `oci_runtime` / fail-closed `require_runsc` gating across Linux gVisor vs. local macOS Docker Desktop hosts. | Added `oci_runtime: Option<String>` and `require_runsc: bool` across `adk-sandbox/src/workspace/docker.rs` (`with_oci_runtime`, `check_oci_runtime_ready`, `validate_code_job_policy`) and `services/elitea-worker-rust/src/sandbox/process.rs`: fails closed when `require_runsc=true` without `"runsc"`, forbids `oci_runtime`/`require_runsc` on Kubernetes backend, and permits unset runtime on macOS dev hosts. |
| **7. HITL Continuation & Regeneration Untrusted Skill Metadata Preservation** | `continue.go` and `regenerate.go` did not call `resolveAttachedSkillPackages`, silently stripping `files_manifest`, `publisher_project_id`, `allowed_tools`, and `run_settings` and downgrading `TrustState` to `"trusted"` on HITL resume (causing `direct_hitl.unsupported_capability` replay refusal). | Added `service.resolveAttachedSkillPackages(ctx, request.ProjectID, resolved.VersionDetails)` to `buildCurrentContinuationInput` (`continue.go`) and `RegenerateCurrentApplication` (`regenerate.go`) matching `start.go`, proved by `TestCurrentApplicationContinuationAndRegenerationPreserveUntrustedSkillPackageMetadata`. |

Deliberately **not changed**: runtime `--network=none`, `env: []`, and non-root `65534:65534` execution isolation remain intact.

---

## 2. Changed & Added Paths

- **Code Runner (`services/elitea-code-runner/`):** `adapters/prepare_skill_python.py` *(added)*, `adapters/prepare_skill_python_test.py` *(added)*, `Containerfile`, `src/lifecycle.rs`, `src/skill_script_exec.rs`.
- **Proto (`libs/proto/`):** `elitea/runtime/v1/agent.proto`, `gen/go/elitea/runtime/v1/agent.pb.go`, `gen/python/elitea/runtime/v1/{agent_pb2.py, agent_pb2.pyi}` *(regenerated via `generate_proto.sh`)*.
- **Rust Runtime & Sandbox (`libs/rust/`):** `agent-runtime/src/{instruction_authority.rs, instruction_authority_untrusted_tests.rs, tool_envelope.rs, tool_envelope_tests.rs}`, `vendor/adk-sandbox/src/workspace/{docker.rs, docker_code_jobs.rs}`.
- **Go Main (`services/elitea-main/`):** `migrations/agentstate/0019_sandbox_skill_outputs.sql` *(added)*, `cmd/elitea-main/{main.go, skill_blob_gc.go, skill_blob_gc_test.go}`, `internal/infra/db/migrate/manifest_test.go`, `internal/infra/db/repos/{project_skills.go, skills_package_files.go}`, `internal/infra/storage/{sandbox_bundle.go, sandbox_bundle_content.go}`, `internal/application/agentexecution/{continue.go, continue_test.go, input_bundle.go, input_bundle_test.go, project_skills.go, regenerate.go, skills.go, skills_test.go}`.
- **Rust Worker (`services/elitea-worker-rust/`):** `src/protocol/sandbox_authority.rs`, `src/agents/{assembly.rs, assembly_tests.rs, ordinary.rs, protocol.rs, skills_runtime_tests.rs, graph/code_remote.rs}`, `src/sandbox/{dependency_bundle.rs, docker_compiled.rs, docker_dependency_delivery.rs, docker_hydration.rs, docker_hydration_deadline_tests.rs, docker_preparation.rs, docker_preparation_tests.rs, docker_supervisor.rs, kubernetes/client.rs, kubernetes/dependency_content.rs, kubernetes/mod.rs, kubernetes/runtime.rs, ledger.rs, ledger_failure_detail_postgres_tests.rs, ledger_schema_tests.rs, preparation.rs, process.rs, request.rs, runtime.rs, service_compiled.rs, skill_script.rs, skill_script_runtime.rs}`.
- **Web UI (`apps/elitea-web/`):** `src/entities/{conversation,message}/lib/{wire.ts, chat.helpers.ts, normaliseHitlInterrupts.ts}`, `src/features/chat-messages/lib/{hitlInterrupts.ts, hitlInterrupts.test.ts}`, `src/features/chat-messages/ui/chat-hitl-actions/{ChatHitlActions.tsx, SensitiveSkillProvenance.tsx, ChatHitlActions.parity.test.tsx}`, `src/shared/i18n/en.json`.

---

## 3. Observed Checks & Counts (Post-Rebase onto `origin/main` `1ec96cb49`)

| Component / Gate | Command | Observed Result |
| --- | --- | --- |
| **Python Wheel Preparer** | `python3 -m unittest adapters/prepare_skill_python_test.py -v` (`services/elitea-code-runner`) | `10/10` passed (`0.987s`, exit `0`) |
| **Code Runner Rust** | `cargo fmt --all -- --check && cargo clippy --offline --all-targets -- -D warnings && cargo test --offline -- --test-threads=1` | `24 + 44 + 63(+1i) + 21(+1i) = 152 passed; 0 failed; 2 ignored` (exit `0`) |
| **Rust `agent-runtime`** | `cargo test --offline -p elitea-agent-runtime tool_envelope && cargo test --offline -p elitea-agent-runtime instruction_authority` | `11 + 19 = 30 passed; 0 failed` (exit `0`) |
| **Rust Worker Clippy, Tests & `cargo deny`** | `cargo fmt --all -- --check && cargo clippy --offline --features sandbox-supervisor --lib --tests -- -D warnings`, targeted `--lib` (`sandbox::`, `skills_runtime`, `agents::assembly`, `agents::ordinary`, `code_remote`), `cargo deny --all-features check advisories` | `359(+66i) + 6 + 60 + 90 + 79 = 594 passed; 0 failed; 66 ignored`; `cargo deny`: `advisories ok` (exit `0`) |
| **Go Main Race Suite, Vet & `govulncheck`** | `go test -race -count=1 ./internal/infra/db/migrate/... ./internal/infra/db/repos/... ./internal/infra/storage/... ./internal/application/agentexecution/... ./cmd/elitea-main/...`, `go vet ./...`, `go run golang.org/x/vuln/cmd/govulncheck@latest ./...` | All `9` packages passed (`migrate` `Head(agentState)==19`, `repos`, `storage`+subpackages, `agentexecution`, `cmd/elitea-main`); `govulncheck`: `No vulnerabilities found` (exit `0`) |
| **Web (`apps/elitea-web`, `npm ci --prefer-offline`)** | `npm run typecheck`, `npm run lint -- --deny-warnings` (`7376` files), `i18n-backfill.mjs --check` (`5984` files / `8814` keys), `theme-gate -- --base origin/main`, `check-budgets.mjs`, `check-layer-cycle.mjs`, `check-testid-namespace.mjs`, `check-legacy-runtime-name.mjs`, targeted `npx vitest run` (`hitlInterrupts.test.ts`, `ChatHitlActions.parity.test.tsx`), `npm audit --omit=dev`, `npm audit` | `tsc` `0`, `oxlint` `0/0`, all static gates PASS, `2/2` Vitest files `26/26` passed, `npm audit --omit=dev` `0`, full `npm audit` `18 moderate` pre-existing devDeps (exit `0`) |

---

## 3a. Real-Browser Verification (`w6verify` Production Profile Stack)

Executed on disposable production-profile stack `w6verify` (`http://w6verify.localhost:18560/app/`, **no mocks**, `verify-profile: 50 passed, 0 failed`) running combined Wave 6A+6B+6C images built from the pre-rebase merge branch prior to final rebase onto `origin/main` (`1ec96cb49`):

- **Images & §3b Binary Checks:**
  - `ghcr.io/elitea-ng/elitea-main:w6-verify` (`sha256:1054be9435e6ff34d3dd7c72059db6d53cc24967f58998634b29e90b6efac311`, rebuilt with `resolveAttachedSkillPackages` fix: `resolveAttachedSkillPackages count=2`)
  - `ghcr.io/elitea-ng/elitea-worker-rust:w6-verify` (`sha256:a49cf896429cc2479cb65afa1c8cd2061cc262f6d98025e58f5fa79cb8d13bf93`, `FetchSkillScriptOutputs=121`, `skill_run_settings=14`)
  - `ghcr.io/elitea-ng/elitea-sandbox-supervisor:w6-verify` (`sha256:caa55131cd7356cadde3c0cbb54ffbb8def20ce9c2882b25adc77068aa0dbde1`, `sandbox_skill_outputs=1`, `oci_runtime=13`)
  - `ghcr.io/elitea-ng/elitea-code-runner:w6-verify-deno` (`sha256:c6b5c127c2a4ff6e19e27042d7b680540986b2e8d4a5e96b5b47eddd2496d965`, `compute_wheels_bundle_digest=3`)
  - `ghcr.io/elitea-ng/elitea-web:w6-verify` (`sha256:f6f4125114d9040eeba0c85057a1e03c5c876803e2e1a67ebad8e34207757f24`, `Untrusted cross-project skill execution=2`)
- **Unattended Refusal (`/app/chat/58`):** `w6b-skill-runner-agent` with `Run to completion` ON + cross-project untrusted `w6b-yaml-ast-skill` refused cleanly (`untrusted_skill_unattended_forbidden`).
- **Interactive HITL Resume Bug Caught & Verified (`/app/chat/59` -> Rebuilt Fix -> `/app/chat/60`):**
  - Initial `/app/chat/59` (`a6dfca7f-14e0-49b3-84a3-c6328e14623a`) proved the `SensitiveSkillProvenance` HITL card live and exposed the missing `resolveAttachedSkillPackages` call in `continue.go`/`regenerate.go`.
  - After rebuilding `elitea-main:w6-verify`, fresh `/app/chat/60` (`UUID: 9b42ecd9-eb49-4036-886a-4295eea3ccea`, `response_message_id: b056ea25-5d56-5dd8-aa91-bfbecbfa2402`, executions `98b4b9ea54057ee05542d70f4828392c` -> `8ce40df39d872f98e3c812beac8f98f4`):
    1. Rendered `SensitiveSkillProvenance` (`w6b-yaml-ast-skill`, `Publisher project: #2`, `Script path: scripts/parse_yaml.py`, `Script SHA-256: 1fcbd0950df7fdf8…e8653bb5`, `step_286_shot_1_05a_w6b_hitl_card.png`).
    2. Clicked **Authorize** -> Worker triggered `sandbox_rpc_prepare_dependencies` (`Python`) -> Tier 3 AST discovery extracted `pyyaml` (`6.0.4`) from `scripts/parse_yaml.py` without `requirements.txt` or `pyproject.toml` -> air-gapped CPython executed (`exit_code: 0`, `101ms`) and produced `out/result.json` (`att-cbcc9896`, `155 bytes`, SHA-256 `8679ef32a783af7fa4d325d0cf31e18d92151155477129d28d586d1a5106d985`), downloading and opening in canvas via HTTP `200` (`{"parsed":{"service":"w6verify","tier":"ast-discovery","items":["alpha","beta"]},"pyyaml_version":"6.0.4"}`, `step_295_shot_1_05b_w6b_authorized_completed_live.png`).
    3. Hard F5 reload (`step_299_shot_1_05c_w6b_post_f5.png`) preserved full transcript, `run_skill_script` step, and artifact preview/download (`HTTP 200`).
    4. Executed `docker restart elitea-w6verify-elitea-sandbox-1` (`Up 3s`) -> hard F5 reload (`step_305_shot_1_05d_w6b_post_sandbox_restart_f5.png`): artifact preview & download (`GET /api/v2/artifacts/objects/1/chat-attachments/.../skill-out-1f09011f4ebc9728--result.json`) remained `HTTP 200`.
    5. Postgres verification: `agentstate.elitea_runtime.sandbox_skill_outputs` recorded `1` row (`tenant_id=1`, `project_id=1`, `job_key=0c9e58...`, `output_manifest_sha256=788ba0ba...`, `path=result.json`, `size_bytes=155`, `pyyaml_version: 6.0.4`); `p_1.chat_message_trace_step` recorded `load_skill` (`59ms`) & `run_skill_script` (`4254ms`). `0` unexpected HTTP `>= 400` responses.

### Control-by-Control Mockup Parity Table (§4a)

| Control | Mockup / Gate Expectation | Observed LIVE | Observed Post-F5 / Sandbox Restart | Screenshot |
| --- | --- | --- | --- | --- |
| `SensitiveSkillProvenance` card | Displays `Untrusted cross-project skill execution`, `Skill`, `Publisher project`, `Script path`, truncated `Script SHA-256`, `Authorize` / `Block` / `Block with Comment` | Pass (`w6b-yaml-ast-skill`, `#2`, `scripts/parse_yaml.py`, `1fcbd0950df7fdf8…e8653bb5`) | Replayed cleanly on **Authorize** into completed turn | `05a_w6b_hitl_card.png` |
| Executed skill code trace + `View details` | `Executed skill code file: scripts/parse_yaml.py`, `Complete · run_skill_script`, metadata JSON | Pass (`exit_code: 0`, `pyyaml_version: 6.0.4`, `att-cbcc9896`) | Preserved identically across 1st F5 and post-sandbox-restart F5 | `05b_w6b_authorized_completed_live.png`, `05c_w6b_post_f5.png`, `05d_w6b_post_sandbox_restart_f5.png` |
| `result.json` attachment chip & canvas | Interactive download (`HTTP 200`) + canvas JSON preview | Pass (`HTTP 200`, `155 bytes`) | Pass (`HTTP 200`) both post-F5 & after `elitea-sandbox` container restart | `05b`, `05c`, `05d` |
| Unattended untrusted skill guard | Refuses `run_skill_script` when `Run to completion` is ON | Pass (`untrusted_skill_unattended_forbidden`) | Persisted refusal state in `/app/chat/58` | `/app/chat/58` |

**Fixture Provenance (`w6verify`):** Cross-project skill `w6b-yaml-ast-skill` was created in Project `#2` (`p_1` baseline real-model DB); importing it into Project `#1` surfaced a pre-existing bug in `POST /api/v2/elitea_core/publish_skill/prompt_lib/2/13/19` (HTTP 500 `null value in column "uuid" of relation "skills"` at `skillpublish/publish.go:321`). To exercise cross-project untrusted provenance on the disposable `w6verify` DB, `w6b-yaml-ast-skill` was attached in Project `#1` with `p_1.skill_versions.meta.parent_project_id = "2"`.

---

## 4. Performance, Durability, Resilience & Security (§1)

| Pillar | Enforced Mechanism & Evidence |
| --- | --- |
| **Performance** | Three-tier dependency discovery avoids container starts for pure-stdlib/local skills (`skill_requires_wheel_preparation`); binary-only wheels (`--only-binary=:all: --no-compile`) skip compilation; `SweepOrphanSkillFiles` bounds batches to `128` rows/tx (`<= 2048`/pass) without holding long DB transactions across tenant scans or object deletes. |
| **Durability** | `/workspace/out` skill outputs are staged into `elitea_runtime.sandbox_skill_outputs` (`0019_sandbox_skill_outputs.sql`) inside a lease-fenced PG transaction **before** committing `Phase::Completed` and reaping the container/Pod, surviving supervisor restarts and replica failover. |
| **Resilience** | `prepare_skill_python.py` bounds file sizes (`<= 256 KiB`), AST nodes (`<= 40,000`), requirement specs (`<= 128`), unpacked files (`<= 4096`), and bytes (`<= 256 MiB`) with `limit` and `limit+1` coverage; `SkillBlobGC` skips conflicted projects (`409 Conflict`) and preserves object-store delete retries on transient errors. |
| **Security (§3a / `rules/security.md`)** | Zero Python code execution during static discovery; zero `setup.py`/sdist builds during prepare; deterministic SHA-256 verification of `bundle.json`, `skill-wheels.tar`, and `/workspace/wheels` before execution (`--network=none`, `env: []`, `ro` mounts); `allowed_tools` is strictly monotonic narrowing (`narrow_toolsets_by_allowed_tools`), never widening grants; `run_settings` from `untrusted` skills is always ignored; `SensitiveSkillProvenance` renders React text nodes only (XSS-proof); `DockerCodeJobs` fails closed when `require_runsc` is enabled without `"runsc"`. |

---

## 5. Recovery Matrix (§2)

| Component × Phase | Class | Enforcing Code | Proving Test / Oracle |
| --- | --- | --- | --- |
| **Sandbox × Skill Output Staging (`FetchSkillScriptOutputs`)** | **R — Resume (cross-replica durable)** | `ledger.rs` (`stage_skill_outputs`, `read_skill_outputs`), `docker_supervisor.rs` (`reconcile_*_skill_receipt`, `read_staged_skill_outputs`), `0019_sandbox_skill_outputs.sql` | `stage_skill_outputs_rejects_bad_manifest_or_path_before_db_tx`, `postgres_skill_outputs_stage_fence_read_and_tamper_detection` (PG18 gated) |
| **Sandbox × Skill Python Wheel Preparation & Delivery** | **I — Idempotent deterministic bundle** | `prepare_skill_python.py`, `preparation.rs` (`new_skill_python`), `skill_script_runtime.rs` (`verify_skill_wheels_tar_against_lock`), `skill_script_exec.rs` (`verify_wheels_bundle_dir`) | `prepare_skill_python_test.py` (`10/10`), `skill_wheels_tar_verification_accepts_valid_and_rejects_tampered_or_symlinked`, `verifies_and_imports_wheels_and_fails_closed_on_tampering` |
| **Agent × Skill `allowed-tools` & `run_settings` Authority** | **R — Resume (immutable snapshot)** | `instruction_authority.rs`, `tool_envelope.rs` (`narrow_toolsets_by_allowed_tools`), `assembly.rs`, `ordinary.rs` | `skill_allowed_tools_strictly_narrows_and_never_widens`, `untrusted_skill_run_settings_are_ignored_while_trusted_are_honored`, `trusted_skill_run_settings_apply_while_untrusted_are_ignored` |
| **Main × Orphan Skill Blob GC (`main.skill_blob_gc`)** | **I — Idempotent bounded GC** | `skills_package_files.go` (`SweepOrphanSkillFiles`, `SkillFileTenantProjects`), `cmd/elitea-main/skill_blob_gc.go` | `TestRunSkillBlobGCPassMaintenanceAndBoundedSweeps` |

---

## 6. Honest Notes & Follow-Ups

- PG18-backed integration tests (`postgres_skill_outputs_stage_fence_read_and_tamper_detection`, Go PG integration suites) and live Docker/K8s cluster tests remain `ignored`/gated without `ELITEA_TEST_DATABASE_URL` or live runtimes.
- **Pre-rebase browser stack note:** Live browser + Postgres acceptance on `w6verify` ran on the combined Wave 6 build prior to final rebase onto `origin/main` `1ec96cb49`; post-rebase static, Go, Rust, Python, and Web checks all re-ran and passed.
- **Follow-up (Pre-existing `skillpublish` bug):** Fix `POST /api/v2/elitea_core/publish_skill/...` inserting null `uuid` (`skillpublish/publish.go:321`).
- **Follow-up (`UNSUPPORTED_CAPABILITY` UX):** Provide dedicated, data-free, cause-specific user-facing copy when `NativeAgentAssemblyErrorCode::UnsupportedCapability` (including `direct_hitl.unsupported_capability`) is surfaced so users do not see the opaque `"Configuration type is not supported."` string.

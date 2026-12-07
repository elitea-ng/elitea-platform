# Air-Gapped gVisor `run_skill_script` & Multi-Artifact Output/Linkage/Reuse Pipeline (PR 3-C / RFC PR 7+), 2026-12-04

## 1. Application behavior and ownership

The current platform's skills system (`elitea_core` skills registry + file packages) defines the business reference for multi-file skills (description index, `SKILL.md` + `references/`/`assets/`/`scripts/`, conversation attachments). Replatform PR 3-C preserves those user-facing concepts while closing the legacy design's trust, isolation, and durability defects.

### What was preserved vs deliberately NOT ported

| Area | Current-platform behavior (reference) | PR 3-C replatform posture |
| --- | --- | --- |
| Skill discovery & lazy loading | Model sees available skill names/descriptions, loads `SKILL.md` on demand, and reads supporting text files | Stage 1 honors `disable_model_invocation` (hides from model index) and emits `file_count`, `has_scripts`, `argument_hint`; Stage 2 `load_skill` returns `SKILL.md` + bounded `files_manifest`; Stage 3a `read_skill_file` fetches verified UTF-8 slices (`<= 65,536` B) locked to frozen `manifest_sha256` |
| Untrusted / cross-project skills | Cross-project skill markdown and scripts treated without mandatory cryptographic trust gate | **Deliberately NOT ported:** Any non-`"trusted"` package (`""`, `"untrusted"`, or omitted `trust` on package skills) fails closed to `untrusted`; untrusted markdown stays wrapped in `<untrusted source="...">...</untrusted>` data framing; `run_skill_script` on untrusted skills **never** auto-executes — requires explicit Sensitive-Tool HITL confirmation (`ComposedToolCallConfirmation` chaining cleanly alongside workspace/browser gates) and **hard-refuses in unattended runs** |
| Script execution environment | Legacy worker process / ambient network & host env | **Deliberately NOT ported:** Air-gapped CPython runner (`revision == 6`, `/usr/local/bin/python3`, `env_empty: true`, `network_none: true`, `--network=none` + split named `ro` Docker volumes `/workspace/skill` + `/workspace/in` and `rw` `/workspace/out` + `noexec` `64 MiB tmpfs`, or Kubernetes `RuntimeClass: gvisor` Pod with `skill-hydrator` init container + read-only `output-harvester` sidecar + default-deny `NetworkPolicy`, `readOnlyRootFilesystem: true`, `cap_drop: ["ALL"]`, `allowPrivilegeEscalation: false`, `UID/GID 65534:65534`, zero live PyPI at runtime) |
| Output harvesting & persistence | Sandbox / worker saves arbitrary files directly or returns large payloads to LLM | **Deliberately NOT ported:** Sandbox writes ONLY to `/workspace/out` (`noexec`, `50 MiB` quota). Supervisor extracts `/workspace/out` TAR BEFORE container/Pod cleanup, runs raw TAR `inspect_skill_output_tar` + `output_manifest_sha256` check, stages verified bytes, and streams `<= 512 KiB` chunks via `FetchSkillScriptOutputs` (`<= 25 MiB`/file, `<= 50 MiB` total, `<= 32` files). Worker re-validates via `inspect_single_output_bytes` (OOXML `_rels/*.rels`/VBA/zip-bomb/APNG/animated-WebP/pixel-flood checks), uploads to flat `{conversation_id}/skill-out-{prefix}--{flat_path}` keys via `ArtifactObjectService::PutObject`, atomically commits assistant attachments across `FullMessage`/`HITLPause`/`MixedPause`/`AuthorizationPause`, hardens active XSS download content-types, and returns compact JSON (`<= 4 KiB` stdout / `<= 2 KiB` stderr) |

### Ownership map (`path:line`)

| Owner | Path | Responsibility |
| --- | --- | --- |
| Proto / Contracts | `libs/proto/elitea/runtime/v1/{agent.proto, internal_tool.proto, sandbox.proto}` | Frozen `SkillItemV1` manifest fields; `InternalToolService.ReadSkillFile`; `SkillScriptSpecV1` under `AuthorizeSandboxJobRequestV1` / `HydrateSandboxWorkspaceRequestV1`; `SandboxSupervisorService.FetchSkillScriptOutputs` streaming RPC (`go` + `python` stubs regenerated) |
| Go Main | `services/elitea-main/internal/application/agentexecution/{project_skills.go:486,510, adhoc.go:311, start.go:808, input_bundle.go:186}` | Freezes package manifest, explicit `"trusted"`/`"untrusted"` state, `disable_model_invocation`, `argument_hint` at start; honors folder visibility in `ResolveSkillPackageMetadata` (`repos/project_skills.go:130`) |
| Go Main | `services/elitea-main/internal/infra/db/repos/skills_package_files.go:427,474,504`, `internal/api/v2/skills/internal_read.go:55`, `internal/transport/internaltoolgrpc/server.go:459` | Actor/project-authorized `GetVersionFileVerified` + exact path match pinned strictly to frozen `manifest_sha256` on internal mTLS `InternalToolService/ReadSkillFile` |
| Go Main | `services/elitea-main/internal/api/v2/artifacts/objects.go:1030` (`streamObject`) | Reuses active XSS download hardening (`nosniff`, `sandbox` CSP, `attachment`, `application/octet-stream`) for HTML/SVG/XML/CSS/JS objects (`W3A-SKILL-03`) |
| Go Main | `services/elitea-main/internal/transport/runtimegrpc/control/sandbox_grant.go:75,138` | `validateAndDigestSkillScriptSpec` validates path/air-gap/bounds/duplicate-inputs and binds domain-separated `SkillScriptSpecV1` digest into Ed25519 `SignedSandboxJobGrantV1` |
| Go Main | `services/elitea-main/internal/application/output/agent_execution_output_attachments.go:51`, `internal/infra/db/repos/{agent_execution_results.go:748,919, runtime_sql.go}` | Conflict-safe attachment persistence (`ON CONFLICT (id) DO NOTHING`) across `FullMessage`, `HITLPause`, `MixedPause`, and `AuthorizationPause` |
| Sandbox Runner | `services/elitea-code-runner/src/{code_prepared_extensions.rs, skill_script_exec.rs, execute.rs}` | Admits `revision == 6` air-gapped CPython execution (`/usr/local/bin/python3`, `env_clear()`, minimal env, `O_NOFOLLOW` + SHA-256 verification on script & inputs, bounded `/workspace/out` receipt) |
| Rust Shared | `libs/rust/agent-runtime/src/{instruction_authority.rs:318,328,585-606,1002, toolkits/policy.rs}`, `platform-rpc/src/internal_tools.rs` | Fail-closed `trust != "trusted"` handling, `disable_model_invocation` Stage 1 hiding, `SensitiveToolPolicy::untrusted_skill_script()`, `InternalToolClient::read_skill_file` |
| Rust Docker / K8s Runtime | `libs/rust/vendor/adk-sandbox/src/workspace/docker_code_jobs.rs:574`, `services/elitea-worker-rust/src/sandbox/{skill_script.rs, skill_script_runtime.rs, runtime.rs, kubernetes/{mod.rs, client.rs, runtime.rs}}` | Split Docker `ro` volumes + `noexec` tmpfs (`--network=none`, `UID/GID 65534`); K8s `RuntimeClass: gvisor` Pod with single `/workspace/skill` `emptyDir`, `skill-hydrator` (`tar --no-same-owner --no-same-permissions --touch`), `output-harvester`, & `elitea-code-deny-network`; raw TAR inspection & `180 MiB`/`3600s`-bounded staging BEFORE cleanup |
| Supervisor Deployment & Wiring | `deploy/docker-compose.sandbox.yml:14`, `deploy/helm/elitea/templates/sandbox/supervisor.yaml:172,205`, `services/elitea-worker-rust/src/sandbox/{docker_supervisor.rs:240,882,957, service_workspace.rs:141,309}` | Writable bounded `/tmp` (`256 MiB` `emptyDir` / `tmpfs`), fail-closed `has_admission_policy()` guard on `hydrate_skill_script_chunk`, `RunnerSkillScriptReceipt` -> canonical `SkillScriptExecutionReceipt` reconciliation & failure/timeout/output_limit status preservation |
| Rust Worker | `services/elitea-worker-rust/src/sandbox/{service.rs, client.rs}`, `src/agents/{session.rs, ordinary.rs, protocol.rs, skills_runtime.rs, graph/code_remote.rs:644}` | Non-clobbering `ComposedToolCallConfirmation`, reserved toolset & floor unattended binding, `HydrateSandboxWorkspace` chunked staging + `FetchSkillScriptOutputs` streaming harvest, activation-keyed receipt reconciliation (`output_manifest_sha256`) |

---

## 2. Changed files

- **Protos & regenerated Go + Python stubs:**
  - `libs/proto/elitea/runtime/v1/{agent.proto, internal_tool.proto, sandbox.proto}`
  - `libs/proto/gen/go/elitea/runtime/v1/{agent.pb.go, internal_tool.pb.go, internal_tool_grpc.pb.go, sandbox.pb.go, sandbox_grpc.pb.go}`
  - `libs/proto/gen/python/elitea/runtime/v1/{agent_pb2.py, agent_pb2.pyi, internal_tool_pb2.py, internal_tool_pb2.pyi, sandbox_pb2.py, sandbox_pb2.pyi, sandbox_pb2_grpc.py}`
- **Rust shared crates & vendored sandbox runtime:**
  - `libs/rust/agent-runtime/src/{instruction_authority.rs, instruction_authority_tests.rs, toolkits/policy.rs}`
  - `libs/rust/platform-rpc/src/{internal_tools.rs, testing.rs}`
  - `libs/rust/vendor/adk-sandbox/src/workspace/docker_code_jobs.rs`
- **Air-gapped runner (`services/elitea-code-runner`):**
  - `src/{code_prepared_extensions.rs, execute.rs, skill_script_exec.rs}`
- **Go Main (`services/elitea-main`):**
  - `cmd/elitea-main/{main.go, platform_listener.go}`
  - `internal/api/v2/artifacts/{objects.go, objects_test.go}`
  - `internal/api/v2/skills/{handler.go, internal_read.go, internal_read_test.go}`
  - `internal/application/agentexecution/{adhoc.go, input_bundle.go, project_skills.go, skills.go, start.go}`
  - `internal/application/output/{agent_execution.go, agent_execution_output_attachments.go, agent_execution_output_attachments_test.go}`
  - `internal/infra/db/repos/{agent_execution_results.go, agent_execution_results_test.go, project_skills.go, runtime_sql.go, skills_package_files.go}`
  - `internal/transport/internal_listener_allowlist.txt`, `internal/transport/internaltoolgrpc/server.go`, `internal/transport/runtimegrpc/control/{sandbox_grant.go, sandbox_grant_test.go}`, `internal/transport/runtimegrpc/output/server.go`
- **Deployment & Helm tests:**
  - `deploy/docker-compose.sandbox.yml`
  - `deploy/helm/elitea/templates/sandbox/supervisor.yaml`
  - `deploy/helm/tests/render-sandbox-kubernetes.sh`
- **Rust Worker (`services/elitea-worker-rust`):**
  - `Cargo.toml`, `Cargo.lock` (added `zip = "=9.1.3"` + `tar = "=0.4.46"` edges from existing workspace lock; zero version upgrades)
  - `src/agents/{attachment_tools.rs, events.rs, graph/{code_remote.rs, node_recovery_code_wiring_tests.rs}, mod.rs, ordinary.rs, protocol.rs, result.rs, sensitive_tools.rs, session.rs, skills_runtime.rs, skills_runtime_tests.rs}`
  - `src/execution/agent_preparation.rs`
  - `src/protocol/{control.rs, sandbox_authority.rs, sandbox_grant.rs, wire.rs}`
  - `src/sandbox/{client.rs, client_compiled_tests.rs, client_disconnect_tests.rs, client_preparation_tests.rs, docker_hydration.rs, docker_hydration_deadline_tests.rs, docker_preparation.rs, docker_preparation_tests.rs, docker_supervisor.rs, internal_listener_allowlist.txt, kubernetes/{client.rs, mod.rs, runtime.rs}, mod.rs, request.rs, runtime.rs, service.rs, service_code_recovery.rs, service_workspace.rs, skill_script.rs, skill_script_runtime.rs}`
  - `src/state/postgres_checkpointer_tests.rs`
  - `docs/source-mapping/{README.md, skill-script-gvisor-artifacts-20261204.md}`

---

## 3. Verification results (exact commands, observed counts, skips)

| Suite / Check | Exact Command | Observed Result |
| --- | --- | --- |
| Proto lint & codegen | `ELITEA_PROTO_PYTHON=/Library/Frameworks/Python.framework/Versions/3.12/bin/python3 ELITEA_PROTO_PYTHON_TOOLS=... ./scripts/contract/generate_proto.sh` | Exit `0` at `138d79fe1` (`buf lint .`, `buf generate`, `grpc_tools.protoc` clean; no proto edits since) |
| Go `-race` & `go vet` | `go test -race -count=1 ./internal/api/v2/artifacts/... ./internal/api/v2/skills/... ./internal/api/v2/conversations/... ./internal/application/... ./internal/transport/... ./internal/infra/db/repos/... && go vet ./...` | Exit `0` at `138d79fe1` (all packages `ok`; no Go edits since) |
| Go `-count=1 -v` counts | `go test -count=1 -v ...` | At `138d79fe1` (`api/v2/artifacts`: `181 PASS, 0 FAIL, 3 SKIP`; `api/v2/skills`: `56 PASS, 0 FAIL, 10 SKIP`; `api/v2/conversations`: `172 PASS, 0 FAIL, 36 SKIP`; `application/agentexecution`: `396 PASS, 0 FAIL, 0 SKIP`; `transport/runtimegrpc/control`: `107 PASS, 0 FAIL, 3 SKIP`; `infra/db/repos`: `575 PASS, 0 FAIL, 1214 SKIP`; `infra/db/migrate`: `15 PASS, 0 FAIL, 11 SKIP` *(skips require live PG/MinIO)*) |
| Go `govulncheck` | `~/go/bin/govulncheck ./...` | Exit `0` at `138d79fe1` (`0` vulnerabilities affecting code; `1` uncalled module requirement) |
| `elitea-code-runner` | `cargo test --offline --locked --manifest-path services/elitea-code-runner/Cargo.toml && cargo clippy --offline --locked --manifest-path services/elitea-code-runner/Cargo.toml --all-targets -- -D warnings` | `elitea_code_execute`: `23 passed; 0 failed`; `elitea_code_runner`: `43 passed; 0 failed`; `elitea_code_rust`: `62 passed; 0 failed; 1 ignored`; `elitea_code_rust_prepare`: `20 passed; 0 failed; 1 ignored`; clippy exit `0` |
| `libs/rust` shared crates | `cargo test --offline --locked --manifest-path libs/rust/Cargo.toml -p elitea-agent-runtime -p elitea-platform-rpc --lib && cargo clippy --offline --locked --manifest-path libs/rust/Cargo.toml --all-targets -- -D warnings` | At `138d79fe1` (`elitea-agent-runtime`: `1961 passed; 0 failed; 1 ignored`; `elitea-platform-rpc`: `4 passed; 0 failed; 0 ignored`; clippy exit `0`; no `libs/rust` edits since) |
| Worker (`--features sandbox-supervisor`) | `cargo clippy --offline --locked --features sandbox-supervisor --lib --tests -- -D warnings` & `cargo test --offline --locked --features sandbox-supervisor --lib -- sandbox::skill_script sandbox::kubernetes:: sandbox::docker_supervisor::tests sandbox::service_workspace::tests agents::skills_runtime agents::graph::code_remote sandbox::surface_allowlist_tests` | Clippy: exit `0`; `142 passed; 0 failed; 9 ignored` *(9 ignored require live Docker/K8s cluster)* |
| Worker (default features) | `cargo clippy --offline --locked --lib --tests -- -D warnings` & `cargo test --offline --locked --lib -- sandbox::skill_script agents::skills_runtime` | Clippy: exit `0`; `9 passed; 0 failed` |
| Rust advisories | `cargo deny --offline --all-features check advisories` | Exit `0` (`advisories ok`) |
| Helm sandbox checks | `helm lint deploy/helm/elitea-sandbox-runtime && bash deploy/helm/tests/render-sandbox-runtime.sh && bash deploy/helm/tests/render-sandbox-kubernetes.sh` | Exit `0` (`sandbox runtime chart: ok`; `Kubernetes sandbox and optional Python preparation rendering checks passed`) |

---

## 4. Gate properties (§1) & Hardening (`W3A-SKILL-01..06`)

### Performance
| Mechanism | Source (`path:line`) | Proving Test | Measured Bound / Result |
| --- | --- | --- | --- |
| Bounded Stage 3a read window & 16 MiB package hydration | `services/elitea-worker-rust/src/agents/skills_runtime.rs:47,576`, `src/sandbox/skill_script_runtime.rs:21` | `read_skill_file_enforces_paths_text_only_drift_cap_and_untrusted_framing`, `chunked_input_staging_verifies_sha256_before_building_tar` | Single read `<= 65,536` B; package total `<= 16 MiB`; chunked hydration `<= 1 MiB`/chunk |
| Bounded `run_skill_script` args/stdin/inputs, staging quotas & streaming output harvest | `services/elitea-worker-rust/src/sandbox/skill_script.rs:19-40`, `src/sandbox/skill_script_runtime.rs:25-28,92,378`, `src/sandbox/service.rs:659`, `src/sandbox/client.rs:336` | `validates_script_path_and_airgap_flags`, `run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution`, `input_staging_enforces_global_quota_after_pruning_expired_jobs`, `output_staging_prunes_stale_entries_and_evicts_oldest_on_global_budget` | `<= 32` args (`<= 1 KiB`), `<= 64 KiB` stdin, `<= 16` inputs (`<= 64 MiB`), `80 MiB`/job input cap, `180 MiB` / `3600s` global staging budget, `256 MiB` supervisor `/tmp`, timeout `1..=120s`, outputs streamed in `<= 512 KiB` chunks (`<= 25 MiB`/file, `<= 50 MiB` total, `<= 32` files) |
| Archive/image decompression & pixel-flood caps | `services/elitea-worker-rust/src/sandbox/skill_script.rs:26-37,866` | `output_inspection_refuses_vba_macros_zip_bombs_and_pixel_floods`, `output_inspection_rejects_animated_images_and_tar_symlinks` | ZIP `<= 2048` entries / `<= 100 MiB` unpacked / `<= 200:1`; PNG/JPEG/WebP `<= 16,384 px` dim / `<= 64 MP`, no APNG/animated WebP |
| Bounded attachment settlement on assistant message | `services/elitea-main/internal/application/output/agent_execution_output_attachments.go:51`, `agent_execution_results.go:748` | `TestAcceptedOutputAttachments_KeepsValidAndDropsMalformed`, `TestPersistCurrentAgentTerminalPersistsOutputAttachmentsAcrossPauseAndResume` | `MaxAgentExecutionOutputAttachments = 32` across `FullMessage`, `HITLPause`, `MixedPause`, and `AuthorizationPause` |

### Durability
| Mechanism | Source (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Harvest & verify `/workspace/out` BEFORE sandbox cleanup & reconcile runner receipts (`W3A-SKILL-01`) | `services/elitea-worker-rust/src/sandbox/{docker_supervisor.rs:882,957,1053, skill_script.rs:1147, skill_script_runtime.rs:266,446}`, `src/agents/graph/code_remote.rs:663`, `libs/rust/vendor/adk-sandbox/src/workspace/docker_code_jobs.rs:885` | `normalized_tar_strips_exec_on_non_scripts_and_passes_output_staging_roundtrip`, `runner_skill_script_receipt_reconciles_completed_and_rejects_mismatch`, `runner_skill_script_receipt_preserves_failure_and_timeout_statuses`, `run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution` | Supervisor parses both canonical `SkillScriptExecutionReceipt` and inner `RunnerSkillScriptReceipt`, verifies `/workspace/out` TAR entries match runner manifest BEFORE cleanup, stages bytes & canonical envelope (`output_manifest_sha256`), and preserves non-`"completed"` (`"failed"`, `"timeout"`, `"output_limit"`) statuses/exit codes without `/workspace/out` harvest |
| Stable crash-takeover activation identity & conflict-safe attachment writes | `services/elitea-worker-rust/src/agents/skills_runtime.rs`, `services/elitea-main/internal/infra/db/repos/runtime_sql.go` | `TestPersistCurrentAgentTerminalPersistsOutputAttachmentsAcrossPauseAndResume`, `run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution` | Activation key excludes mutable `generation`; attachment item insert uses `ON CONFLICT (id) DO NOTHING`; `PutObject` succeeds for all files before in-memory collector/registry updates |
| Frozen `manifest_sha256` pinned across turns | `services/elitea-main/internal/infra/db/repos/skills_package_files.go:427,474` | `TestInternalSkillFileReadRoute_AuthzMatrixAndManifestVerification` | Exact row lookup + SHA-256 verification fails closed (`409`) on manifest drift |

### Resilience
| Mechanism | Source (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Air-gapped CPython process execution & OOM/timeout handling (`W3A-SKILL-01`) | `services/elitea-code-runner/src/{code_prepared_extensions.rs, skill_script_exec.rs, execute.rs}` | `revision_6_admits_only_airgapped_skill_script_without_broker_or_workspace`, `executes_verified_python3_script_without_shell_and_refuses_symlinks` | Zero shell invocation; `env_clear()` + minimal vars; `O_NOFOLLOW` + digest verify before exec; bounded stdout/stderr & `/workspace/out` harvest |
| Inspection failure blocks terminal `Completed` & uploads | `services/elitea-worker-rust/src/sandbox/docker_supervisor.rs:841`, `src/agents/skills_runtime.rs:851` | `output_inspection_rejects_animated_images_and_tar_symlinks`, `run_skill_script_blocks_malicious_outputs_before_upload` | Symlinks, hardlinks, FIFOs, executable magics, VBA content-types, or manifest mismatches record typed failure (`put_calls == 0`) |

### Security (§3a Proving Matrix & Neutral Hardening Notes)
| Surface | Enforcement (`path:line`) | Proving Test |
| --- | --- | --- |
| Internal `ReadSkillFile` authz + visibility (`W3A-SKILL-04`) | `services/elitea-main/internal/api/v2/skills/internal_read.go:55`, `internal/infra/db/repos/project_skills.go:130`, `skills_package_files.go:427` | `TestInternalSkillFileReadRoute_AuthzMatrixAndManifestVerification` |
| Download stored-XSS hardening & flat object keys (`W3A-SKILL-03`) | `services/elitea-main/internal/api/v2/artifacts/objects.go:1030`, `services/elitea-worker-rust/src/agents/skills_runtime.rs:950` | `TestDownloadObject_HardensActiveXSSContentTypesWithoutBreakingSafeObjects` |
| Fail-closed trust state, reserved toolset & gate composition (`W3A-SKILL-02`, `W3A-SKILL-04`) | `libs/rust/agent-runtime/src/instruction_authority.rs:1002`, `src/agents/{ordinary.rs, protocol.rs, session.rs}` | `stage1_hides_disable_model_invocation_and_renders_package_hints`, `workspace_gate_composes_without_clobbering_untrusted_skill_script_or_browser_gates`, `untrusted_skill_script_requires_hitl_and_refuses_unattended` |
| Grant forgery, path/dotfile, admission policy & duplicate-input validation (`W3A-SKILL-05`) | `services/elitea-main/internal/transport/runtimegrpc/control/sandbox_grant.go:138`, `src/sandbox/skill_script.rs:266,286`, `src/sandbox/service_workspace.rs:147` | `TestSandboxGrantSkillScriptSpecBindingAndAirGapValidation`, `validates_script_path_and_airgap_flags`, `hydrate_skill_script_chunk_rejects_supervisor_without_admission_policy` |
| Air-gapped Docker volumes & K8s `gvisor` Pod / `NetworkPolicy` | `libs/rust/vendor/adk-sandbox/src/workspace/docker_code_jobs.rs:574`, `services/elitea-worker-rust/src/sandbox/kubernetes/{mod.rs, client.rs:363, runtime.rs}` | `skill_script_workload_enforces_gvisor_non_root_65534_ro_mounts_empty_env_and_network_policy`, `skill_script_pods_enforce_runtime_class_and_deny_network_policy` |
| Output inspection: TAR special files, OOXML `_rels` & VBA/ContentTypes (`W3A-SKILL-06`) | `services/elitea-worker-rust/src/sandbox/skill_script.rs:866,994` | `output_inspection_refuses_vba_macros_zip_bombs_and_pixel_floods`, `output_inspection_rejects_animated_images_and_tar_symlinks` |

---

## 5. Recovery guarantees (§2)

*(Zero `L` rows across touched components/phases.)*

| Component × Phase | Class | Guarantee & Enforcing Code | Proving Evidence |
| --- | --- | --- | --- |
| Main / Admission (`Start`, frozen skill package projection) | **R** | Skill manifest SHA-256, file inventory, `trust_state`, `disable_model_invocation`, and `argument_hint` freeze once at execution start (`agentexecution/project_skills.go:486,510`, `start.go:808`) | `TestInternalSkillFileReadRoute_AuthzMatrixAndManifestVerification`, `stage1_hides_disable_model_invocation_and_renders_package_hints` |
| Worker + Main / Stage 3a `read_skill_file` | **I** | Read-only bounded slice lookup pinned strictly to frozen `manifest_sha256` (`skills_package_files.go:427,474`, `skills_runtime.rs:576`); idempotent on replay and refuses drift | `read_skill_file_enforces_paths_text_only_drift_cap_and_untrusted_framing` |
| Worker / Untrusted skill HITL pause & decision | **R / F** | `SensitiveToolPolicy::untrusted_skill_script()` composes cleanly via `ComposedToolCallConfirmation` (`session.rs`) and pauses with explicit context; unattended runs fail closed with typed refusal `F` | `untrusted_skill_script_requires_hitl_and_refuses_unattended`, `workspace_gate_composes_without_clobbering_untrusted_skill_script_or_browser_gates` |
| Worker + Supervisor + CPython Runner + Docker/K8s / Execution & Harvest | **R / C** | Activation-keyed job dispatch binds `SkillScriptSpec` digest in `JobLedger` and `SignedSandboxJobGrantV1` (`sandbox_grant.go:138`, `docker_supervisor.rs:841`); supervisor harvests and verifies `/workspace/out` TAR into `SkillOutputStaging` BEFORE cleanup, and reconciles via `FetchSkillScriptOutputs` without re-execution | `normalized_tar_strips_exec_on_non_scripts_and_passes_output_staging_roundtrip`, `chunked_input_staging_verifies_sha256_before_building_tar`, `run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution`, `TestSandboxGrantSkillScriptSpecBindingAndAirGapValidation` |
| Worker / Output inspection & upload (`PutObject`) | **I / F** | Inspection failure refuses all uploads (`F`, zero `PutObject` calls); validated outputs upload atomically to `{conversation_id}/skill-out-{prefix}--{flat_path}` idempotently (`skills_runtime.rs:925`) | `run_skill_script_blocks_malicious_outputs_before_upload`, `run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution` |
| Main + PostgreSQL / Assistant message attachment settlement | **R** | `OutputAttachments` persisted conflict-safely across `FullMessage`, `HITLPause`, `MixedPause`, and `AuthorizationPause` (`agent_execution_results.go:748,919`, `runtime_sql.go`) | `TestPersistCurrentAgentTerminalPersistsOutputAttachmentsAcrossPauseAndResume`, `TestAcceptedOutputAttachments_KeepsValidAndDropsMalformed` |

---

## 6. Live rehearsal & acceptance evidence (`w3arehearse` + `w3a-kind`, `2026-12-06`)

Post-edit Rust verification (`a32f1b661`): `cargo clippy --offline --locked --lib --tests -- -D warnings`, `cargo clippy --offline --locked --features sandbox-supervisor --lib --tests -- -D warnings`, and `cargo test --offline --locked --lib -- agents::skills_runtime agents::attachment_tools agents::ordinary` (`114 passed; 0 failed`).

- [x] **Docker Compose (`verify-profile: 50 passed, 0 failed`) live skill script run (`w3arehearse`, torn down cleanly after checks):**
  - Rehearsal images & §3b hashes: `elitea-worker-rust:w3a-rehearse` (`sha256:2284d7b65329a44d492279389e4918c82d9341b9bf6f78e4203e76d2bba73ed2`, extracted binary `1308b143eaeaa2049f866b1025caadedc359f2c14c80a498dc5e7b61de26dd44`, verified `"skill-out-"`, `"input_artifact_not_found"`, `"reusable_as_input"`; built locally on 16 GiB Docker VM with `lto=false`/`codegen-units=16` + `CARGO_BUILD_JOBS=2` in throwaway `w3a-rehearse`, while PR branch `Cargo.toml` stays `lto="thin"`/`codegen-units=1`), `elitea-sandbox-supervisor:w3a-rehearse` (`sha256:10f280d00e9f22d76f4cec94be9d410b70c69f2a829f1b904b1f75d89600866b`), `elitea-code-runner:w3a-rehearse` (`sha256:cde33ffa782c3fc5b1394fb3b00fc5fa9dfe8520a48d1bbd0946ff1672ed2f71`), `elitea-main:w3a-rehearse` (`sha256:ed38e571e3bea642cb98b4c74f8760cb5163639c68e1a39ac6d4013b3f406671`), `elitea-web:w3a-rehearse` (`sha256:7edeb3d27c52c7703e4ec3999d5d83a3eef2d31fc9b9a097f368932257c4354c`).
  - **Scenario B1 (Chat `26` `27d4c9e2-9a1e-4bd5-95c4-5af2288aed6d`, `global.openai.gpt-5.6-luna` smoke)** & **Scenario B2 (Chat `27` `1bb1f49f-f8b1-4c8d-bf8a-3a7f5a45d865`, natural language — zero tool/script names)**: Both executed Turn 1 `generate_artifacts.py` (`dashboard.html`, `chart.png`, `metrics.json`) and chained Turn 2 `summarize_inputs.py` after pinning `w3a-multi-artifact-skill` -> `avg_score: 96.0` + `chained_summary.json`. Zero `io.elitea.skill.volume` Docker volumes remained after runs or after teardown.
- [x] **Disposable `kind` Kubernetes Pod rehearsal (`w3a-kind`, deleted immediately after capture):**
  - Cluster `w3a-kind` (`kindest/node:v1.37.0`) loaded `elitea-sandbox-supervisor:w3a-rehearse` and `elitea-code-runner:w3a-rehearse`. `kubectl --context kind-w3a-kind get runtimeclass` reported `No resources found` on macOS Docker Desktop (so live `kind` Pod ran on default containerd runtime while `runtimeClassName: gvisor` enforcement remains verified by `render-sandbox-kubernetes.sh` and `skill_script_workload_enforces_gvisor_non_root_65534_ro_mounts_empty_env_and_network_policy`).
  - Applied default-deny `NetworkPolicy` `elitea-code-deny-network` (`policyTypes: [Ingress, Egress]`) and ran Pod `w3a-skill-script-rehearsal` (`Succeeded`, `uid=65534`, `gid=65534`, `fsGroup=65534`, `automountServiceAccountToken=false`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]`): `skill-hydrator` initContainer wrote `generate_artifacts.py`, `code` executed `/usr/local/bin/python3` producing `dashboard.html` (`0af4c716...`), `chart.png` (`64abf93f...`), `metrics.json` (`f4df3498...`) and proved `/workspace/skill` rejected writes (`RO_MOUNT_VERIFIED`), and `output-harvester` proved `/workspace/out` read-only (`HARVESTER_RO_VERIFIED`).
- [x] **Real-browser & security-header `curl` acceptance:**
  - Confirmed `dashboard.html`, `chart.png`, `metrics.json`, and `chained_summary.json` render cleanly after reload on Chats `26` and `27`, `dashboard.html` previews inside `<iframe sandbox="allow-scripts">` (opaque null origin), and Turn 2 `input_artifacts` resolves Turn 1's `metrics.json` cleanly across turns.
  - Authenticated `curl` against `http://w3arehearse.localhost:18540/api/v2/artifacts/objects/1/chat-attachments/27d4c9e2-9a1e-4bd5-95c4-5af2288aed6d/skill-out-87aef2a5a87420db--dashboard.html`: **`HTTP/1.1 200 OK`**, `Content-Security-Policy: sandbox`, `X-Content-Type-Options: nosniff`, `Content-Disposition: attachment; filename="skill-out-87aef2a5a87420db--dashboard.html"`, `Content-Type: application/octet-stream`, `998` bytes.

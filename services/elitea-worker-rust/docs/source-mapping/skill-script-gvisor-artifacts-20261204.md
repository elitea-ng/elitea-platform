# Air-Gapped gVisor `run_skill_script` & Multi-Artifact Output/Linkage/Reuse Pipeline (PR 3-C / RFC PR 7+), 2026-12-04

## 1. Application behavior and ownership

The current platform's skills system (`elitea_core` skills registry + file packages) defines the business reference for multi-file skills (description index, `SKILL.md` + `references/`/`assets/`/`scripts/`, conversation attachments). Replatform PR 3-C preserves those user-facing concepts while closing the legacy design's trust, isolation, and durability defects.

### What was preserved vs deliberately NOT ported

| Area | Current-platform behavior (reference) | PR 3-C replatform posture |
| --- | --- | --- |
| Skill discovery & lazy loading | Model sees available skill names/descriptions, loads `SKILL.md` on demand, and reads supporting text files | Stage 1 honors `disable_model_invocation` (hides from model index) and emits `file_count`, `has_scripts`, `argument_hint`; Stage 2 `load_skill` returns `SKILL.md` + bounded `files_manifest`; Stage 3a `read_skill_file` fetches verified UTF-8 slices (`<= 65,536` B) locked to frozen `manifest_sha256` |
| Untrusted / cross-project skills | Cross-project skill markdown and scripts treated without mandatory cryptographic trust gate | **Deliberately NOT ported:** Untrusted skills stay wrapped in `<untrusted source="...">...</untrusted>` data framing; `run_skill_script` on `trust_state == "untrusted"` **never** auto-executes — requires explicit Sensitive-Tool HITL confirmation `(skill_name, publisher_project_id, script_path, script_sha256, input_artifacts)` and **hard-refuses in unattended runs** |
| Script execution environment | Legacy worker process / ambient network & host env | **Deliberately NOT ported:** Air-gapped gVisor/Docker sandbox (`--network=none`, K8s `RuntimeClass: gvisor` + default-deny `NetworkPolicy`, `readOnlyRootFilesystem: true`, `cap_drop: ["ALL"]`, `allowPrivilegeEscalation: false`, UID/GID `65534:65534`, `env_empty: true`, `tmpfs` `64 MiB` `noexec,nosuid,nodev`, zero live PyPI at runtime) |
| Output harvesting & persistence | Sandbox / worker saves arbitrary files directly or returns large payloads to LLM | **Deliberately NOT ported:** Sandbox writes ONLY to `/workspace/out` (`noexec`, `50 MiB` quota). Worker enforces pre-upload **Content Security Inspection Gate** (type allowlist, magic bytes, ELF/PE/Mach-O/script refusal, symlink/hardlink/`..` refusal, OOXML VBA macro refusal, zip bomb & image pixel-flood checks), uploads deterministically via `ArtifactObjectService::PutObject`, persists output attachments onto `response_message_group_id` inside Main's terminal tx, and returns **only compact JSON** (`<= 4 KiB` stdout / `<= 2 KiB` stderr redacted summaries + artifact metadata, never raw bytes) |

### Ownership map (`path:line`)

| Owner | Path | Responsibility |
| --- | --- | --- |
| Proto / Contracts | `libs/proto/elitea/runtime/v1/{agent.proto, internal_tool.proto, sandbox.proto}` | Frozen `SkillItemV1` manifest fields (`manifest_sha256`, `files_manifest`, `trust_state`, `disable_model_invocation`, `argument_hint`); `InternalToolService.ReadSkillFile`; `SkillScriptSpecV1` + `AuthorizeSandboxJobRequestV1` / `HydrateSandboxWorkspaceRequestV1` binding |
| Go Main | `services/elitea-main/internal/application/agentexecution/{project_skills.go:486, adhoc.go:311, start.go:808, input_bundle.go:186}` | Freezes package manifest, `trust_state`, `disable_model_invocation`, `argument_hint` at execution start into `SkillItems` |
| Go Main | `services/elitea-main/internal/infra/db/repos/skills_package_files.go:474`, `internal/api/v2/skills/internal_read.go:55`, `internal/transport/internaltoolgrpc/server.go:459` | Actor/project-authorized `GetVersionFileVerified` bound strictly to frozen `manifest_sha256` (never reads mutable head); exposed ONLY on internal mTLS `InternalToolService/ReadSkillFile` (`internal_listener_allowlist.txt:44`) |
| Go Main | `services/elitea-main/internal/transport/runtimegrpc/control/sandbox_grant.go:75,138` | `validateAndDigestSkillScriptSpec` validates path/air-gap/bounds and binds domain-separated `SkillScriptSpecV1` digest into Ed25519 `SignedSandboxJobGrantV1` |
| Go Main | `services/elitea-main/internal/application/output/agent_execution_output_attachments.go:51`, `internal/infra/db/repos/agent_execution_results.go:748,919` | Validates and atomically persists assistant `OutputAttachments` onto `response_message_group_id` without introducing a new DB table |
| Rust Shared | `libs/rust/agent-runtime/src/instruction_authority.rs:318,328,585-606`, `libs/rust/agent-runtime/src/toolkits/policy.rs` | Progressive Stage 1/2 metadata projection, `disable_model_invocation` hiding, `untrusted` quoting, and `SensitiveToolPolicy::untrusted_skill_script()` |
| Rust RPC | `libs/rust/platform-rpc/src/internal_tools.rs:409`, `testing.rs:670,748,1006` | `InternalToolClient::read_skill_file` + `FakeInternalTools::with_skill_file` test double preserving HTTP `REFUSAL_TRAILER` semantics (`404`/`409`/`422`) |
| Rust Worker | `services/elitea-worker-rust/src/agents/skills_runtime.rs:576,688,772,850,904,1056`, `src/agents/sensitive_tools.rs:392-429`, `src/agents/graph/code_remote.rs` | `ReadSkillFileTool` & `RunSkillScriptTool`, untrusted HITL confirmation + unattended refusal, activation-keyed receipt reconciliation, artifact hydration + upload + cross-call `SkillArtifactRegistry` reuse |
| Sandbox / Supervisor | `services/elitea-worker-rust/src/sandbox/skill_script.rs:130,338,444,583`, `src/sandbox/kubernetes/mod.rs:154,212`, `src/sandbox/service.rs:84`, `src/protocol/sandbox_grant.rs:211` | `SkillScriptSpec` bounds & canonical digest, Docker hardening plan, pre-upload output security gate, K8s `RuntimeClass: gvisor` PodSpec + deny-all `NetworkPolicy`, and Ed25519 skill-script grant verification |

---

## 2. Changed files

- **Protos & generated Go stubs:**
  - `libs/proto/elitea/runtime/v1/{agent.proto, internal_tool.proto, sandbox.proto}`
  - `libs/proto/gen/go/elitea/runtime/v1/{agent.pb.go, internal_tool.pb.go, internal_tool_grpc.pb.go, sandbox.pb.go}`
  - *(Note: Python proto stubs under `libs/proto/gen/python/` were NOT regenerated on this host because the pinned `grpcio-tools==1.85.1` scratch venv was not present; Go and Rust generated contracts are in sync.)*
- **Rust shared crates:**
  - `libs/rust/agent-runtime/src/{instruction_authority.rs, instruction_authority_tests.rs, toolkits/policy.rs}`
  - `libs/rust/platform-rpc/src/{internal_tools.rs, testing.rs}`
- **Go Main (`services/elitea-main`):**
  - `cmd/elitea-main/{main.go, platform_listener.go}`
  - `internal/api/v2/skills/{handler.go, internal_read.go, internal_read_test.go}`
  - `internal/application/agentexecution/{adhoc.go, input_bundle.go, project_skills.go, skills.go, start.go}`
  - `internal/application/output/{agent_execution.go, agent_execution_output_attachments.go, agent_execution_output_attachments_test.go}`
  - `internal/infra/db/repos/{agent_execution_results.go, agent_execution_results_test.go, project_skills.go, runtime_sql.go, skills_package_files.go}`
  - `internal/transport/internal_listener_allowlist.txt`
  - `internal/transport/internaltoolgrpc/server.go`
  - `internal/transport/runtimegrpc/control/{sandbox_grant.go, sandbox_grant_test.go}`
  - `internal/transport/runtimegrpc/output/server.go`
- **Rust Worker (`services/elitea-worker-rust`):**
  - `Cargo.toml`, `Cargo.lock` (added `zip = { version = "=9.1.3", default-features = false, features = ["deflate"] }`, zero version upgrades)
  - `src/agents/{attachment_tools.rs, events.rs, graph/code_remote.rs, mod.rs, ordinary.rs, protocol.rs, result.rs, sensitive_tools.rs, session.rs, skills_runtime.rs, skills_runtime_tests.rs}`
  - `src/execution/agent_preparation.rs`
  - `src/protocol/{control.rs, sandbox_authority.rs, sandbox_grant.rs, wire.rs}`
  - `src/sandbox/{client.rs, docker_hydration_deadline_tests.rs, docker_preparation_tests.rs, docker_supervisor.rs, kubernetes/mod.rs, mod.rs, request.rs, service.rs, skill_script.rs}`
  - `src/state/postgres_checkpointer_tests.rs`
  - `docs/source-mapping/{README.md, skill-script-gvisor-artifacts-20261204.md}`

---

## 3. Verification results (commands, exact counts, skips)

| Suite / Check | Exact Command | Observed Result |
| --- | --- | --- |
| Go race suite | `go test -race ./internal/api/v2/skills/... ./internal/api/v2/conversations/... ./internal/application/... ./internal/transport/... ./internal/infra/db/repos/... ./cmd/elitea-main/...` | All tested packages `ok`, exit `0` |
| Go `-count=1` package counts | `go test -count=1 -v ...` | `api/v2/skills`: `56 PASS, 10 SKIP, 0 FAIL`; `api/v2/conversations`: `172 PASS, 36 SKIP, 0 FAIL`; `application/agentexecution`: `396 PASS, 0 SKIP, 0 FAIL`; `application/output`: `44 PASS, 0 SKIP, 0 FAIL`; `transport/runtimegrpc/control`: `107 PASS, 3 SKIP, 0 FAIL`; `infra/db/repos`: `574 PASS, 1214 SKIP, 0 FAIL` (PostgreSQL-gated skips without live DB); `cmd/elitea-main`: `241 PASS, 48 SKIP, 0 FAIL` |
| Go static & vuln checks | `go vet ./...` (targeted packages) & `~/go/bin/govulncheck ./...` | `go vet`: exit `0`; `govulncheck`: exit `0` (`0` vulnerabilities affecting code, `1` uncalled module requirement) |
| `libs/rust` clippy + tests | `cargo clippy --offline --locked --manifest-path libs/rust/Cargo.toml -p elitea-agent-runtime -p elitea-platform-rpc --lib --tests -- -D warnings` & `cargo test --offline --locked --manifest-path libs/rust/Cargo.toml -p elitea-agent-runtime -p elitea-platform-rpc --lib` | Clippy: exit `0`; Tests: `elitea-agent-runtime` `1961 passed; 0 failed; 1 ignored`, `elitea-platform-rpc` `4 passed; 0 failed; 0 ignored` |
| Worker clippy & tests (`--features sandbox-supervisor`) | `cargo clippy --offline --locked --features sandbox-supervisor --lib --tests -- -D warnings` & `cargo test --offline --locked --features sandbox-supervisor --lib -- agents::skills_runtime agents::instruction_authority sandbox::skill_script sandbox::kubernetes:: sandbox::docker_supervisor::tests protocol::sandbox_grant` | Clippy: exit `0`; Tests: `87 passed; 0 failed; 9 ignored; 0 measured; 3781 filtered out` (9 ignored require live Docker/K8s cluster) |
| Worker clippy & tests (default features) | `cargo clippy --offline --locked --lib --tests -- -D warnings` & `cargo test --offline --locked --lib -- agents::skills_runtime agents::instruction_authority sandbox::skill_script sandbox::kubernetes:: sandbox::docker_supervisor::tests protocol::sandbox_grant` | Clippy: exit `0`; Tests: `12 passed; 0 failed; 0 ignored; 0 measured; 3456 filtered out` |
| Rust advisories | `cargo deny --offline --all-features check advisories` | `advisories ok` (exit `0`) |
| Helm chart lint & renders | `./deploy/helm/elitea/build-deps.sh && ./deploy/helm/tests/render-sandbox-runtime.sh && bash deploy/helm/tests/render-sandbox-kubernetes.sh` | `sandbox runtime chart: ok`; `Kubernetes sandbox and optional Python preparation rendering checks passed` (exit `0`; `deploy/helm/elitea/charts/` remains gitignored) |

---

## 4. Gate properties (§1): Performance, Durability, Resilience, Security

### Performance

| Mechanism | Source (`path:line`) | Proving Test | Measured Bound / Result |
| --- | --- | --- | --- |
| Bounded Stage 3a read window (`offset_bytes`, `max_bytes <= 65,536`) | `services/elitea-worker-rust/src/agents/skills_runtime.rs:47,576` | `agents::skills_runtime::tests::read_skill_file_enforces_paths_text_only_drift_cap_and_untrusted_framing` | Caps single read slice at `65,536` B; caps hydrated skill package total at `16 MiB` (`:48`) |
| Bounded `run_skill_script` args/stdin/inputs & output summaries | `services/elitea-worker-rust/src/sandbox/skill_script.rs:19-40,130` | `sandbox::skill_script::tests::validates_script_path_and_airgap_flags`, `agents::skills_runtime::tests::run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution` | `<= 32` args (`<= 1 KiB` each), `<= 64 KiB` stdin, `<= 16` input artifacts (`<= 64 MiB`), `timeout 1..=120s`, `<= 4 KiB` stdout / `<= 2 KiB` stderr summary; raw bytes never returned to LLM |
| Bounded output manifest & archive unpacking | `services/elitea-worker-rust/src/sandbox/skill_script.rs:26-37,444,762` | `sandbox::skill_script::tests::output_inspection_refuses_vba_macros_zip_bombs_and_pixel_floods` | `<= 32` files, `<= 25 MiB`/file, `<= 50 MiB` total, depth `<= 4`, path `<= 256` B, ZIP `<= 2048` entries / `<= 100 MiB` unpacked / `<= 200:1` ratio, images `<= 16,384 px` dim / `<= 64 MP` |
| O(1) attachment projection bound without extra DB table | `services/elitea-main/internal/application/output/agent_execution_output_attachments.go:10,51`, `agent_execution_results.go:748,919` | `TestAcceptedOutputAttachments_KeepsValidAndDropsMalformed` | `MaxAgentExecutionOutputAttachments = 32` enforced in both application validation and persistence |

### Durability

| Mechanism | Source (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Activation-keyed deterministic artifact keys & UUIDs | `services/elitea-worker-rust/src/agents/skills_runtime.rs:51-54,904` | `agents::skills_runtime::tests::run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution` | Repeated / crashed call on same `(execution_id, function_call_id, script_path, manifest_sha256)` derives identical `skill-out/<prefix>/<rel_path>` keys and item UUIDs |
| Receipt-cached reconciliation without script re-execution | `services/elitea-worker-rust/src/agents/skills_runtime.rs:1056`, `src/sandbox/docker_supervisor.rs:755` | `agents::skills_runtime::tests::run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution` | Replay against cached/supervisor `output_manifest_sha256` receipt reconciles (`reconciled: true`, `executor.calls == 1`) with `0` duplicate script executions |
| Frozen `manifest_sha256` pinned in skill snapshot & file reads | `services/elitea-main/internal/infra/db/repos/skills_package_files.go:474`, `agentexecution/project_skills.go:486` | `TestInternalSkillFileReadRoute_AuthzMatrixAndManifestVerification`, `agents::skills_runtime::tests::read_skill_file_enforces_paths_text_only_drift_cap_and_untrusted_framing` | Refuses `409 manifest_drift` if live DB manifest differs from the turn's frozen `manifest_sha256` |
| Transactional assistant `OutputAttachments` commit on terminal persistence | `services/elitea-main/internal/infra/db/repos/agent_execution_results.go:748,919` | `TestAcceptedOutputAttachments_KeepsValidAndDropsMalformed`, `TestAgentExecutionResults_*` | Output attachments commit atomically with terminal assistant message group (`PersistResult`) |

### Resilience

| Mechanism | Source (`path:line`) | Proving Test | Measured Result |
| --- | --- | --- | --- |
| Limit & limit+1 validation on paths, args, timeouts, outputs | `services/elitea-worker-rust/src/sandbox/skill_script.rs:130-185,499-560` | `agents::skills_runtime::tests::run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution`, `sandbox::skill_script::tests::validates_script_path_and_airgap_flags` | Refuses 33 args, invalid script prefix (`references/not_script.py`), out-of-range timeouts, and oversized outputs before dispatch/upload |
| Pre-upload output content inspection failure stops all uploads | `services/elitea-worker-rust/src/sandbox/skill_script.rs:444,583`, `src/agents/skills_runtime.rs:850` | `agents::skills_runtime::tests::run_skill_script_blocks_malicious_outputs_before_upload` | Entire `/workspace/out` batch fails before any `PutObject` call (`put_calls == 0`, `collector.snapshot() == []`) |
| Bounded deadline slot acquisition for sandbox execution | `services/elitea-worker-rust/src/agents/graph/code_remote.rs:339-351` | `agents::graph::code_remote` + `sandbox::docker_hydration_deadline_tests` | Enforces `timeout_seconds + 10s` remaining deadline before dispatching sandbox job |

### Security (§3a Proving Matrix)

| Surface | Enforcement (`path:line`) | Proving Test |
| --- | --- | --- |
| Internal `ReadSkillFile` authz matrix & frozen manifest binding | `services/elitea-main/internal/api/v2/skills/internal_read.go:55`, `internaltoolgrpc/server.go:459`, `internal_listener_allowlist.txt:44` | `TestInternalSkillFileReadRoute_AuthzMatrixAndManifestVerification` (owner/member allowed, foreign project/unauthenticated refused, drift `409`, binary refused) |
| Untrusted skill framing & fail-closed HITL / unattended refusal | `libs/rust/agent-runtime/src/instruction_authority.rs:476,585`, `src/agents/sensitive_tools.rs:392`, `src/agents/skills_runtime.rs:470` | `instruction_authority_tests::stage1_hides_disable_model_invocation_and_renders_package_hints`, `agents::skills_runtime::tests::untrusted_skill_script_requires_hitl_and_refuses_unattended` |
| Grant forgery & spec tampering | `services/elitea-main/internal/transport/runtimegrpc/control/sandbox_grant.go:138`, `src/protocol/sandbox_grant.rs:211`, `src/sandbox/service.rs:84` | `TestSandboxGrantSkillScriptSpecBindingAndAirGapValidation`, `sandbox::skill_script::tests::validates_script_path_and_airgap_flags` |
| Air-gap & container / pod hardening | `src/sandbox/skill_script.rs:338` (`SkillScriptDockerPlan`), `src/sandbox/kubernetes/mod.rs:154,212` | `docker_plan_enforces_airgap_ro_skill_noexec_mounts_and_uid_65534`, `skill_script_workload_enforces_gvisor_non_root_65534_ro_mounts_empty_env_and_network_policy` (`--network=none`, K8s `RuntimeClass: gvisor`, deny-all `NetworkPolicy`, `UID/GID 65534`, `readOnlyRootFilesystem`, `cap_drop: ["ALL"]`, `env_empty`) |
| Path traversal, symlink/hardlink, executable & archive/image attacks | `src/sandbox/skill_script.rs:266,286,444,583,740,762` | `output_inspection_refuses_executables_symlinks_hardlinks_and_collisions`, `output_inspection_refuses_vba_macros_zip_bombs_and_pixel_floods`, `read_skill_file_enforces_paths_text_only_drift_cap_and_untrusted_framing` |
| Redaction of sensitive output tokens | `src/sandbox/skill_script.rs:911` (`redact_and_bound_output`) | `run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution` (verifies Bearer `sk-*` redacted to `[REDACTED]`) |

---

## 5. Recovery guarantees (§2)

*(Zero `L` rows across touched components/phases.)*

| Component × Phase | Class | Guarantee & Enforcing Code | Proving Evidence |
| --- | --- | --- | --- |
| Main / Admission (`Start`, frozen skill package projection) | **R** | Skill manifest SHA-256, file inventory, `trust_state`, `disable_model_invocation`, and `argument_hint` freeze once at execution start (`agentexecution/project_skills.go:486`, `start.go:808`) | `TestInternalSkillFileReadRoute_AuthzMatrixAndManifestVerification`, `activation_survives_transcript_loss_and_changed_resume_snapshot` |
| Worker + Main / Stage 3a `read_skill_file` | **I** | Read-only bounded slice lookup pinned strictly to frozen `manifest_sha256` (`skills_package_files.go:474`, `skills_runtime.rs:576`); idempotent on replay and refuses drift | `read_skill_file_enforces_paths_text_only_drift_cap_and_untrusted_framing` |
| Worker / Untrusted skill HITL pause & decision | **R / F** | `SensitiveToolPolicy::untrusted_skill_script()` pauses with explicit context (`skills_runtime.rs:470`); unattended runs fail closed with typed refusal `F` | `untrusted_skill_script_requires_hitl_and_refuses_unattended`, `postgres_instruction_pause_survives_process_replacement` |
| Worker + Sandbox Supervisor + K8s / Script execution | **R / C** | Activation-keyed job dispatch binds canonical `SkillScriptSpec` digest in `JobLedger` and `SignedSandboxJobGrantV1` (`sandbox_grant.rs:211`, `docker_supervisor.rs:755`); terminal supervisor receipt reconciles without re-running | `run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution`, `TestSandboxGrantSkillScriptSpecBindingAndAirGapValidation` |
| Worker / Output inspection & upload (`PutObject`) | **I / F** | Malicious or policy-violating outputs fail typed (`F`, zero uploads); validated outputs upload to deterministic activation-prefixed conversation keys (`skills_runtime.rs:850,904`) idempotently | `run_skill_script_blocks_malicious_outputs_before_upload`, `run_skill_script_uploads_links_reuses_and_reconciles_without_reexecution` |
| Main + PostgreSQL / Assistant message attachment settlement | **R** | `OutputAttachments` validated and committed atomically inside `PersistResult` tx (`agent_execution_results.go:748,919`) | `TestAcceptedOutputAttachments_KeepsValidAndDropsMalformed` |

---

## 6. Pending live rehearsal & acceptance placeholders (`w3a-rehearse`)

Unit, race, fuzz/adversarial input, K8s manifest/Helm render, and mocked supervisor reconciliation checks are verified in this PR. The following live-cluster / real-browser rehearsal items are intentionally tracked as pending acceptance placeholders before merge/release sign-off:

- [ ] **Docker Compose (`verify-profile`) live skill script run:** Build worker/sandbox images containing branch binary hash, execute a multi-file skill producing `.png` + `.csv` + `.pdf`, prove `--network=none` blocks outbound HTTP, `/workspace/skill` rejects writes (`EROFS`), kill Worker mid-flight and confirm supervisor receipt reconciles without script re-execution. *(Stack id, container/image digests, and execution IDs to be recorded here.)*
- [ ] **`kind` Kubernetes (`RuntimeClass: gvisor`) live pod run:** Verify Pod runs on `runtimeClassName: gvisor`, verify default-deny `NetworkPolicy` drops egress, capture real pod JSON & `kubectl describe pod` showing `UID 65534` and `readOnlyRootFilesystem: true`.
- [ ] **Real-browser Playwright / reload acceptance:** Confirm generated attachments appear on the assistant message in `elitea-web`, survive hard browser reload, and can be reused as `input_artifacts` in a follow-up turn's `run_skill_script` call.
- [ ] **Python protobuf codegen follow-up:** Regenerate `libs/proto/gen/python/` in CI or an environment with `grpcio-tools==1.85.1` installed.

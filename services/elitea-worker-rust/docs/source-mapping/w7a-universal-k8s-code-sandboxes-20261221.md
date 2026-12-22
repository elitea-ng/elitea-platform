# Wave 7A — Universal Kubernetes / GKE Autopilot Code Sandboxes, Preparation Profiles, Auto-Rollout & Release Images

Date: 2026-12-21
Branch: `feat/w7a-universal-k8s-code-sandboxes`
Base: `27beed2ff2bc2b2a5ed0e16693889c19f2e11e9a`

## Goal

Unblock declarative activation of all four Code sandbox languages (`python`,
`javascript`, `typescript`, `rust`) and public/mirror package preparation on
Kubernetes clusters including GKE Autopilot (no node pool selectors,
`IfNotPresent` pulls, cold-start scheduling waits, `verify-ca` receipt DB TLS)
as well as GKE Standard, AKS, EKS, and k3s (`nodeSelector`, `tolerations`,
`imagePullSecrets`, `Never` or `IfNotPresent`, `verify-full`).

## Changes

### 1. Release image matrix (`docker-bake.hcl`, `.github/workflows/publish.yml`, `.github/image-scan-exempt.txt`)

- Added `elitea-code-runner` (`services/elitea-code-runner`, target `default`)
  and `elitea-code-runner-rust` (`services/elitea-code-runner`, target
  `rust-runtime`) as multi-arch (`linux/amd64`, `linux/arm64`) release images
  with read-only registry `cache-from`.
- Synchronized all four image list copies in `.github/workflows/publish.yml`
  (`jobs.build`, `jobs.scan`, `jobs.publish-image`, cleanup `IMAGES` array)
  with `expect_type: debian` and `blocking: false`.
- Added documented exemption entries in `.github/image-scan-exempt.txt`.

### 2. Rust Kubernetes sandbox supervisor (`services/elitea-worker-rust/src/sandbox/`)

- `kubernetes/mod.rs`:
  - Added `DEFAULT_STARTUP_TIMEOUT_SECONDS = 180` (bounded `15..=600`).
  - Added exhaustive `ImagePullPolicy` (`IfNotPresent` default | `Never`),
    `TolerationOperator`, `TolerationEffect`, and strict `PodToleration`
    (`validate()` + `to_json()`).
  - Extended `PodPolicy` with `tolerations`, `image_pull_policy`,
    `image_pull_secrets`, and `startup_timeout_seconds`; allowed empty
    `node_selector` and omitted empty `nodeSelector`, `tolerations`, and
    `imagePullSecrets` fields from Pod specs.
  - Extracted `PodPolicy::insert_scheduling` to keep `workload()` concise and
    within `clippy::too_many_lines`.
  - Applied `startup_timeout_seconds` to `activeDeadlineSeconds`, passed
    `image_pull_policy.as_str()` to `code`, `skill-hydrator`, and
    `output-harvester`, and raised `skill_harvester_container` resources to
    Autopilot-compatible `50m`/`64Mi` requests and `250m`/`128Mi` limits.
- `kubernetes/workspace.rs`, `kubernetes/client.rs`, `kubernetes/runtime.rs`,
  `kubernetes/live_tests.rs`, `workspace_run.rs`:
  - Propagated `image_pull_policy` and `startup_timeout` (replacing hardcoded
    1–2 minute waits in `hydrate_skill_script` and runtime waiters).
- `process.rs`:
  - Added `DatabaseSslMode` (`verify-full` default | `verify-ca` | `require`).
    `database_ca_path` is now optional at deserialization time and strictly
    coupled in both `Config::validate()` and `connect_receipts()`: required for
    `verify-full` / `verify-ca`, and forbidden for `require` (`PgSslMode::Require`,
    matching `elitea-worker` / `values-gke.yaml` when no database server CA is
    mounted). `disable` and `prefer` remain rejected.
  - Extended `Backend::Kubernetes` with `#[serde(default)]` `node_selector`,
    `tolerations`, `image_pull_policy`, `image_pull_secrets`, and
    `startup_timeout_seconds`, forwarded through `kubernetes_policy()`.
  - Expanded unit test
    `kubernetes_profile_defaults_for_autopilot_and_validates_database_ssl_mode`
    to verify `verify-full`/`verify-ca` CA enforcement, `require` without CA,
    refusal of `require` with CA, and rejection of `disable`/`prefer`.

### 3. Helm chart auto-rollout & 7-profile declarative Code configuration (`deploy/helm/elitea/`)

- `templates/main/deployment.yaml`: always renders
  `checksum/config` from `templates/main/configmap.yaml` so `main.env` and
  `main.runtime.*` changes automatically roll `elitea-main` Pods.
- `values.yaml`: added `sandboxKubernetes.code` (`enabled: false` default)
  covering cluster policy (`imagePullPolicy`, `imagePullSecrets`,
  `startupTimeoutSeconds`, `nodeSelector`, `tolerations`, `databaseSslMode`,
  `reuseWorkerMaterial`), optional `certManager` issuance, `codeOwnerRequester`,
  `contentOrigin`, `contentStagingSizeMiB`, `contentStagingInitImage`, `deno`,
  `denoNative`, `rust`, and `preparation.{python,javascript,typescript,rust}`.
  - `reuseWorkerMaterial: true` projects only `command-signing-keyring.json`
    and `agent-checkpoint-connection` (as `code-database-url`) from
    `worker.materialSecretName` via Kubernetes `projected.sources[].secret.items`
    (never mounting worker mTLS keys or spool keys), requiring
    `certManager.enabled: true` and `databaseSslMode: require`, and omitting
    `database_ca_path` from rendered profiles. No separate
    `supervisor.materialSecret` or new `ExternalSecret` is needed.
  - `deno.languages` defaults to `[]`, deriving `[python]` when
    `denoNative.enabled=true` and `[python, javascript, typescript]` when
    `denoNative.enabled=false`.
  - Non-Python native profiles (`denoNative`, `rust`,
    `preparation.{javascript,typescript,rust}`) carry object
    `nativePlatform: { os: linux, arch: amd64, abi: gnu }` and
    `workspaceBytes: 536870912`, matching `process.rs` and
    `docker_supervisor.rs` (Python profiles omit both).
- `templates/sandbox/_code-profiles.tpl`, `code-profiles.yaml`,
  `code-certificates.yaml`:
  - Renders ConfigMap `elitea-sandbox-code-profiles` with up to all 7
    profiles (`code-deno.json`, `code-deno-native.json`, `code-rust.json`,
    `code-python-preparation.json`, `code-javascript-preparation.json`,
    `code-typescript-preparation.json`, `code-rust-preparation.json`).
  - Fails closed when `preparation.javascript`/`typescript` is enabled without
    `denoNative`, when `deno.languages` overlaps `denoNative`, when
    `preparation.*` is enabled without `sandboxKubernetes.preparation.enabled`,
    when images lack `@sha256:` digests, when audiences are missing from
    `main.runtime.sandboxAudiences`, or when `certManager.enabled=true` without
    `cert-manager.io/v1` API availability.
  - Emits `code_owner_requester` on execution profiles only (derived from
    `main.runtime.codeOwnerRecovery.mainWorkloadIdentity` when
    `codeOwnerRequester` is empty).
  - Emits cert-manager `Certificate` resources with
    `argocd.argoproj.io/sync-wave: "-5"` (after `certManager/issuers.yaml` in
    `-15` and before the supervisor Deployment in `0`).
- `templates/sandbox/supervisor.yaml`,
  `templates/sandbox/supervisor-networkpolicy.yaml`,
  `templates/worker/networkpolicy.yaml`:
  - Mounts `elitea-sandbox-code-profiles`, adds `checksum/code-profiles`
    rollout annotation, projects cert-manager Certificates when enabled,
    creates per-profile Services and content staging mounts, wires ingress and
    worker egress ports, and preserves the exact `browser-profile.yaml` error
    messages for browser/workspace port and owner collisions.
- `deploy/helm/tests/render-sandbox-code.sh` and
  `.github/workflows/helm-lint.yml`:
  - Added rendering tests covering the 7-profile Autopilot shape (14
    `Certificate`s in sync-wave `-5`, 8 `elitea-sandbox-*` Services, 7 content
    staging mounts, ports `9446..9452`, `code_owner_requester` scoping,
    derived `ELITEA_CODE_SANDBOX_LANGUAGES`), the static AKS/EKS/mirror shape,
    `elitea-main` `checksum/config` drift tracking, and 8 fail-closed refusals.

## Verification

- Release image matrix:
  - `bash scripts/ci/image-matrix.sh --verify` (exit 0; 17 published images)
  - `check-image-users`, `check-image-pins`, `check-cargo-cache-clean` (3/3 each)
  - `docker buildx bake --print` (exit 0)
- Helm (`helm v4.1.0`):
  - `helm lint deploy/helm/elitea` (1 chart linted, 0 failed)
  - Passed: `render-sandbox-code.sh`, `render-browser-sessions.sh`,
    `render-sandbox-kubernetes.sh`, `render-cloud-executor.sh`,
    `render-worker-sandbox.sh`, `render-sync-waves.sh`,
    `render-pod-security.sh` (45 containers), `render-security-context.sh`,
    `render-network-policies.sh`, `render-default-on.sh`.
- Rust (`services/elitea-worker-rust`):
  - `cargo fmt --check` (exit 0)
  - `cargo clippy --locked --offline --all-targets -- -D warnings` (exit 0)
  - `cargo clippy --locked --offline --all-targets --features sandbox-supervisor -- -D warnings` (exit 0)
  - `cargo test --locked --offline --lib --features sandbox-supervisor sandbox::kubernetes` -> 42 passed, 0 failed, 10 ignored
  - `cargo test --locked --offline --lib --features sandbox-supervisor sandbox::process` -> 17 passed, 0 failed
  - `cargo test --locked --offline --lib --features sandbox-supervisor sandbox::material` -> 3 passed, 0 failed
  - `cargo clean` removed 25.5 GiB; zero `target/` directories remain.

### Follow-up Verification (`feat/w7a-supervisor-worker-db-material`)

- Helm (`helm v4.1.0`): `helm lint deploy/helm/elitea` plus 11 scripts passed
  (`render-sandbox-code.sh`, `render-external-secrets.sh`,
  `render-sandbox-kubernetes.sh`, `render-browser-sessions.sh`,
  `render-cloud-executor.sh`, `render-worker-sandbox.sh`,
  `render-sync-waves.sh`, `render-pod-security.sh`,
  `render-security-context.sh`, `render-network-policies.sh`,
  `render-default-on.sh`).
- Rust (`services/elitea-worker-rust`): `cargo fmt --check`,
  `cargo clippy --locked --offline --all-targets -- -D warnings`,
  `cargo clippy --locked --offline --all-targets --features sandbox-supervisor -- -D warnings`,
  `sandbox::process` (`17 passed; 0 failed`),
  `sandbox::kubernetes` (`42 passed; 0 failed; 10 ignored`),
  `sandbox::material` (`3 passed; 0 failed`), `cargo clean` removed 20.0 GiB,
  zero `target/` directories remain.

## Out of Scope / Follow-Ups

- **Platform-wide verified DB TLS (leftover):** `elitea-main`, `llm-gateway`,
  `scheduler`, the `psql` Jobs, `elitea-worker`, and (under opt-in
  `databaseSslMode: require` + `reuseWorkerMaterial: true`)
  `elitea-sandbox-supervisor` all currently connect to PostgreSQL with
  `sslmode=require` (TLS encryption without server CA verification) when no
  database server CA is mounted. Migrating **every** component above to mounted
  DB server CA / verified certificate DB authentication (`verify-ca` or
  `verify-full`) is tracked as a future platform-wide hardening task.
- Downstream cluster activation values live outside this repository and follow
  once this PR publishes an OCI Helm chart and release images.
- Wave 7B: native CPython air-gapped execution for Pipeline `Code` nodes and
  Agent `run_code`.
- Wave 7C: content-addressed cross-script dependency wheel cache and `mirror`
  parity for `prepare_skill_python.py`.
- Not yet tested against a live GKE Autopilot cluster or Argo CD sync (chart
  template rendering and Rust unit tests only).

# Opt-in native Node.js 26 JS/TS Code runtime (Wave 7D)

## Scope & Business Behavior

Adds an opt-in native **Node.js 26** execution and preparation path for JavaScript and TypeScript Code nodes (`sandboxKubernetes.code.jsRuntime: deno | node`, defaulting to `deno` for upgrade safety). Existing `deno` (`deno-native-v2`, `javascript-preparation-v1`), `cargo`, and Pyodide paths remain intact.

Behavior retained from the current Code node contract:

- Executes JS (`.mjs`) and TS (`.ts`, native Node 26 type stripping) modules exporting `default` (value or async function receiving `elitea_state`), populating `globalThis.elitea_state` / `globalThis.alita_state` (and rev-5 `elitea_client` / `alita_client` when broker pipes are enabled).
- Isolates `console.*` output to stderr and emits finite JSON results bounded to `256 KiB` on stdout (or mode `0o600` `/workspace/.elitea-code-result` under rev-5 broker mode).
- Resolves declared `npm:` and `jsr:` (`@jsr/<scope>__<name>`) dependencies strictly from an offline hydrated `node_modules` bundle and reuses the Wave 7C project-scoped dependency cache (`bundle_runtime_kind = "node-26"`), skipping preparation for zero-dependency scripts without an `author_lock`.

Deliberately not ported / hardened:

- No runtime network fetches or lifecycle script execution during preparation (`--ignore-scripts`, `ignore-scripts=true`, `bin-links=false`, cleared environment, strict `.npmrc`).
- No Deno permission layer equivalence claimed inside JS; container isolation (non-root UID `10001`, read-only rootfs, no-egress NetworkPolicy, `runtimeClass`, `podPidsLimit`) remains the security boundary, with `--no-addons --disable-proto=throw` and `module.registerHooks()` providing defense-in-depth.
- Does not retire `/usr/local/bin/deno` or `adapters/deno.lock` in this wave.

## Changed Paths

- **Runner (`services/elitea-code-runner/`):** `Containerfile` (pinned `node:26-trixie-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e AS node-toolchain`, `libatomic1` in `verification`, non-writable `/usr/local/lib/node_modules`), `adapters/{node_bundle,prepare_node_job,hydrate_node_job,node_native,node_prepare_test,node_native_test}.mjs`, `src/execute.rs`, `src/lifecycle.rs`.
- **Main (`services/elitea-main/`):** `internal/infra/storage/{sandbox_native_bundle,sandbox_native_bundle_test,code_prepared_request,code_prepared_request_test}.go`.
- **Worker (`services/elitea-worker-rust/`):** `src/sandbox/{node_dependency_bundle,native_bundle,request,runtime,preparation,dependency_cache,mod}.rs`, `src/sandbox/kubernetes/dependency_content.rs`, `src/agents/graph/code_preparation.rs`, plus `dependencies_manifest: None` on 7 existing test `NativeDependencies` literals (`service.rs`, `docker_compiled_hydration.rs`, `compiled_profile_config_tests.rs`, `compiled_snapshot.rs`, `code_compiled.rs`, `client_compiled_tests.rs`, `docker_supervisor.rs`).
- **Vendored Docker adapter:** `libs/rust/vendor/adk-sandbox/src/workspace/docker_dependency_content.rs` (admit `"node"` alongside `"deno"` and `"cargo"`).
- **Helm (`deploy/helm/`):** `elitea/values.yaml`, `elitea/templates/sandbox/_code-profiles.tpl`, `elitea/templates/worker/configmap-runtime.yaml`, `tests/render-sandbox-code.sh`.

## Cross-Layer Contract

- Execution policy: `node-native-v1`; preparation policy: `node-preparation-v1`; `NativeKind::Node = "node"`.
- `PreparedJob.native_dependencies.dependencies_manifest`: optional canonical sorted unique JSON array string (`1..=64 KiB`, `<= 128` entries, `npm:`/`jsr:`), required only for `kind == "node"`, mutually exclusive with `dependencies_toml`, with `source_sha256 == sha256(dependencies_manifest)`.
- Cargo-style 2-object `native-v2` payload: `record` (`elitea-node-lock.json`, `1..=8 MiB`) + `archive` (`node_modules.tar.gz`, `1..=128 MiB`), `profile` carrying `preparation_image`, `execution_image`, `node_revision` (`26.x.x`), `os`, `arch`, `policy_revision` (no `target` field).

## Review Hardening Summary (Neutral IDs Only)

Clean-context 4-pass review findings were resolved before PR:

- `SEC-01`: Enforce `author_lock` verification on the zero-dependency preparation path.
- `BUG-02`: Admit `"node"` in the Docker dependency transfer guard.
- `SEC-02`, `SEC-07`: Tighten static JS/TS manifest scanner whitespace, regex-prefix, member-access, and private-identifier handling.
- `SEC-03`: Bound buffered pipe input and reject idle/oversized/trailing bytes in the Node broker pipe adapter.
- `BUG-03`: Parse canonical Node manifests without splitting on whitespace inside semver ranges during pre-journal allowlist admission.
- `SEC-04`: Align package-reference grammar validation identically across Node, Go, and Rust.
- `PERF-01`: Replace substring slicing with a hoisted sticky regex during strict JSON number scanning.
- `SEC-05`: Redirect and restore all 14 stdout-writing `console.*` methods to stderr.
- `SEC-06`: Fatal UTF-8 tar header decoding, `fd`+`fstatSync` archive open, root `packages[""]` validation, explicit `--package-lock=true`, lock SHA-256 verification before reusing pre-existing `node_modules`, and 3-way version spec boundary parity.
- `OPS-01`: Reject explicit Node policy revisions when `jsRuntime=deno` in Helm templates and document full component upgrade order (`elitea-main`, Worker, and `elitea-code-runner` image).

## Verification

| Area | Command / Check | Result |
| --- | --- | --- |
| Node adapters | `node@24 --test adapters/node_prepare_test.mjs adapters/node_native_test.mjs` | `12` passed, `0` failed, `0` skipped |
| Code runner Rust | `cargo fmt --all -- --check`, `cargo clippy --offline --all-targets -- -D warnings`, `cargo test --offline --locked` | `0` warnings; `elitea-code-execute` `27/27`, `elitea-code-runner` `44/44` non-`native_finalization`, `elitea-code-rust` `66/66`, `elitea-code-rust-prepare` `24/24` (pre-existing macOS `native_finalization.rs` `killpg` quirk noted; Linux verified in Docker) |
| Go Main storage | `go vet ./internal/infra/storage/...`, `go test -race -count=1 ./internal/infra/storage/...` | All 6 packages passed (`0` failures) |
| Worker Rust | `cargo fmt`, `cargo clippy --offline --lib --tests [--features sandbox-supervisor] -- -D warnings`, `cargo test --offline --lib` | `sandbox::` `125` default / `405` supervisor passed (`66` ignored); `preparation::` `29` default / `30` supervisor passed; `SEC-07` re-verified (`sandbox::dependency_cache::` `10` passed, `0` failed, `cargo clean` done) |
| Supply chain / CI gates | `cargo deny --all-features check advisories`, `check-image-pins.mjs`, `check-numeric-ids.mjs --base origin/main` | `advisories ok`; image pins passed; numeric IDs confirmed post-commit |
| Helm | `helm lint deploy/helm/elitea`, `bash deploy/helm/tests/render-sandbox-code.sh` | `0` chart failures; all render & negative checks passed |

### Live Air-Gapped Node.js 26 Docker E2E Proof

- Image: `elitea-code-runner:w7d-verify` (`sha256:12eadfbcb6715681aebe57fc8d43fff031d4d07375ca7f62fdeb183a02141d5f`, `linux/arm64`, Node `v26.15.1`, `npm 11.21.3`; deleted immediately after proof).
- Container 1 (`prepare_node_job.mjs`): prepared real `npm:yaml@2.8.1` (`PREP_EXIT=0`, `record` `518` bytes, `archive` `153682` bytes, envelope `a92f7edd0b40947dae778d82bab2c7d6a098252a3591b11e0bce733cfcb41a5e`).
- Container 2 (`hydrate_node_job.mjs` + `/usr/local/bin/elitea-code-execute`, `--network=none --read-only --user 10001:10001 --cap-drop=ALL`, `0` preparer runs): executed a TypeScript script using native TS stripping + `npm:yaml@2.8.1` -> stdout `{"revision":1,"result":{"marker":"WAVE_7D_NODE26_E2E_PASSED","label":"cached-ts","sum":42,"node_version":"26.15.1","ro_blocked":true,"http_blocked":true,"undeclared_blocked":true}}`, console noise isolated to stderr.
- Container 3 (zero-dep fast path, air-gapped): stdout `{"revision":1,"result":{"marker":"WAVE_7D_ZERODEP_PASSED","hash_prefix":"c5aecac5f752","npm_blocked":true,"node_version":"26.15.1"}}`, empty stderr.

### Real-Browser Acceptance Status

Per the approved Wave 7 schedule, consolidated real-model stack + real-browser acceptance covering **7S + 7B + 7C + 7D** together runs immediately after Wave 7D merges (no mocks, reload verification, Postgres persistence checks).

## Property Guarantees (§1)

- **Performance:** Hoisted sticky `JSON_NUMBER_RE` (`node_bundle.mjs:49`), zero-copy pipe writes (`node_native.mjs:263`), cross-script cache reuse via `bundle_runtime_kind = "node-26"` (`dependency_cache.rs`, `code_preparation.rs`), zero-dep fast path skips `npm`.
- **Durability:** Immutable atomic publishes (`writeImmutableAtomic`, `O_EXCL` + `fsync` + `linkSync`), crash-resumable preparation marker (`.elitea-native-preparation.json`) and lock-verified hydration resume (`hydrate_node_job.mjs:86-128`), Wave 7C content-addressed storage binding.
- **Resilience:** Explicit bounds on manifest (`64 KiB` / `128` entries), envelope (`128 KiB`), record (`8 MiB`), archive (`128 MiB` compressed / `256 MiB` unpacked / `20,000` entries / depth `24`), pipe buffer (`8 + reply + chunk`), subprocess output (`1 MiB`), and deadlines (exit `124`).
- **Security:** Cleared env, `--no-addons --disable-proto=throw`, `--ignore-scripts`, `bin-links=false`, HTTPS-only registry checks, non-root UID `10001`, 3-way canonical manifest parity, strict tar extraction, and `O_NOFOLLOW` bounded reads.

## Recovery Guarantees (§2)

| Component | Phase | Class | Enforcing Code & Evidence |
| --- | --- | --- | --- |
| Main / Worker | Admission & manifest check | **F — Typed failure** | `code_prepared_request.go:290-407`, `request.rs:516-615`, `dependency_cache.rs:1152-1710` (rejects invalid/ambiguous manifests before dispatch) |
| Worker / Supervisor | Preparation (npm install) | **I — Idempotent retry** | `prepare_node_job.mjs:225-355` (immutable `.elitea-native-preparation.json` marker and content-addressed blobs; Wave 7C cache reuse) |
| Code runner / Supervisor | Hydration | **I — Idempotent retry** | `hydrate_node_job.mjs:86-128` (atomic rename + `elitea-node-lock.json` SHA-256 verification before reusing pre-existing `node_modules`; deadline exit `124`) |
| Code runner | Execution | **F — Typed failure** | `execute.rs`, `node_native.mjs` (non-replayed attempt under existing supervisor lease; rev-5 broker mode persists mode `0o600` `.elitea-code-result`) |
| Helm / Rollout | Mixed-version skew | **F — Typed failure** | `_code-profiles.tpl`, `configmap-runtime.yaml`, `values.yaml` (default `jsRuntime: deno`; old Main/Worker/runner reject `"node"` / `node-native-v1`) |

## Fixture Provenance

Unit/conformance tests use inline synthetic fixtures and Node/Go/Rust cross-language golden JSON vectors. The Docker E2E proof fetched `npm:yaml@2.8.1` live from the public npm registry in Container 1 and executed offline in Containers 2–3.

## Follow-Ups

- Consolidated Wave 7 (`7S + 7B + 7C + 7D`) disposable real-model stack + real-browser acceptance pass after merge.
- Add a Docker-side unit test for `kind == "node"` in `libs/rust/vendor/adk-sandbox/src/workspace/docker_dependency_content.rs`.
- Consider mirror `pathname` prefix validation in `validatePackageLock` and lockfile v2 top-level `dependencies` inspection.
- Run container CVE scanning on the rebuilt `deno-runtime` image (`node:26-trixie-slim` + `libatomic1`) and run `node_native_test.mjs` inside the Node 26 image in CI.
- Retire `/usr/local/bin/deno` and `adapters/deno.lock` in a later wave once `cpython` and `node` become defaults.

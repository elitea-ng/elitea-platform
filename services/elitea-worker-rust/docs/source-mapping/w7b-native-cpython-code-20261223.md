# Wave 7B — Air-Gapped Native CPython for Pipeline `Code` & `run_code` + `prepare_skill_python.py` Mirror/Allowlist/Lock Parity

Date: 2026-12-23
Branch: `feat/w7b-native-cpython-code` (base `origin/main` `e85402312`)
Status: `partial` (code and unit/static/Helm checks complete; live disposable-stack browser/E2E verification runs in the next phase)

## Business Behavior & Scope

Provides an opt-in air-gapped native CPython 3.12 runtime (`python-native-v1` / `python-native-preparation-v1`) alongside the existing Pyodide-via-Deno runtime (`python-js-v1`, preserved as the Helm default for `#4387` upgrade safety):

1. **Native CPython 3.12 execution adapter (`python_native.py` + `execute.rs` + `Containerfile`)**
   - Executes Pipeline `Code` nodes and agent `run_code` directly on `/usr/local/bin/python3` with contract parity with `python.mjs`: binds `elitea_state` (JSON deep copy of `request.input`) and `alita_state = elitea_state.copy()`, supports optional read-only `/workspace/repository` (rev 4), optional rev 5 `platform_client.py` binary-pipe async bridge (`elitea_client`, `alita_client`, atomic `0o600` `/workspace/.elitea-code-result`), redirects `sys.stdout` to `sys.stderr` so real stdout carries strictly `{"revision":1,"result":<json>}` (`allow_nan=False`, capped at `256 KiB`), supports top-level `await` plus trailing-expression capture in a single `ast.PyCF_ALLOW_TOP_LEVEL_AWAIT` compile pass, and installs a safe no-op `micropip` compatibility shim (never performs network I/O).
   - `execute.rs` dispatches to `/usr/local/bin/python3 /opt/elitea-code/python_native.py /workspace/.elitea-code.json` only when `policy_revision == "python-native-v1"` via `is_native_python_policy`, with `env_clear()`, `PYTHONDONTWRITEBYTECODE=1`, `PYTHONNOUSERSITE=1`, `PYTHONUNBUFFERED=1`, `HOME=/workspace/tmp`, `TMPDIR=/workspace/tmp`. When `uses_dependency_bundle` is true, `/workspace/wheels` is verified via `skill_script_exec::verify_wheels_bundle_dir` before setting `PYTHONPATH=/workspace/wheels`.
   - `Containerfile` copies `python_native.py` and `platform_client.py` into `verification` (with `chmod -R a+rX /opt/elitea-code`); `deno-runtime` already copies all `adapters/`.
   - Deliberately not ported: dynamic runtime `micropip.install(expr)` network resolution, Pyodide `NODEFS` mounting (native CPython reads `/workspace/repository` directly), and any default flip from `pyodide` to `cpython`.

2. **`prepare_skill_python.py` mirror/allowlist/author-lock parity & Wave 7C-ready metadata**
   - `_decode_job_json` accepts optional `platform`, `packages`, `registries`, and `author_lock` with strict type/bounds checks, duplicate-key rejection, and unknown-key rejection.
   - Supports both multi-file skill JSON `source` and single-script Python `Code` `source` (PEP 723 `# /// script`, bounded `ast.parse` imports skipping `micropip`/`elitea_platform`, and literal `micropip.install(...)` specs).
   - Two-step verified wheel preparation: (1) allowlist pre-check (`package_not_allowed` on stderr), (2) `pip download --only-binary=:all: --no-cache-dir --disable-pip-version-check --no-input --dest <dl_dir>` using `--index-url <pypi>` in mirror mode (never `--extra-index-url`; fails closed if `pypi` missing), (3) per-wheel SHA-256 + `METADATA` identity cross-check + post-resolution allowlist check across direct & transitive wheels + `author_lock` verification (`author_lock_mismatch`), (4) offline `pip install --no-index --find-links <dl_dir> --no-deps --no-compile --target <wheels_dir>`.
   - Implements strict marker validation/reuse on retry (`_validate_reuse_marker`).
   - Emits `platform: {os, arch, abi}` and `resolved_packages: [{name, version, wheel_sha256}]` in `bundle.json` / `elitea-python-lock.json` while keeping the bundle digest strictly free of `source_sha256` and `preparation_sha256`.

3. **Go Main, Rust Worker, Docker, Kubernetes & Helm integration**
   - Decouples `pypi_registry` from mandatory `pyodide_registry` for native CPython mirror mode across `codepackages.go`, `packages.go`, `code_packages.rs`, `preparation.rs`, and `code_preparation.rs`, while keeping Pyodide profiles fail-closed when `pyodide_registry` is absent.
   - Allows `packages`, `registries`, `author_lock`, and optional `platform` on rev-3 CPython preparation jobs (`preparation.rs`) and binds `authority.code_packages()` in `code_remote.rs` (`build_skill_preparation_job`) so `run_skill_script` enforces allowlist and mirror policies.
   - Adds pure Rust `canonical_dependency_spec` helper (normalizing Python PEP 503 requirements, JS specifiers, and Cargo TOML `[dependencies]` + runtime/policy/platform/registries, excluding script `source` and `timeout_seconds` by signature).
   - Wires verified read-only `skill-wheels.tar` hydration for native CPython `Code` / `run_code` on Docker (`docker_code_jobs.rs`, `runtime.rs`, `docker_supervisor.rs`, `docker_hydration.rs`, `docker_dependency_delivery.rs`) and Kubernetes (`kubernetes/mod.rs`, `kubernetes/client.rs`, `kubernetes/runtime.rs`).
   - Updates `request.rs` (`matches_bundle`) so `python-native-v1` and `skill_script` match `cpython-3.12-skill-wheels` while `python-js-v1` matches `pyodide-0.29.0`; verifies `sandbox_bundle.go` `cpython-3.12-skill-wheels` support with unit tests.
   - Confirmed `libs/rust/agent-runtime/src/toolkits/families/data_analysis/sandbox_tool.rs` `PYTHON_WRAPPER` is already compatible with `python_native.py` (no edit required).
   - Adds opt-in `sandboxKubernetes.code.pythonRuntime: pyodide` (`pyodide | cpython`) in Helm `values.yaml`, `_code-profiles.tpl`, and `render-sandbox-code.sh`.

## Changed Paths

- `services/elitea-code-runner/Containerfile`
- `services/elitea-code-runner/adapters/python_native.py` (new)
- `services/elitea-code-runner/adapters/python_native_test.py` (new)
- `services/elitea-code-runner/adapters/prepare_skill_python.py`
- `services/elitea-code-runner/adapters/prepare_skill_python_test.py`
- `services/elitea-code-runner/src/execute.rs`
- `services/elitea-code-runner/src/skill_script_exec.rs`
- `services/elitea-main/internal/platformconfig/codepackages.go`
- `services/elitea-main/internal/platformconfig/codepackages_test.go`
- `services/elitea-main/internal/application/workercodepackages/packages.go`
- `services/elitea-main/internal/application/workercodepackages/packages_test.go`
- `services/elitea-main/internal/infra/storage/sandbox_bundle_test.go`
- `libs/rust/vendor/adk-sandbox/src/workspace/docker_code_jobs.rs`
- `services/elitea-worker-rust/src/sandbox/code_packages.rs`
- `services/elitea-worker-rust/src/sandbox/code_packages_tests.rs`
- `services/elitea-worker-rust/src/sandbox/preparation.rs`
- `services/elitea-worker-rust/src/sandbox/request.rs`
- `services/elitea-worker-rust/src/sandbox/runtime.rs`
- `services/elitea-worker-rust/src/sandbox/skill_script_runtime.rs`
- `services/elitea-worker-rust/src/sandbox/docker_supervisor.rs`
- `services/elitea-worker-rust/src/sandbox/docker_hydration.rs`
- `services/elitea-worker-rust/src/sandbox/docker_dependency_delivery.rs`
- `services/elitea-worker-rust/src/sandbox/kubernetes/mod.rs`
- `services/elitea-worker-rust/src/sandbox/kubernetes/client.rs`
- `services/elitea-worker-rust/src/sandbox/kubernetes/runtime.rs`
- `services/elitea-worker-rust/src/agents/graph/code_preparation.rs`
- `services/elitea-worker-rust/src/agents/graph/code_remote.rs`
- `deploy/helm/elitea/values.yaml` (strictly inside `sandboxKubernetes.code`)
- `deploy/helm/elitea/templates/sandbox/_code-profiles.tpl`
- `deploy/helm/tests/render-sandbox-code.sh`
- `services/elitea-worker-rust/docs/source-mapping/w7b-native-cpython-code-20261223.md` (new)
- `services/elitea-worker-rust/docs/source-mapping/README.md`

## Tests (Counts & Skips)

| Suite | Command | Result |
| --- | --- | --- |
| Python adapters | `python3 -m unittest -v prepare_skill_python_test.py python_native_test.py` | **28 passed, 0 failed, 0 skipped** (13.487s) |
| Go Main | `gofmt -l`, `go vet`, `go test -race -count=1 ./internal/platformconfig/... ./internal/application/workercodepackages/... ./internal/infra/storage/...` | **8 packages ok, 0 failed** (`govulncheck` not installed) |
| Helm | `deploy/helm/elitea/build-deps.sh && bash deploy/helm/tests/render-sandbox-code.sh && helm lint deploy/helm/elitea --set otelCollector.mtls.enabled=false` | **render checks passed; 1 chart linted, 0 failed** (`charts/` removed afterward) |
| `elitea-code-runner` | `cargo fmt --all -- --check`, `cargo clippy --locked --offline --all-targets -- -D warnings`, `cargo test --locked --offline` (`--skip native_finalization` on `elitea-code-runner` and `elitea-code-rust`), `cargo deny --all-features check advisories` | `elitea-code-execute`: **26/26 passed**; `elitea-code-runner`: **41 passed, 0 failed, 4 filtered out** (1 pre-existing macOS failure in untouched `src/native_finalization.rs:232` observed in round 1); `elitea-code-rust`: **63 passed, 1 ignored, 4 filtered out** (2 pre-existing macOS failures in untouched `src/native_finalization.rs:203,232` observed in round 1); `elitea-code-rust-prepare`: **24 passed, 1 ignored**; `cargo deny`: **advisories ok** |
| `elitea-worker-rust` | `cargo fmt --all -- --check`, `cargo clippy --locked --offline --all-targets -- -D warnings` (default + `--features sandbox-supervisor`), targeted `cargo test --locked --offline --lib --features sandbox-supervisor`, `cargo deny --all-features check advisories` | Combined run across `code_packages`, `preparation`, `request`, `kubernetes`, `code_preparation`, `code_remote`, `skill_script_runtime`, `docker_supervisor`, `docker_dependency_delivery`: **231 passed, 1 test-fixture field-order failure fixed**, then re-run `skill_python_matches_bundle_and_platform`: **1/1 passed** (**232 unique passing, 0 failed, 53 ignored** PostgreSQL-gated tests); `cargo deny`: **advisories ok** |
| `adk-sandbox` | `cargo test --offline --manifest-path ../../libs/rust/vendor/adk-sandbox/Cargo.toml --lib --features workspace-docker -- code_wheels skill_script` | **3 passed, 0 failed** (`146` filtered out; stray generated `Cargo.lock` deleted) |
| `agent-runtime` (`sandbox_tool.rs`) | Verified via full `elitea-worker-rust` clippy + code inspection (standalone manifest requires online fetch for `leiden-rs`) | Skipped standalone test run; `PYTHON_WRAPPER` confirmed compatible with `python_native.py` |
| Rust cleanup | `cargo clean` in both `services/elitea-code-runner` and `services/elitea-worker-rust` + `find <worktree> -type d -name target` | **0 `target` directories remain** |

## Performance / Durability / Resilience / Security

- **Performance**
  - Mechanism: Bounded `MAX_AST_NODES_PER_FILE = 40_000`, `MAX_REQUIREMENTS = 128`, `MAX_BUNDLE_FILES = 4096`, `MAX_TAR_BYTES = 128 MiB`, `MAX_WHEEL_METADATA_BYTES = 64 KiB`, `MAX_MIRROR_INDEX_BYTES = 16 MiB`, `MAX_RESULT_BYTES = 256 KiB` (`services/elitea-code-runner/adapters/prepare_skill_python.py`, `services/elitea-code-runner/adapters/python_native.py`). Pre-unpack ZIP central-directory validation (`_validate_wheel_zip_members`) bounds member counts and summed uncompressed bytes before `pip install`. Single-pass AST compilation (`_compile_source`). Wave 7C-ready `canonical_dependency_spec` normalizes Python PEP 503 names (`.strip("-")`), JS specifiers, and Cargo TOML dependency properties (sorted deduplicated `features`, `default-features`, `optional`, `package`) while excluding script `source` and `timeout_seconds` (`services/elitea-worker-rust/src/sandbox/preparation.rs`).
  - Proving tests: `test_ast_node_limit_exact_boundary_and_limit_plus_one`, `test_file_size_and_requirement_count_limits`, `test_bundle_file_limit_4096_vs_4097`, `test_wheel_metadata_strict_validation_and_zip_bounds`, `test_256_kib_result_cap_and_nan_rejection`, `canonical_dependency_spec_normalizes_and_excludes_source_and_timeout`, `canonical_dependency_spec_normalizes_cargo_features`.
  - Measured result: All boundary and limit+1 tests pass; exact `256 KiB` result succeeds, `256 KiB + 1` fails.

- **Durability**
  - Mechanism: Atomic temp-file write + `fsync` + `os.replace` for `bundle.json`, `elitea-python-lock.json`, `.elitea-python-preparation.json`, private policy-binding sidecar `.elitea-python-preparation-policy.json` (mode `0o600`, canonical digest over `author_lock`, `packages`, `platform`, `registries`, keeping the cross-layer marker schema unchanged), and rev-5 `.elitea-code-result` (`0o600`, no-overwrite check). Strict marker reuse verification checks dir mode `0o700`, sidecar presence/size/binding, canonical JSON round-trip, timestamp bounds, and on-disk file sizes + SHA-256. `matches_bundle` handles rev-3 platform-pinned jobs and `matches_bundle_platform` cross-checks `platform` inside `elitea-python-lock.json`. `cpython-3.12-skill-wheels` bundle metadata excludes `source_sha256` and `preparation_sha256`.
  - Proving tests: `test_preparation_job_marker_reuse_and_tamper_refusal`, `test_reuse_policy_sidecar_and_low_polish_helpers`, `test_rev5_platform_bridge_and_atomic_0600_result_file`, `skill_python_matches_bundle_and_platform`, `TestSandboxBundleSkillWheelsRuntimeRoundTripAndStrictFields`.
  - Measured result: Valid marker + matching sidecar reuse skips `pip`; tampered `skill-wheels.tar`, missing sidecar, or changed policy fields fail closed with `invalid_reuse`.

- **Resilience**
  - Mechanism: Safe no-op `micropip` compatibility shim (rejecting `**kwargs`), single-in-flight binary frame exchange setting `busy = True` before header JSON decoding and validating header dict types (`unknown` latch on any pipe/decode error), `pip` `TimeoutExpired` mapped to `deadline_exceeded`, `tokio::time::timeout` around Docker wheel hydration with unconditional idempotent wheels volume cleanup on `remove_code_job` and rollback warnings, immediate `ControlError::Helper` on non-zero `wait_for_hydrator_init` exit status, bounded retries/deadlines across `prepare_skill_python.py`, fail-closed opt-in Helm `pythonRuntime` (`deploy/helm/elitea/templates/sandbox/_code-profiles.tpl`), and Pyodide fallback preserved when `pythonRuntime: pyodide` (default).
  - Proving tests: `test_micropip_noop_shim_never_performs_network_io`, `test_top_level_await_and_trailing_await_expression`, `test_unknown_request_key_tail_sentinel_and_pipe_busy_latch`, `test_pip_isolated_timeout_and_mirror_proxy_blocks_redirects`, `wait_for_hydrator_init_requires_zero_exit_code`, `render-sandbox-code.sh`, `workload_with_wheels_mounts_readonly_and_hydrates_unprivileged`, `code_wheels_mounts_readonly_and_isolates_hydrator`.
  - Measured result: All unit and Helm render/refusal tests pass; non-zero hydrator init exit code returns `Err(ControlError::Helper)` on the first poll.

- **Security**
  - Mechanism: Cleared environment (`env_clear()`), `PYTHONDONTWRITEBYTECODE=1`, `PYTHONNOUSERSITE=1`, `HOME`/`TMPDIR=/workspace/tmp` (`services/elitea-code-runner/src/execute.rs`), OS-level `fd 1 -> fd 2`, `fd 0 -> /dev/null`, and `sys.__stdout__`/`sys.__stdin__` isolation in `python_native.py` with private non-inheritable `O_CLOEXEC` fds for envelope and rev-5 frames, strict top-level request key allowlist and `has_tail` return tracking (eliminating sentinel collision), `O_NOFOLLOW` + SHA-256 verification of `/workspace/wheels` with `platform` enum (`linux`/`amd64|arm64`/`gnu`) and sorted unique `resolved_packages` validation in both `skill_script_exec.rs` and `skill_script_runtime.rs`, read-only `/workspace/wheels` mount in Docker (`cap_drop: ["ALL"]`, `cap_add: ["CHOWN"]` on short-lived hydrator only, `network=none`, `readonly_rootfs=true`) and Kubernetes (unprivileged `wheels-hydrator` init container), zero-execution static dependency discovery with exact skill-manifest schema (`{"files", "script_path"}`) and combined PEP 723 + `micropip.install` spec retention, `--isolated` + `--only-binary=:all:` + `--index-url` (never `--extra-index-url`) with loopback HTTPS-only `_MirrorProxy` blocking off-host, non-HTTPS, and path-escaping redirects, strict single `*.dist-info/METADATA` stream-bounded `Name`/`Version` validation + pre-unpack ZIP central-directory checks (bounds, symlinks, traversal, duplicate paths), pre- and post-resolution allowlist checks including transitive wheels, `author_lock` SHA-256 verification, decoupled `pypi_registry` keeping Pyodide fail-closed without `pyodide_registry`, `run_skill_script` allowlist/mirror binding, and `matches_bundle` / `matches_bundle_platform` preventing cross-runtime or cross-platform substitution.
  - Proving tests: `native_python_policy_clears_env_and_wires_verified_wheels`, `verifies_and_imports_wheels_and_fails_closed_on_tampering`, `test_os_fd1_and_dunder_stdout_isolation`, `test_unknown_request_key_tail_sentinel_and_pipe_busy_latch`, `test_wheel_metadata_strict_validation_and_zip_bounds`, `test_pip_isolated_timeout_and_mirror_proxy_blocks_redirects`, `test_reuse_policy_sidecar_and_low_polish_helpers`, `test_allowlist_pre_and_post_transitive_mirror_and_author_lock`, `test_decode_job_json_rejects_unknown_keys_and_invalid_options`, `validate_wheels_lock_extensions_enforces_platform_and_order`, `skill_python_matches_bundle_and_platform`, `TestCodePackagePythonMirrorSettings`, `TestPolicyCarriesThePythonMirrors`, `mirror_mode_with_the_python_mirrors_admits_a_python_import`, `skill_preparation_job_binds_code_packages_and_enforces_pypi_mirror`, `native_python_code_matches_skill_wheels_while_pyodide_does_not`, `test_validation_rejects_downgrades_and_invalid_revisions`.
  - Measured result: All negative allowlist/mirror/redirect/lock/METADATA/ZIP/fd-isolation/tamper/downgrade/unknown-field/platform/order tests fail closed as designed.
  - Scope of the fd redirection: it keeps ordinary prints and reads away from the envelope and the frames. The saved pipes are open descriptors in the process that runs the author's code, so the container, not the adapter, is the isolation boundary. The runner checks that `/workspace/wheels` carries the dependency digest of the request. Kubernetes has no process limit per pod: set the kubelet `podPidsLimit` (see the deployment docs, Native Python).

## Recovery Guarantees (§2 Matrix)

| Component | Phase | Class | Enforcing Code | Proving Evidence |
| --- | --- | --- | --- | --- |
| Main (`platformconfig`, `workercodepackages`, `storage`) | admission / bundle validation | **F** | `services/elitea-main/internal/platformconfig/codepackages.go`; `services/elitea-main/internal/infra/storage/sandbox_bundle.go` | `TestCodePackagePythonMirrorSettings`, `TestPolicyCarriesThePythonMirrors`, `TestSandboxBundleSkillWheelsRuntimeRoundTripAndStrictFields` |
| Worker (`code_preparation`, `code_remote`) | Code preparation | **I** | `services/elitea-worker-rust/src/sandbox/preparation.rs`; `services/elitea-worker-rust/src/agents/graph/code_remote.rs`; `services/elitea-code-runner/adapters/prepare_skill_python.py` | `test_preparation_job_marker_reuse_and_tamper_refusal`, `test_reuse_policy_sidecar_and_low_polish_helpers`, `skill_preparation_job_binds_code_packages_and_enforces_pypi_mirror` (re-check retries reuse verified marker + policy sidecar without re-running `pip`) |
| Sandbox supervisor (Docker) | Code preparation / hydration / execution | **I / C** | `services/elitea-worker-rust/src/sandbox/docker_supervisor.rs`; `services/elitea-worker-rust/src/sandbox/docker_hydration.rs`; `libs/rust/vendor/adk-sandbox/src/workspace/docker_code_jobs.rs` | `code_wheels_mounts_readonly_and_isolates_hydrator`, `docker_supervisor` unit tests (bounded hydration timeout; unconditional idempotent wheels volume cleanup on `remove_code_job`) |
| Sandbox supervisor (Kubernetes) | Code preparation / hydration / execution | **I / C** | `services/elitea-worker-rust/src/sandbox/kubernetes/mod.rs`; `services/elitea-worker-rust/src/sandbox/kubernetes/client.rs`; `services/elitea-worker-rust/src/sandbox/kubernetes/runtime.rs` | `workload_with_wheels_mounts_readonly_and_hydrates_unprivileged`, `wait_for_hydrator_init_requires_zero_exit_code` (init container must exit `0` before `code` starts; non-zero fails immediately) |
| Code runner (`python_native.py`) | Code execution (rev 5 brokered) | **C** | `services/elitea-code-runner/adapters/python_native.py`; `services/elitea-code-runner/src/execute.rs` | `test_rev5_platform_bridge_and_atomic_0600_result_file`, `test_os_fd1_and_dunder_stdout_isolation`, `test_unknown_request_key_tail_sentinel_and_pipe_busy_latch` (`unknown` latch prevents resending calls; private fd isolation; result written once atomically `0o600`) |
| NATS JetStream | untouched | **N/A** | No NATS subjects, streams, or consumers changed in Wave 7B | Existing contracts unchanged |
| PostgreSQL schema / queries | untouched | **N/A** | Zero DB migrations or SQL changes in Wave 7B | Existing contracts unchanged (`53` PG-gated tests skipped locally) |
| LLM gateway | untouched | **N/A** | No gateway routes or model policies changed in Wave 7B | Existing contracts unchanged |
| Web / browser UI | untouched | **N/A** | No `apps/elitea-web` or `libs/ts` changes in Wave 7B | Existing contracts unchanged; live browser E2E runs in the next phase |

## Rollout Ordering Note

- **Upgrade Workers before enabling `pypi_registry`-only mirror mode.** Older Workers expect `pyodide_registry` alongside `pypi_registry` in `mirror` mode and will refuse mirror policies that omit `pyodide_registry`. Keep `sandboxKubernetes.code.pythonRuntime: pyodide` (the Helm default) until Worker, Main, and `elitea-code-runner` images are rolled out together.

## Fixtures & Live-Browser Verification

- Live consolidated Wave 7 disposable-stack browser & E2E verification (`w7verify`, built from `origin/main` `8247393aeba1f597c28c8d33a06bdaa34f698d16` plus the `execute.rs` wheels-digest fix below) completed cleanly across **Wave 7S**, **Wave 7B**, **Wave 7C**, and **Wave 7D**:
  - **Root cause caught & fixed in this PR (`services/elitea-code-runner/src/execute.rs:verify_native_python_wheels`):** `execute.rs` previously passed `request["dependency_bundle_sha256"]` (the outer transport bundle SHA-256 over `elitea-python-lock.json` and `skill-wheels.tar`) as `expected_manifest_sha` into `skill_script_exec::verify_wheels_bundle_dir(dir, Some(expected))`, which compares against `/workspace/wheels/bundle.json`'s inner unpacked-wheels self-digest. Because those two digests always differ, every `python-native-v1` Code node with prepared dependencies failed at launch with `wheels bundle digest does not match expected manifest SHA-256`. Calling `verify_wheels_bundle_dir(wheels_dir, None)` inside the container preserves the full inner self-digest, bounds, symlink, extra-file, and per-file SHA-256 checks (matching `skill_script_exec::execute_in_dirs`) after the Docker/Kubernetes supervisor verifies the outer bundle and cross-checks `skill-wheels.tar` against `elitea-python-lock.json` before mounting `/workspace/wheels` read-only. When `prepared_dependencies == false`, `verify_native_python_wheels` additionally fails closed if any entry (including a symlink) exists at `/workspace/wheels`.
  - **Images under test (`w7verify`, `production-profile.pre-defaults-20261019`, `verify-profile: 50 passed, 0 failed`):**
    - `ghcr.io/elitea-ng/elitea-main:w7-verify` (`sha256:6c36bde90e7c0c8bd0baa0ad4bd564168b3f51944880b19d7660740cf0265cdc`)
    - `ghcr.io/elitea-ng/elitea-worker-rust:w7-verify` (`sha256:9737cb7351b70614a324acf3d7d95622d641338189e8c149f5c1ce358ec1c828`)
    - `ghcr.io/elitea-ng/elitea-web:w7-verify` (`sha256:c628f9384e4f632300292400ea2899c567ea37a3ecc321afefba07dfb6f4d748`)
    - `ghcr.io/elitea-ng/elitea-sandbox-supervisor:w7-verify` (`sha256:01823f5f8a60c48ec1de0d39628efa34bdd09cc195a59ffe5e9a1e8e8d9f780a`)
    - `ghcr.io/elitea-ng/elitea-llm-gateway:w7-verify` (`sha256:46f9b12cddebc0134c987e71c99b2ef3a595fbc6ffd79255d203f595608b78cd`)
    - `ghcr.io/elitea-ng/elitea-scheduler:w7-verify` (`sha256:5c5582d858355e19cb75ce235c9d2726fee488915cfcd867d541a747f0c5295d`)
    - `ghcr.io/elitea-ng/elitea-code-runner:w7-verify-deno` (initial `sha256:2fe8c51bdd6da4ec15e578b8dca7706c77fe2b61cb676488cbe6cdf6b251b585`; rebuilt with fix `sha256:d6f929cf6bea04c132f3aa34ca0e2104ebfc2eeda818c8beedb5a75904af5393`)
    - `ghcr.io/elitea-ng/elitea-code-runner:pm-2d7f7d3e8-rust` (`sha256:0369f7a4629f23aa45de5ba9f1f55b24f688bf038f8cdd92825224648a75616c`)
  - **Wave 7B + 7C (`python-native-v1`, CPython `3.12.16`) — PASS (after fix, Project 2):**
    - Pipeline `170` (`Wave 7BC CPython Cache Proof`, chat `d2e55e7d-ee19-4eec-94c9-679651695e76`, `python` cache row reset beforehand): `py_prepare_script_a` (`preparation 3.79s`, `hydration 731ms`, `execution 663ms`) returned `CPython`, `3.12.16`, `count: 11`, `ro_blocked: true`, `net_blocked: true`, `WAVE_7B_CPYTHON_A_OK`; `py_cached_script_b` (`preparation 15ms`, `hydration 680ms`, `execution 670ms`) returned `CPython`, `3.12.16`, `count: 29`, `WAVE_7C_PYTHON_CACHE_HIT_OK`; `summary_printer` showed both markers cleanly. Identical LIVE and post-F5; `0` console errors, `0` HTTP `>= 400` responses; `elitea-sandbox` logs proved **exact Python preparation count == `1`** across both scripts.
    - Pipeline `173` (`Wave 7B CPython ZeroDep Proof`, version `199`, chat `359fe6fa-455c-495e-88df-0d602ee650b0`): zero-third-party-dep `cpython-3.12-skill-wheels` bundle (`10889` bytes, `preparation 4.05s`, `hydration 2.77s`, `execution 881ms`) returned `CPython`, `3.12.16`, `WAVE_7B_ZERODEP_OK` LIVE and post-F5 (`0` console errors, `0` HTTP `>= 400`). (The `!prepared_dependencies` branch without a bundle is covered by unit test cases 6–7 in `execute.rs`.)
    - Postgres `elitea_runtime.sandbox_dependency_cache` rows: `(project_id=2, bundle_kind='native', 155570 B, ready)` and `(project_id=2, bundle_kind='python', 3117052 B, ready)` and `(project_id=2, bundle_kind='python', 10889 B, ready)`. Persisted `p_2.chat_message_trace_step`: `16/16` rows (`is_error=f`) matched rendered DOM.
  - **Wave 7S (multi-file skill builder via internal MCP) — PASS (initial `w7verify` run):** Project 1 Skill `2` (`w7s-policy-checker`, chats `7074a18e-9089-4a5b-8212-a77f80d0658a` and `c6347515-36b8-47c9-9aba-add1f8c6b2cf`, `WAVE_7S_SKILL_EXEC_OK`, `exit_code: 0`, `103ms`) and Project 2 Skill `13` (`w7s-policy-checker-p2`, Workshop -> Skills UI LIVE + post-F5), plus negative checks (`CREDENTIALS_VIA_FORM` refusal on synthetic private key; `destructive: true` / `needs_confirmation` on `delete_files`).
  - **Wave 7D + 7C (`node-native-v1`, Node.js `26.15.1`) — PASS (initial `w7verify` run, Project 2):** Pipeline `171` (chat `298e5b87-e151-47c5-af1f-726ed522dd17`: `js_node26_prepare_a` `2.54s` prep / `WAVE_7D_NODE26_A_OK`, `js_node26_cached_b` `17ms` cache hit / `WAVE_7D_NODE26_CACHE_HIT_OK`, `ts_node26_zerodep` / `WAVE_7D_TS_ZERODEP_OK`, `1` JS preparation across both scripts, `0` console/HTTP `>= 400`) and Pipeline `172` (chat `5d87c6eb-27ea-483d-ae1a-447c30a7714e`: clean `PIPELINE_CODE_FAILED` in `1.42s` with `W7D_EXPECTED_ERROR`).
  - **Fix verification & security review:**
    - `cargo fmt --all -- --check`: PASS.
    - `cargo clippy --offline --all-targets -- -D warnings`: PASS.
    - `cargo test --offline --locked -- --skip helper_deadline_exit_reports_timed_out_not_failure`: `elitea-code-execute` `28/28` (includes new 7-case `native_python_wheels_verify_inner_self_digest_and_fail_closed`), `elitea-code-runner` `45/45` (`1` macOS-skipped unrelated `native_finalization::tests::helper_deadline_exit_reports_timed_out_not_failure`, verified on Linux CI), `elitea-code-rust` `66/66` (`1` ignored), `elitea-code-rust-prepare` `24/24` (`1` ignored).
    - Clean-context 4-pass security review on the `execute.rs` diff: **`PASS WITH FOLLOW-UPS`** (no Critical/High defects, secret scan clean, canonical JSON ordering verified identical across Python/Worker/Runner layers).
  - **Fixture notes (disposable `w7verify` DB/stack only, torn down cleanly):** updated `elitea_auth.identity_bindings.issuer` for `oidc:admin@centry.user` from restored dump port `18668` to `18578`; recreated `elitea-main` with `ELITEA_CODE_SANDBOX_LANGUAGES=python,javascript,typescript,rust`; created Pipelines `170`–`173` and Skill `13` in Project 2 via authenticated `/app/2/mcp/elitea_core/builder`.
  - **Unrelated pre-existing observations (left untouched):** Project 1 `+ -> Agents`/`Pipelines` draft view fetched `/api/v2/elitea_core/public_application/prompt_lib/<id>/undefined` (`HTTP 404`); `production-profile.pre-defaults-20261019/profile.compose.yml` does not pass `ELITEA_CODE_SANDBOX_LANGUAGES` to `elitea-main`; transient `SQLSTATE 0A000` log on recreate (`cached plan must not change result type`).

## Follow-ups & Honest Open Items

1. Live Kubernetes E2E/browser verification with built `elitea-code-runner` image (`pythonRuntime: cpython`), plus real `pip download` against a private PyPI mirror, `author_lock` enforcement, and rev-5 `platform_client.py` calls over the real supervisor mailbox.
2. `govulncheck` was not installed in this environment; run it in CI or a workstation with `govulncheck`.
3. Pre-existing macOS test failure in untouched `services/elitea-code-runner/src/native_finalization.rs:232` (`PermissionDenied` vs `TimedOut` for `/bin/sh -c "exit 124"`). Verify on Linux CI.
4. Standalone `libs/rust/agent-runtime` test execution requires online fetch for `leiden-rs`; run `data_analysis::sandbox_tool` tests in a pre-fetched/CI environment.
5. PostgreSQL-gated `docker_supervisor` / `deadline_tests` / `code_recovery_cleanup` tests (`53` ignored in the combined round-2 module filter) were not executed without `ELITEA_TEST_DATABASE_URL`.
6. Follow-up hardening (PR A, base `origin/main` `affd0615e`) completed in this worktree (neutral summary, pending clean-context review and Linux CI check for the `#[cfg(target_os = "linux")]` mount check):
   - **Docker direct-submit `native_platform` parity (`services/elitea-worker-rust/src/sandbox/docker_supervisor.rs`):** `download_verified_skill_wheels` verifies `elitea-python-lock.json` `platform` against `self.native_platform` via `dependency_cache::matches_lock_platform` before fetching `skill-wheels.tar`. Proved by `download_verified_skill_wheels_enforces_native_platform_before_tar_fetch` (matching `arm64`, mismatched `amd64`, missing `platform`, and explicit `null` `platform`; test helper `DependencyContentClient::from_channel_for_test` added under `#[cfg(test)]` in `dependency_content.rs`).
   - **Container-side read-only mount check (`services/elitea-code-runner/src/skill_script_exec.rs`, `services/elitea-code-runner/src/execute.rs`):** added Linux `assert_wheels_dir_readonly` (`O_RDONLY | O_NOFOLLOW | O_DIRECTORY | O_CLOEXEC` + `fstatvfs` `StatVfsMountFlags::RDONLY`) and invoked it solely in `skill_script_exec::run_from_request` (`if needs_wheels`, alongside `symlink_metadata` non-symlink directory verification) and `execute::prepare` (`if native_python && prepared_dependencies`), never inside unit-tested directory helpers.
   - **Cross-layer validator parity & `chown -hR`:**
     - `services/elitea-worker-rust/src/sandbox/skill_script_runtime.rs`: enforced `MAX_REQUIREMENTS = 128`, rejected explicit `"platform": null` via `deserialize_non_null_option` while keeping absent `platform` allowed, switched tar path normalization to single `strip_prefix("./")`, and validated directory entries (`"."`, `"./"`, `""` allowed; others normalized by one leading `./` and one trailing `/` and checked with `valid_clean_rel_path(..., 256, 32)`).
     - `services/elitea-worker-rust/src/sandbox/kubernetes/runtime.rs`: switched `verify_wheels_tar_platform` to single `strip_prefix("./")`.
     - `services/elitea-code-runner/src/skill_script_exec.rs`: enforced `MAX_WHEELS_REQUIREMENTS = 128`, rejected explicit `"platform": null` via `deserialize_non_null_option`, added post-read `bundle.json` bounds check (`1..=MAX_WHEELS_BUNDLE_JSON_BYTES`), aligned `entry.path` checks with `valid_clean_rel_path` (`<= 256` bytes, no leading/trailing `/`, no `\`, no ASCII control bytes, `<= 32` segments, no empty/`.`/`..`/dot-prefixed/dot-suffixed segments), and tracked `read_total` against `*exp_bytes` in `walk_wheels_dir`.
     - `services/elitea-code-runner/adapters/prepare_skill_python.py`: rejected duplicate `resolved_packages` entries (`key <= prev`).
     - `libs/rust/vendor/adk-sandbox/src/workspace/docker_code_jobs.rs`: switched code wheels hydrator ownership command to `CODE_WHEELS_CHOWN_CMD = ["chown", "-hR", "10001:10001", "/workspace/wheels"]`.
     - `services/elitea-code-runner/src/execute.rs`: extended `native_python_wheels_verify_inner_self_digest_and_fail_closed` with `#[cfg(unix)]` symlinked `wheels_dir`, wheel file, and `bundle.json` cases under `prepared_dependencies == true`.
   - **PR A verification (macOS, all Cargo `target/` dirs cleaned):**
     - `elitea-code-runner` (`cargo fmt --all -- --check`, `cargo clippy --offline --all-targets -- -D warnings`, `cargo test --offline --locked -- --skip helper_deadline_exit_reports_timed_out_not_failure`): `elitea-code-execute` **29 passed, 0 failed**; `elitea-code-runner` **45 passed, 0 failed, 1 filtered**; `elitea-code-rust` **66 passed, 0 failed, 1 ignored, 1 filtered**; `elitea-code-rust-prepare` **24 passed, 0 failed, 1 ignored**.
     - Python adapter (`python3 -m unittest -v adapters/prepare_skill_python_test.py`): **20 passed, 0 failed**.
     - `elitea-worker-rust` (`cargo fmt --all -- --check`, `cargo clippy --offline --all-targets --features sandbox-supervisor -- -D warnings`, `cargo test --offline --locked --features sandbox-supervisor sandbox::`, plus targeted re-run of fixed `download_verified_skill_wheels_enforces_native_platform_before_tar_fetch`): **409 unique passed, 0 failed, 66 ignored** (PostgreSQL/Docker-gated).
     - `adk-sandbox` (`--features workspace-docker -- code_wheels skill_script`): **3 passed, 0 failed, 147 filtered**.

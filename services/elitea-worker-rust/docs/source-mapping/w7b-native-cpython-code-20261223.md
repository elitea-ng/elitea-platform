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
| Python adapters | `python3 -m unittest -v prepare_skill_python_test.py python_native_test.py` | **22 passed, 0 failed, 0 skipped** |
| Go Main | `gofmt -l`, `go vet`, `go test -race -count=1 ./internal/platformconfig/... ./internal/application/workercodepackages/... ./internal/infra/storage/...` | **8 packages ok, 0 failed** (`govulncheck` not installed) |
| Helm | `deploy/helm/elitea/build-deps.sh && bash deploy/helm/tests/render-sandbox-code.sh && helm lint deploy/helm/elitea ... --set otelCollector.mtls.enabled=false` | **render checks passed; 1 chart linted, 0 failed** (`charts/` removed afterward) |
| `elitea-code-runner` | `cargo fmt --all -- --check`, `cargo clippy --locked --offline --all-targets -- -D warnings`, `cargo test --locked --offline`, `cargo deny --all-features check advisories` | `elitea-code-execute`: **26/26 passed**; `elitea-code-runner`: **44 passed, 1 pre-existing macOS failure** in untouched `src/native_finalization.rs:232` (`PermissionDenied` vs `TimedOut`); `elitea-code-rust`: **65 passed, 2 pre-existing macOS failures** in untouched `src/native_finalization.rs:203,232`, **1 ignored** (network Cargo test); `elitea-code-rust-prepare`: **24 passed, 1 ignored** (network Cargo test); `cargo deny`: **advisories ok** |
| `elitea-worker-rust` | `cargo fmt --all -- --check`, `cargo clippy --locked --offline --all-targets -- -D warnings` (default + `--features sandbox-supervisor`), targeted `cargo test --locked --offline --lib --features sandbox-supervisor`, `cargo deny --all-features check advisories` | First batch (`code_packages`, `preparation`, `request`, `kubernetes::tests`, `code_preparation`, `code_remote`): **136 passed, 1 failed** (fixed whitespace normalization in `canonical_dependency_spec`), then `sandbox::preparation` re-run: **21/21 passed**; second batch (`skill_script_runtime`, `docker_supervisor`, `docker_dependency_delivery`): **54 passed, 0 failed, 43 ignored** (PostgreSQL-gated); `cargo deny`: **advisories ok** |
| `adk-sandbox` | `cargo test --offline --manifest-path ../../libs/rust/vendor/adk-sandbox/Cargo.toml --lib --features workspace-docker -- code_wheels skill_script` | **3 passed, 0 failed** (`146` filtered out; stray generated `Cargo.lock` deleted) |
| `agent-runtime` (`sandbox_tool.rs`) | Verified via full `elitea-worker-rust` clippy + code inspection (standalone manifest requires online fetch for `leiden-rs`) | Skipped standalone test run; `PYTHON_WRAPPER` confirmed compatible with `python_native.py` |
| Rust cleanup | `cargo clean` in both `services/elitea-code-runner` (241.1 MiB) and `services/elitea-worker-rust` (29.4 GiB) + `find <worktree> -type d -name target` | **0 `target` directories remain** |

## Performance / Durability / Resilience / Security

- **Performance**
  - Mechanism: Bounded `MAX_AST_NODES_PER_FILE = 40_000`, `MAX_REQUIREMENTS = 128`, `MAX_BUNDLE_FILES = 4096`, `MAX_TAR_BYTES = 128 MiB`, `MAX_RESULT_BYTES = 256 KiB` (`services/elitea-code-runner/adapters/prepare_skill_python.py:29-37`, `services/elitea-code-runner/adapters/python_native.py:22-28`). Single-pass AST compilation (`_compile_source`, `python_native.py:263`). Wave 7C-ready `canonical_dependency_spec` excludes script `source` and `timeout_seconds` (`services/elitea-worker-rust/src/sandbox/preparation.rs:50`).
  - Proving tests: `test_ast_node_limit_exact_boundary_and_limit_plus_one`, `test_file_size_and_requirement_count_limits`, `test_bundle_file_limit_4096_vs_4097`, `test_256_kib_result_cap_and_nan_rejection`, `canonical_dependency_spec_normalizes_and_excludes_source_and_timeout`.
  - Measured result: All boundary and limit+1 tests pass; exact `256 KiB` result succeeds, `256 KiB + 1` fails.

- **Durability**
  - Mechanism: Atomic temp-file write + `fsync` + `os.replace` for `bundle.json`, `elitea-python-lock.json`, `.elitea-python-preparation.json`, and rev-5 `.elitea-code-result` (`0o600`, no-overwrite check at `python_native.py:293`). Strict marker reuse verification checks dir mode `0o700`, canonical JSON round-trip, timestamp bounds, and on-disk file sizes + SHA-256 (`prepare_skill_python.py:1343`). `cpython-3.12-skill-wheels` bundle metadata excludes `source_sha256` and `preparation_sha256` (`services/elitea-main/internal/infra/storage/sandbox_bundle_test.go`).
  - Proving tests: `test_preparation_job_marker_reuse_and_tamper_refusal`, `test_rev5_platform_bridge_and_atomic_0600_result_file`, `TestSandboxBundleSkillWheelsRuntimeRoundTripAndStrictFields`.
  - Measured result: Valid marker reuse skips `pip`; tampered `skill-wheels.tar` fails closed with `invalid_reuse`.

- **Resilience**
  - Mechanism: Safe no-op `micropip` compatibility shim (`python_native.py:233`), single-in-flight binary frame exchange with sequence matching and `unknown` latch on any pipe/reply error (`python_native.py:182`), bounded retries/deadlines across `prepare_skill_python.py` and `docker_hydration.rs` / `kubernetes/client.rs`, fail-closed opt-in Helm `pythonRuntime` (`deploy/helm/elitea/templates/sandbox/_code-profiles.tpl`), and Pyodide fallback preserved when `pythonRuntime: pyodide` (default).
  - Proving tests: `test_micropip_noop_shim_never_performs_network_io`, `test_top_level_await_and_trailing_await_expression`, `render-sandbox-code.sh` (default `pyodide`, opt-in `cpython`, invalid `pypy` refusal), `workload_with_wheels_mounts_readonly_and_hydrates_unprivileged`, `code_wheels_mounts_readonly_and_isolates_hydrator`.
  - Measured result: All unit and Helm render/refusal tests pass.

- **Security**
  - Mechanism: Cleared environment (`env_clear()`), `PYTHONDONTWRITEBYTECODE=1`, `PYTHONNOUSERSITE=1`, `HOME`/`TMPDIR=/workspace/tmp` (`services/elitea-code-runner/src/execute.rs:24`), `O_NOFOLLOW` + SHA-256 verification of `/workspace/wheels` via `skill_script_exec::verify_wheels_bundle_dir` (`src/skill_script_exec.rs:406`), read-only `/workspace/wheels` mount in Docker (`docker_code_jobs.rs:717`, `cap_drop: ["ALL"]`, `cap_add: ["CHOWN"]` on short-lived hydrator only, `network=none`, `readonly_rootfs=true`) and Kubernetes (`kubernetes/mod.rs:353`, unprivileged `wheels-hydrator` init container), zero-execution static dependency discovery with `--only-binary=:all:` and `--index-url` (never `--extra-index-url`), pre- and post-resolution allowlist checks including transitive wheels (`admit_requirements` `prepare_skill_python.py:351`, `admit_resolved_packages` `prepare_skill_python.py:368`), `author_lock` SHA-256 verification (`check_author_lock` `prepare_skill_python.py:381`), decoupled `pypi_registry` keeping Pyodide fail-closed without `pyodide_registry` (`codepackages.go:115,258`, `code_packages.rs`), `run_skill_script` allowlist/mirror binding (`code_remote.rs:903`), and `matches_bundle` preventing cross-runtime bundle substitution (`request.rs:264`).
  - Proving tests: `native_python_policy_clears_env_and_wires_verified_wheels`, `verifies_and_imports_wheels_and_fails_closed_on_tampering`, `test_allowlist_pre_and_post_transitive_mirror_and_author_lock`, `test_decode_job_json_rejects_unknown_keys_and_invalid_options`, `TestCodePackagePythonMirrorSettings`, `TestPolicyCarriesThePythonMirrors`, `mirror_mode_with_the_python_mirrors_admits_a_python_import`, `skill_preparation_job_binds_code_packages_and_enforces_pypi_mirror`, `native_python_code_matches_skill_wheels_while_pyodide_does_not`, `test_validation_rejects_downgrades_and_invalid_revisions`.
  - Measured result: All negative allowlist/mirror/lock/tamper/downgrade/unknown-field tests fail closed as designed.

## Recovery Guarantees (§2 Matrix)

| Component | Phase | Class | Enforcing Code | Proving Evidence |
| --- | --- | --- | --- | --- |
| Main (`platformconfig`, `workercodepackages`, `storage`) | admission / bundle validation | **F** | `services/elitea-main/internal/platformconfig/codepackages.go:115,258`; `services/elitea-main/internal/infra/storage/sandbox_bundle.go` | `TestCodePackagePythonMirrorSettings`, `TestPolicyCarriesThePythonMirrors`, `TestSandboxBundleSkillWheelsRuntimeRoundTripAndStrictFields` |
| Worker (`code_preparation`, `code_remote`) | Code preparation | **I** | `services/elitea-worker-rust/src/sandbox/preparation.rs:50`; `services/elitea-worker-rust/src/agents/graph/code_remote.rs:903`; `services/elitea-code-runner/adapters/prepare_skill_python.py:1343` | `test_preparation_job_marker_reuse_and_tamper_refusal`, `skill_preparation_job_binds_code_packages_and_enforces_pypi_mirror` (re-check retries reuse verified marker without re-running `pip`) |
| Sandbox supervisor (Docker) | Code preparation / hydration / execution | **I / C** | `services/elitea-worker-rust/src/sandbox/docker_supervisor.rs:843,914`; `services/elitea-worker-rust/src/sandbox/docker_hydration.rs`; `libs/rust/vendor/adk-sandbox/src/workspace/docker_code_jobs.rs:717` | `code_wheels_mounts_readonly_and_isolates_hydrator`, `docker_supervisor` unit tests (atomic wheel volume hydration before dispatch; existing container observed, never recreated) |
| Sandbox supervisor (Kubernetes) | Code preparation / hydration / execution | **I / C** | `services/elitea-worker-rust/src/sandbox/kubernetes/mod.rs:353`; `services/elitea-worker-rust/src/sandbox/kubernetes/client.rs:417`; `services/elitea-worker-rust/src/sandbox/kubernetes/runtime.rs:389` | `workload_with_wheels_mounts_readonly_and_hydrates_unprivileged` (init container completes before `code` starts; `init_done` short-circuits replay) |
| Code runner (`python_native.py`) | Code execution (rev 5 brokered) | **C** | `services/elitea-code-runner/adapters/python_native.py:182,293`; `services/elitea-code-runner/src/execute.rs:24` | `test_rev5_platform_bridge_and_atomic_0600_result_file` (`unknown` latch prevents resending calls; result written once atomically `0o600`) |

## Fixtures & Live-Browser Verification

- No live disposable-stack browser or E2E verification was executed in this wave. Real-browser/E2E verification of native CPython Pipeline `Code`, `run_code`, `run_skill_script`, and mirror/allowlist enforcement on a disposable stack (Docker + Kubernetes) runs in the next phase.
- All tests above used local in-process fixtures and fakes (no mocks in production code paths).

## Follow-ups & Honest Open Items

1. Live disposable-stack Docker and Kubernetes E2E/browser verification with built `elitea-code-runner` image (`pythonRuntime: cpython`), including real `pip download` against a private PyPI mirror, `author_lock` enforcement, and rev-5 `platform_client.py` calls over the real supervisor mailbox.
2. `govulncheck` was not installed in this environment; run it in CI or a workstation with `govulncheck`.
3. Two pre-existing macOS test failures in untouched `services/elitea-code-runner/src/native_finalization.rs:203,232` (`PermissionDenied` vs `TimedOut` for `/bin/sh -c "exit 124"`). Should be verified on Linux CI.
4. Standalone `libs/rust/agent-runtime` test execution requires online fetch for `leiden-rs`; run `data_analysis::sandbox_tool` tests in a pre-fetched/CI environment.
5. PostgreSQL-gated `docker_supervisor` / `deadline_tests` / `code_recovery_cleanup` tests (`43` ignored) were not executed without `ELITEA_TEST_DATABASE_URL`.
6. Wave 7C will consume `canonical_dependency_spec`, `platform`, and `resolved_packages` to wire shared content-addressed dependency caching across Code nodes and skills.

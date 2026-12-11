# Vendored crates

## `leiden-rs/` — leiden-rs 0.8.1

Leiden community detection (ADR-0026 decision 6), shared since ADR-0027.
Nothing calls it directly: `elitea-graph-algos` (`leiden::partition`) is
its one caller, and the engines reach it through that crate — DeepWiki's
Phase 3 through `graph::clustering::LeidenPartitioner`.

**Why vendored.** It is a single-author crate whose repository is on
gitcode, not GitHub. A copy in this tree cannot change or disappear under
us, and every change to it is a reviewed diff.

| | |
| --- | --- |
| Source | `https://static.crates.io/crates/leiden-rs/leiden-rs-0.8.1.crate` |
| Archive SHA-256 | `c7bbf4703fdbd25078c1842083c8f4e5551ed118a9d00342e309fee0bea46d42` (equals the crates.io index `cksum`) |
| Upstream commit | `fad950eea78feab2c9a839c93986edc3ac8d716f` (`.cargo_vcs_info.json`), `https://gitcode.com/lileeei/leiden-rs` |
| Tree digest | `7091c5ac7ad29c0012244bfc4de7a145dd52f3f22306744ed3356035be15dec6` (79 files; command below) |
| Licence | `MIT OR Apache-2.0`; both texts are in the directory (`LICENSE-MIT`, `LICENSE-APACHE`) |
| Changes | One: the archive's `Cargo.lock` is removed. Every other file is the archive's, byte for byte. The repository's root `.gitignore` ignores `bin/`, so `src/bin/leiden-cli.rs` is added with `git add -f`; keep it, or `diff -r` and the tree digest fail. |

**Verify** (from `libs/rust`).

```bash
curl -sL https://static.crates.io/crates/leiden-rs/leiden-rs-0.8.1.crate -o /tmp/l.crate
shasum -a 256 /tmp/l.crate                       # the archive SHA-256 above
tar xzf /tmp/l.crate -C /tmp && rm /tmp/leiden-rs-0.8.1/Cargo.lock
diff -r /tmp/leiden-rs-0.8.1 vendor/leiden-rs    # no output
(cd vendor/leiden-rs && find . -type f | LC_ALL=C sort | xargs shasum -a 256) | shasum -a 256
```

**Why no `Cargo.lock`.** The archive's lockfile pins 139 packages, most of
them dev-dependencies and optional features this build never compiles.
GitHub's dependency graph reads every `Cargo.lock` in the repository, so it
raised alerts for code that does not ship. Cargo ignores the lockfile of a
path dependency (each consuming service's `Cargo.lock` resolves the
crate's dependencies), so removing it changes nothing in the build.

**How it is built.** A path dependency with `default-features = false`:
no `cli` (clap), no `rayon` (the algorithm runs on one thread, so a seed
gives one result on every machine), no `gryf`. It pulls `rand` 0.9,
`rustc-hash` 2 and `thiserror` 2; `Cargo.lock` pins them. The crate is not
a workspace member (`libs/rust/Cargo.toml` excludes `vendor`), so its own tests, benches and dev-dependencies are not
built or resolved. `vendor/rustfmt.toml` stops `cargo fmt --all` (which
also formats path dependencies) from rewriting it.

**Review (2026-10-05).**

- `unsafe`: none. `src/lib.rs` has `#![deny(unsafe_code)]` and no file
  contains an `unsafe` block. The engine's own `unsafe_code = "forbid"`
  is unaffected: the lint table applies per crate.
- Used: `GraphDataBuilder` (CSR build, undirected; a self-loop counts twice
  in the degree, as in igraph), `Leiden::run`,
  `Leiden::run_with_initial_partition`, `QualityType::RBConfiguration`
  (`Σ_c [e_c − γ·K_c²/(4m)]`, the same objective as leidenalg's
  `RBConfigurationVertexPartition`). Read: `leiden.rs`, `algorithm.rs`
  (local moving, refinement, aggregation), `quality.rs`, `partition.rs`,
  `graph/`.
- Randomness: `StdRng::seed_from_u64(seed)`; the OS generator is used only
  when no seed is given, and the engine always gives one.
- I/O, network, environment, threads: none in the paths used. The unused
  modules (Infomap, LFR and other generators, metrics, multiplex, label
  propagation, fluid communities, WASM, CLI) compile but are never called.

Updating: replace the directory with the new archive's contents, remove
its `Cargo.lock`, update
the table and the review, and re-run the Phase 3 gate
(`parity/compare_phase3.py`).

## `adk-agent/`, `adk-runner/`, `adk-sandbox/` — ADK 2.3.0 runtime extensions

Patched copies of three published adk-rust 2.3.0 crates, moved here from
`services/elitea-worker-rust/vendor/` (ADR-0029 decision 2, stage 2) so every
consumer of `elitea-agent-runtime` builds the same patched adk: the worker and
this workspace both apply them through `[patch.crates-io]`, and a future
desktop host must do the same (a library cannot carry a patch for its
consumers). Keep the exact version (`=2.3.0`) in every manifest that patches
them; `cargo tree -i adk-agent` must show the path source, never the registry.

**The compile-time guard.** `elitea-agent-runtime` names three patched-only
builders (`LlmAgentBuilder::retain_prepared_history`,
`LlmAgentBuilder::steering_source`, `Runner::with_session_event_refresh`) in
three `const _` items in `src/lib.rs`
that are part of every build, not a test. A host that depends on the runtime
but forgets the `[patch.crates-io]` lines resolves the registry 2.3.0 crates,
which have none of them, so its build fails with "no function or
associated item named ..." in `elitea-agent-runtime` rather than running the
unpatched agent loop. Keep those constants when the patches change; remove
them only with the patches.

These packages preserve the published ADK 2.3.0 dependency graph.
History extensions change `adk-agent/src/llm_agent.rs`, `adk-runner/src/runner.rs` and `adk-runner/src/context.rs`.
The optional sandbox supervisor extension changes `adk-sandbox/src/workspace/docker.rs` and adds
`docker_code_jobs.rs` with opt-in real-container tests in `docker_live_tests.rs`.
Its receipt check admits the runner's optional `signal` field (the signal that
ended the program, #2381) and still refuses any other unknown field.
Each package includes the upstream Apache 2.0 license.

Upstream repository: https://github.com/zavora-ai/adk-rust

Published source commit: `7dd31e2571e0e50ee5039b3edcec1150c106bcc6`.

| Package | Published archive SHA-256 |
| --- | --- |
| adk-agent 2.3.0 | `24e216ce9361811c6f9737aaca0a71bc84bd5f78f6ea855c8ea0f3a561181f8d` |
| adk-sandbox 2.3.0 | `670b384da20cb6e0adcc0f3acd3b93d57fdfdeb24264dd8f7ed1a361794d58a5` |
| adk-runner 2.3.0 | `f359e6760f53e27d35d70a15b469eb4401341e6a96897d564262f59524b597ad` |

`retain_prepared_history` lets the agent retain history prepared by successful model callbacks.
Its default is false. Elitea enables it when its durable compaction callbacks own prepared history.

`tool_call_confirmation` (ADR-0034, the cloud executor) adds an argument-aware
confirmation check to `LlmAgentBuilder`: a `ToolCallConfirmation` asked, in the
pre-dispatch confirmation pass, for a call the name-based
`ToolConfirmationPolicy` does not already confirm. A call it confirms interrupts
exactly as a policy-confirmed one does, and a recorded decision for that call id
and argument fingerprint answers it. 2.3.0 added a live `ToolConfirmationHandler`
inside the tool executor; the check is asked there too, so a run with a handler
cannot skip it. Unset, nothing changes. The worker uses it
to ask before a destructive `run_command` of a cloud workspace.

`steering_source` (steering during execution) adds a `SteeringSource` to
`LlmAgentBuilder`. The loop asks it at each safe point: after the tool results
of a step are in the history and before the next model request. Each returned
`Content` (role `user`) is appended to the history, so the next request, its
`before_model` callbacks (the model checkpoint among them) and every later step
see it. The source never fails the turn. Unset, nothing changes. The cloud
worker takes messages through `ClaimSteeringMessages`; the desktop takes them
from the turn's local queue.

`ToolExecutionStrategy::Auto` keeps the model's order across writes (#1213):
only a run of adjacent read-only, concurrency-safe calls overlaps, and any other
call runs alone in its place. The published crate partitions the whole step and
runs every safe call first (2.3.0 still does), so a read listed after a write
ran before it and read the old file. The desktop runs local tools under `Auto`; the regression is
`d0::tests::a_read_after_a_write_in_one_step_runs_after_it`.

`with_session_event_refresh` reloads the session view after each persisted event.
Its default is false. Elitea enables it to use its durable active-history projection.
All stream fragments still reach the caller. Partial fragments do not accumulate in the refreshed session.
Storage failures stop execution instead of silently using an obsolete session view.

`with_session_event_refresher` (FU-287, `adk-runner/src/runner.rs`) lets a host serve
that refreshed view itself. A `SessionEventRefresh` object replaces the full
`SessionService::get` on the refresh path only; its events must equal what the full
read would return. The Worker implements it over the `PostgreSQL` session service so
a refresh reads only the rows appended since the last one. Unset (the default, and
every other session service), the runner re-reads the whole session exactly as before.
Both refresh call sites (the main loop and the transfer loop) pass the hook.

`with_unanswered_tool_calls_kept` (`adk-runner/src/runner.rs`, `context.rs`)
keeps every function call in the conversation history, answered or not, as
2.2.0 did. 2.3.0 drops a call with no result from the model history once a
later user turn exists (`close_interrupted_tool_calls`). The worker resumes a
paused call (a confirmation decision, an `ask_user` answer) by starting a run
whose user event is the decision marker, and its replay adapters need the
paused call in that request to replay it exactly; `replay_history` closes
abandoned calls itself at the provider boundary. Its default is false;
`NativeAgentInvocation::start` enables it for every worker run.

`adk-agent/src/llm_agent.rs` puts the request and response snapshots (`llm_request`, the
`gcp.vertex.agent.llm_request` / `llm_response` metadata) on model events only when
`RunConfig::record_payloads` is set; upstream 2.3.0 always does. Each snapshot repeats the
history before it, so a stored run grew with the square of its length (a desktop session
store reached 2 GB, over 95% of it these copies). The tracing span's request payload is
serialized only when the span is enabled. Elitea leaves recording off; the regression is
`step_limit::tests::the_step_limit_end_is_adks_own_and_a_continue_resumes_the_session`.
Upstream's `tests/streaming_test.rs` expects the snapshot on the terminal chunk and needs
`record_payloads` to be run against this copy.

These extensions do not replace the ADK execution loop or implement another summarizer.
The initial session snapshot remains allocated by the native mutable session.
The retention tests do not prove a process RSS bound.

For an ADK upgrade, compare both modified files with these published sources.
Run the worker history, recovery, interruption, and stream delivery tests.
Remove these extensions when upstream supplies equivalent verified behavior.


The sandbox extension adds an explicit non-root offline Code-job policy with finite
CPU/memory limits, no extra swap, a PID limit, read-only root, restricted temporary
mounts, and no added capabilities. It bounds combined decoded output to 1 MiB,
fails on stream/input errors, terminates containers on command failure/timeout,
attempts cleanup after preparation failure, and retains session handles on removal
failure. Shell file-write destinations are arguments, not interpolated commands.
Code-job image snapshots are rejected because tmpfs contents are not captured.

This dependency is optional under `sandbox-supervisor`; the default worker does
not gain Docker access. The upstream in-memory session map is not a durable job
registry. Caller cancellation, lost create acknowledgements, supervisor restart,
persistent receipts, and Kubernetes execution still require supervisor ownership
and integration tests before production admission.


Named Code jobs carry a validated opaque identity and request fingerprint as
Docker metadata. Concurrent creation is arbitrated by Docker's unique name
constraint. A recreated client can observe an existing workload without
repopulating a session or rerunning code. Existing names require reconciliation;
fingerprint mismatch fails. Failed named preparation retains the container/name
for reconciliation after termination. Durable terminal receipts and supervisor
authorization remain required; absence of a container alone never proves that
execution did not happen.


Compiled Code profiles explicitly opt into executable workspace tmpfs through
`with_code_compilation`, which requires the existing finite resource policy.
Default Code workspaces now explicitly specify `noexec`; `/tmp` remains `noexec`
for both profiles. The supervisor binds allowed languages to the image/policy
and keeps Rust-only compilation profiles separate from interpreted profiles.
This is deployment-owned configuration, never a flag supplied by user code.

The Docker extension exposes its configured Code timeout through
`code_job_timeout`. Supervisor admission rejects prepared requests that exceed
this deployment bound before ledger reservation or runtime creation.

The Code job identity also supports an immutable persisted runtime binding.
Docker observations reject a replacement container ID, even when its name and labels match.
The supervisor stores this binding before dispatch in agentstate migration 0008.

## `zavora-slide/`, `zavora-slide-render/`, `zavora-slide-pdf/` — zavora-slide 0.1.1 with three patches

Patched copies of three published crates (ADR-0032 Risks and decision 5), applied
through `[patch.crates-io]` in `libs/rust/Cargo.toml` and
`services/elitea-worker-rust/Cargo.toml`. Only `elitea-office-core` names them
(through `zavora-slide`); the exact `=0.1.1` pins and the isolation test that
reads the lock are unchanged, because the patched crates keep their version.
The desktop host does not link them (no `toolkit-office`).

| Crate | Archive SHA-256 (crates.io) | Upstream commit |
| --- | --- | --- |
| zavora-slide 0.1.1 | `16dd3c2289cc7b520b53f4f7158fedf58cf242371145841686401fd6ee3fa7a8` | `82e407a9bc10f33f7e41b73b188092fa33b62973` (`crates/zavora-slide`) |
| zavora-slide-render 0.1.1 | `897be0dd207ce289a43f3e9497a084f9bdc6f30cad1672b22fa18e25359647a6` | see its `.cargo_vcs_info.json` |
| zavora-slide-pdf 0.1.1 | `25c5d8cd4ff4c3e74815b22dee18cbe308e081eeafe5bc045a5eb277a6b8847d` | see its `.cargo_vcs_info.json` |

Licence: `MIT OR Apache-2.0` (their `Cargo.toml`). Each archive's `Cargo.lock` and
`.cargo-ok` are removed (as for leiden-rs: cargo ignores a path dependency's
lockfile, and GitHub's dependency graph would raise alerts for dependencies that
do not ship); every other file is the archive's, byte for byte, except the files
below.

| File | Change | Why |
| --- | --- | --- |
| `zavora-slide-render/src/lib.rs`, `zavora-slide-render/src/text_shaper.rs`, `zavora-slide-pdf/src/lib.rs` | The three `load_system_fonts()` calls are removed; the bundled Liberation Sans face is the only font. | A render or PDF depended on the fonts of the host it ran on, so previews differed between machines and a deck that names a font the host has was measured with it. Decks that name fonts we do not bundle (Calibri, Arial, others) render with the bundled substitute. `office-core/tests/vendor_patches.rs` fails if any vendored crate calls `load_system_fonts` or `load_fonts_dir`. |
| `zavora-slide/src/presentation.rs` | In `overlay_package` (the save of a deck opened from bytes): tables and chart frames from the build model are spliced into the slide DOM before `</p:spTree>` (renumbered above the file's own shape ids, as the model numbers from 2 on every slide), and pictures inserted into the DOM get their media part and relationship written, instead of re-authoring the slide. The same splice is applied to a slide added in the session. | Upstream dropped a table added to an opened slide on save, and re-authored any slide that gained a chart or a picture from the build model, which does not hold the tables, charts and pictures the file already had: they were lost silently. `tests/vendor_patches.rs` adds a table, a chart, a picture, text and a second table to one slide across four sessions and checks that nothing is lost and that shape ids stay unique. |
| `zavora-slide/src/slide.rs` | `Table::graphic_frame_xml` is `pub(crate)`; `Slide::add_bullets` puts a text box in the file (one paragraph per item) when the slide has no body placeholder. | The first is used by the splice above. The second: a slide added to an opened deck starts blank, and upstream fell through to the build model, which an opened deck never writes, so bullets were reported as added and were not (`set_title` already did the equivalent). |

**What the patches do not fix** (the pptx toolkit guards it instead, see
`families/pptx/ops.rs::save_guarded`): adding speaker notes to a slide that has no
notes part, and replacing the theme, make the library rewrite the whole file
from its build model, which drops what an opened file held that the model does
not (tables, charts, pictures) and re-authors Title-layout slides. The toolkit
reopens the saved file, compares what it holds with what the file held before,
and refuses the edit (nothing is written) if anything was lost. Also not
fixed: a file with no slide list at all drops a slide added to it on save
(`create_presentation` always creates one slide; `add_slide` verifies the
saved file holds the slide).

**Updating.** Replace the directories with the new archives, re-apply the
changes (each is marked by an "Elitea patch" comment),
update the table, and rerun `cargo test -p elitea-office-core` (the hostile
corpus, the isolation test and `vendor_patches`). Drop a patch when the
upstream release carries an equivalent, verified by the same tests.

## `zavora-docx-opc/` — zavora-docx-opc 0.1.4 on zip 9

The OPC reader and writer under `zavora-docx`. `elitea-office-core` reaches it
through `zavora-docx`; nothing names it directly.

**Why vendored.** The published 0.1.4 requires `zip ^8.1`, and it resolves
`zip` 8.6.0. The nightly image scan fails that version: CVE-2026-115905
(CRITICAL, fixed in 9.0.5) and CVE-2026-115907, CVE-2026-115908 and
CVE-2026-115909 (HIGH, fixed in 9.0.0). 0.1.4 is the latest release, and
upstream publishes no fix. A copy here moves the crate to `zip` 9.1.3, the
version every direct declaration in this repository already pins.

| | |
| --- | --- |
| Source | `https://static.crates.io/crates/zavora-docx-opc/zavora-docx-opc-0.1.4.crate` |
| Archive SHA-256 | `5aa20057a69df5fb2c19af1aa58a57112fdafb46385583f6d906de34e5baf96f` (equals the crates.io index `cksum`) |
| Upstream commit | `2be0ad47f5454c16936664c60d625fffe2bb2d3f` (`.cargo_vcs_info.json`), `crates/zavora-docx-opc` |
| Licence | `MIT OR Apache-2.0` (its `Cargo.toml`) |

Keep the version at 0.1.4. `office-core/tests/isolation.rs` asserts that the
lock holds `zavora-docx-opc` 0.1.4. A different version fails that test.

**Changes.** Three. Every other file is the archive's, byte for byte.

| File | Change | Why |
| --- | --- | --- |
| `Cargo.toml` | `zip` moves from `8.1` to `=9.1.3`. | zip 8.6.0 carries the four CVEs above. The requirement is exact, not a caret: `^9.1.3` lets a workspace that reaches zip only through this crate resolve a later, unvetted 9.x on the next `cargo update` (scripts/ci/check-zip-pin.sh). |
| `Cargo.toml` | `zip` takes `default-features = false` and `features = ["deflate"]`. | This is the feature set `office-core` already declares, so the lock gains no package. The published crate took the `zip` defaults, which also add `aes-crypto`, `bzip2`, `deflate64`, `lzma`, `ppmd`, `time`, `zstd` and `xz`. An OOXML package stores each part with Store or Deflate, so the reader still opens every conforming file. A part that uses another method now fails with an unsupported-method error. |
| `src/package.rs` | `OpcPackage::from_reader` calls `entry.name()?` in place of `entry.name()`. | zip 9 returns `ZipResult<Cow<'_, str>>` from `ZipFile::name`. zip 8 returned `&str`. `?` maps the error through `OpcError::Zip`. The name value does not change. |

The archive's `Cargo.lock` is removed (see "Why no `Cargo.lock`" above).
`Cargo.toml.orig` keeps the upstream `zip = { workspace = true }` line; cargo
reads `Cargo.toml`, not that file.

**Verify** (from `libs/rust`).

```bash
curl -sL https://static.crates.io/crates/zavora-docx-opc/zavora-docx-opc-0.1.4.crate -o /tmp/d.crate
shasum -a 256 /tmp/d.crate                          # the archive SHA-256 above
tar xzf /tmp/d.crate -C /tmp && rm /tmp/zavora-docx-opc-0.1.4/Cargo.lock
diff -r /tmp/zavora-docx-opc-0.1.4 vendor/zavora-docx-opc   # only Cargo.toml and src/package.rs
(cd vendor/zavora-docx-opc && cargo check --all-features && cargo test && rm -f Cargo.lock)
```

**Review (2026-10-31).**

- `unsafe`: none. No file in `src/` contains the word `unsafe`. The
  workspace's own `unsafe_code = "forbid"` is unaffected: the lint table
  applies per crate.
- `zip` call sites: `ZipArchive::new`, `len`, `by_index`, `is_dir`, `name`,
  `ZipWriter::new`, `start_file`, `finish`, and `CompressionMethod::Deflated`
  through `SimpleFileOptions`. The writer API is the same in zip 8 and zip 9.
- Round trip: `cargo test` passes 8 tests, `package::tests::round_trip_package`
  among them. A scratch harness also read, wrote and re-read two real `.docx`
  fixtures and compared every part, content type and relationship with the
  unpatched 0.1.4 on zip 8.6.0. The results match.
- I/O, network, environment, threads: none. The crate reads and writes the
  reader and writer that the caller gives it.

Updating: replace the directory with the new archive's contents, remove its
`Cargo.lock`, re-apply the changes (each is marked by an "Elitea patch"
comment), update this table, and rerun `cargo test -p elitea-office-core`.
Drop the copy when an upstream release requires `zip` 9 or later.

**Upstream.** The `zip` 9 move, on the current `zavora-ai/zavora-docx` default
branch: https://github.com/zavora-ai/zavora-docx/pull/3.

## `zavora-slide-opc/` — zavora-slide-opc 0.1.1 on zip 9

The OPC reader and writer under `zavora-slide`. `elitea-office-core` reaches it
through `zavora-slide`; nothing names it directly.

**Why vendored.** The same four `zip` 8.6.0 CVEs as `zavora-docx-opc` above.
0.1.1 is the latest release, and upstream publishes no fix.

| | |
| --- | --- |
| Source | `https://static.crates.io/crates/zavora-slide-opc/zavora-slide-opc-0.1.1.crate` |
| Archive SHA-256 | `127bd9f6cab49a8169e586f4d0fa35add68b909ec8087829d84ff5807d92da88` (equals the crates.io index `cksum`) |
| Upstream commit | `82e407a9bc10f33f7e41b73b188092fa33b62973` (`.cargo_vcs_info.json`), `crates/zavora-slide-opc`; the same commit as the patched `zavora-slide/` above |
| Licence | `MIT OR Apache-2.0` (its `Cargo.toml`) |

Keep the version at 0.1.1. `office-core/tests/isolation.rs` asserts that the
lock holds `zavora-slide-opc` 0.1.1. A different version fails that test.

**Changes.** Two. Every other file is the archive's, byte for byte.

| File | Change | Why |
| --- | --- | --- |
| `Cargo.toml` | `zip` moves from `8.1` to `=9.1.3`. | zip 8.6.0 carries the four CVEs above. The requirement is exact, not a caret: `^9.1.3` lets a workspace that reaches zip only through this crate resolve a later, unvetted 9.x on the next `cargo update` (scripts/ci/check-zip-pin.sh). |
| `src/package.rs` | `OpcPackage::from_reader` calls `entry.name()?` in place of `entry.name()`. | zip 9 returns `ZipResult<Cow<'_, str>>` from `ZipFile::name`. zip 8 returned `&str`. `?` maps the error through `OpcError::Zip`. The name value does not change. |

The published crate already declares `default-features = false` and
`features = ["deflate"]`, so the feature set does not change. The archive's
`Cargo.lock` is removed (see "Why no `Cargo.lock`" above).

**Verify** (from `libs/rust`).

```bash
curl -sL https://static.crates.io/crates/zavora-slide-opc/zavora-slide-opc-0.1.1.crate -o /tmp/s.crate
shasum -a 256 /tmp/s.crate                          # the archive SHA-256 above
tar xzf /tmp/s.crate -C /tmp && rm /tmp/zavora-slide-opc-0.1.1/Cargo.lock
diff -r /tmp/zavora-slide-opc-0.1.1 vendor/zavora-slide-opc  # only Cargo.toml and src/package.rs
(cd vendor/zavora-slide-opc && cargo check --all-features && cargo test && rm -f Cargo.lock)
```

**Review (2026-10-31).**

- `unsafe`: none. No file in `src/` contains the word `unsafe`.
- `zip` call sites: the same set as `zavora-docx-opc` above. The writer API is
  the same in zip 8 and zip 9.
- Round trip: `cargo test` passes 8 tests,
  `package::tests::round_trip_package` among them. A scratch harness also read,
  wrote and re-read four real `.pptx` fixtures. Two of them are
  `zavora-slide/tests/corpus/powerpoint_sample.pptx` and
  `zavora-slide/tests/corpus/deck_with_a_chart.pptx`. The harness compared
  every part, content type and relationship with the unpatched 0.1.1 on
  zip 8.6.0. The results match.
- I/O, network, environment, threads: none. The crate reads and writes the
  reader and writer that the caller gives it.

Updating: as for `zavora-docx-opc` above.

**Upstream.** The `zip` 9 move of `zavora-slide-opc` and `zavora-slide-xlsx`,
on the current `zavora-ai/zavora-slide` default branch: https://github.com/zavora-ai/zavora-slide/pull/3.

## `zavora-slide-xlsx/` — zavora-slide-xlsx 0.1.1 on zip 9

The embedded-workbook builder that writes chart data for a `.pptx` chart part.
`elitea-office-core` reaches it through `zavora-slide`; nothing names it
directly. It writes a workbook; it never reads one.

**Why vendored.** The same four `zip` 8.6.0 CVEs as `zavora-docx-opc` above.
0.1.1 is the latest release, and upstream publishes no fix.

| | |
| --- | --- |
| Source | `https://static.crates.io/crates/zavora-slide-xlsx/zavora-slide-xlsx-0.1.1.crate` |
| Archive SHA-256 | `27f1acbaab66f4f49d2fc8bf2d4a2ba24c5abc5d62026afa7ab76998f6bf3eb1` (equals the crates.io index `cksum`) |
| Upstream commit | `82e407a9bc10f33f7e41b73b188092fa33b62973` (`.cargo_vcs_info.json`), `crates/zavora-slide-xlsx` |
| Licence | `MIT OR Apache-2.0` (its `Cargo.toml`) |

Keep the version at 0.1.1. `office-core/tests/isolation.rs` asserts that the
lock holds `zavora-slide-xlsx` 0.1.1. A different version fails that test.

**Changes.** One. Every other file is the archive's, byte for byte.

| File | Change | Why |
| --- | --- | --- |
| `Cargo.toml` | `zip` moves from `8.1` to `=9.1.3`. | zip 8.6.0 carries the four CVEs above. The requirement is exact, not a caret: `^9.1.3` lets a workspace that reaches zip only through this crate resolve a later, unvetted 9.x on the next `cargo update` (scripts/ci/check-zip-pin.sh). |

No source file changes. The crate uses the writer API only
(`ZipWriter::new`, `start_file`, `finish`, `SimpleFileOptions`), and that API is
the same in zip 8 and zip 9. The published crate already declares
`default-features = false` and `features = ["deflate"]`, so the feature set
does not change. The archive's `Cargo.lock` is removed (see "Why no
`Cargo.lock`" above).

**Verify** (from `libs/rust`).

```bash
curl -sL https://static.crates.io/crates/zavora-slide-xlsx/zavora-slide-xlsx-0.1.1.crate -o /tmp/x.crate
shasum -a 256 /tmp/x.crate                          # the archive SHA-256 above
tar xzf /tmp/x.crate -C /tmp && rm /tmp/zavora-slide-xlsx-0.1.1/Cargo.lock
diff -r /tmp/zavora-slide-xlsx-0.1.1 vendor/zavora-slide-xlsx  # only Cargo.toml
(cd vendor/zavora-slide-xlsx && cargo check --all-features && cargo test && rm -f Cargo.lock)
```

**Review (2026-10-31).**

- `unsafe`: none. No file in `src/` contains the word `unsafe`.
- `zip` call sites: `ZipWriter::new`, `start_file`, `finish`,
  `SimpleFileOptions::default().compression_method(CompressionMethod::Deflated)`
  in `build`, and `ZipArchive` in the crate's own tests.
- Round trip: `cargo test` passes 11 tests and 1 doc test.
  `output_is_valid_zip` and `output_contains_required_parts` read the built
  workbook back. A scratch harness also built one workbook with both the
  patched and the unpatched crate and compared every entry name and every
  decompressed entry. The results match.
- I/O, network, environment, threads: none. `build` returns a `Vec<u8>`.

Updating: as for `zavora-docx-opc` above.

**Upstream.** The `zip` 9 move of `zavora-slide-opc` and `zavora-slide-xlsx`,
on the current `zavora-ai/zavora-slide` default branch: https://github.com/zavora-ai/zavora-slide/pull/3.

## `calamine/` — calamine 0.36.2 (upstream 0.36.1 + zip 9 + quick-xml 0.42)

The XLSX, XLSB, XLS and ODS reader. `xberg` 1.3.10 pulls it in as an optional
dependency; `libs/rust/doc-extract` pins `xberg` at `=1.3.10`. Nothing in this
repository names `calamine` directly.

**Why vendored.** The published 0.36.1 requires `zip ^8.6`, and it resolves
`zip` 8.6.0. The nightly image scan fails that version: CVE-2026-115905
(CRITICAL, fixed in 9.0.5) and CVE-2026-115907, CVE-2026-115908 and
CVE-2026-115909 (HIGH, fixed in 9.0.0). Upstream 0.37.0 moves to `zip` 9, but
`xberg` requires `calamine ^0.36.1`, which excludes 0.37.0. 0.36.1 is the last
release of the 0.36 line. A copy here moves the crate to `zip` 9.1.3, the
version every direct declaration in this repository already pins.

| | |
| --- | --- |
| Source | `https://static.crates.io/crates/calamine/calamine-0.36.1.crate` |
| Archive SHA-256 | `5fa68281b1a76b54a62156474adb06bb380a67e07dd60656e3217152b42183f3` (equals the crates.io index `cksum`) |
| Upstream commit | `0a24c2a9f1e38c0932c1299e633270dc730db505` (`.cargo_vcs_info.json`), `https://github.com/tafia/calamine` |
| Tree digest | `b26b72fa5795e8a44c812f7e83107ce190a6d797de37667ba35f9be2ed1bac25` (44 files; command below) |
| Licence | `MIT`; the text is in the directory (`LICENSE-MIT.md`) |

**The version is 0.36.2.** The patch must satisfy `xberg`'s `^0.36.1` range,
which is `>=0.36.1, <0.37.0`. Cargo refuses a `[patch.crates-io]` entry whose
version no dependant accepts. Keep the version inside that range. Do not set
0.37.0.

**The migration source.** Upstream 0.37.0 carries the same `zip` 8 to 9 change
(its changelog, PR #741). Each source change below copies the 0.37.0 code for
that call site. The 0.37.0 release also holds XLS, CFB, formula and number
format fixes and a new `workbook_properties()` API. None of those are here.
The `quick-xml` 0.42 change of 0.37.0 is here (see the table).

**Changes.** Nine files, plus the removed lockfile. Every other file is the
archive's, byte for byte.

| File | Change | Why |
| --- | --- | --- |
| `Cargo.toml`, `Cargo.toml.orig` | `zip` moves from `8.6` to `=9.1.3`. | zip 8.6.0 carries the four CVEs above. The feature set is unchanged: `default-features = false`, `features = ["deflate"]`. The requirement is exact, not a caret: `^9.1.3` let elitea-inventory-engine and the desktop doc-extract-sidecar, which reach zip only through this crate, resolve a later, unvetted 9.x on the next `cargo update` (scripts/ci/check-zip-pin.sh). |
| `Cargo.toml`, `Cargo.toml.orig` | `version` moves from `0.36.1` to `0.36.2`. | The patch must stay inside `^0.36.1`. The new patch level marks the copy in `cargo tree` and in each lock. |
| `src/utils.rs` | `build_zip_path_cache` keeps its 0.36.1 signature (`HashMap<String, String>`, not fallible) and skips a `file_names()` item that is an error. A test module, `zip_path_cache_tests`, adds `a_non_utf8_entry_name_does_not_abort_the_cache` and the fixture helper that the xlsx test uses. | zip 9 returns `ZipResult<Cow<'_, str>>` for each entry name. zip 8 returned `&str` and never refused a name. Upstream 0.37.0 applies `?` there, so one entry name that does not decode aborts the open of the whole `.xlsx` or `.xlsb`. A lookup of a skipped entry falls back to the path itself, as for any absent entry. |
| `src/xlsx/mod.rs` | `read_pictures` skips an entry whose `zfile.name()` is an error. A test, `a_workbook_with_a_non_utf8_entry_name_opens`, opens a minimal workbook that also holds the entry name bytes `xl/\xff\xfe-opaque.bin`, and reads its sheet. | `ZipFile::name` is now fallible. A name that does not decode cannot match a media path. Without the skip, one odd entry fails the read of the workbook. |
| `src/xlsb/mod.rs` | `read_pictures` skips an entry whose `zfile.name()` is an error. | The same change. |
| `src/ods.rs` | `read_pictures` skips an entry whose `zfile.name()` is an error. | The same change. |
| `Cargo.toml`, `Cargo.toml.orig` | `quick-xml` moves from `0.41` to `0.42`. | The nightly Dependabot group of PR #1561 moved it. `xberg` 1.3.10 requires `quick-xml ^0.42.0`, so the copy now shares the `quick-xml` that `xberg` resolves. |
| `src/attrs.rs`, `src/formats.rs`, `src/ods.rs`, `src/utils.rs`, `src/xlsb/mod.rs`, `src/xlsx/cells_reader.rs`, `src/xlsx/mod.rs` | The upstream `quick-xml` 0.42 port, https://github.com/tafia/calamine/pull/711 (merge commit `0af05f4f6030351e3b8a999ea0810c8618368776`, in 0.37.0), applied as is. One hunk (`workbookPr` in `src/xlsx/mod.rs`) is applied by hand: it keeps the 0.36.1 rule that an absent `date1904` clears the flag. | quick-xml 0.42 decodes names and attribute values to `str` (`local_name()`, `raw_attr()`, `xml10_content()`) and removes `Decoder` from attribute decoding. The 0.36.1 code does not compile on 0.42. |

Each source change carries an "Elitea patch (zip 9)" comment. zip 9.1.3 reads
a name that is not UTF-8 as CP437, which maps every byte, so on 9.1.3 the skip
is defensive: the fixture name decodes, and the tests prove that a workbook
with such a name opens and reads. The skip keeps that true if a later zip
refuses a name.

**Upstream.** The skip, on the current `tafia/calamine` master: https://github.com/tafia/calamine/pull/772. Drop the skip here when xberg admits a calamine release that carries it.

The archive's `Cargo.lock` is removed (see "Why no `Cargo.lock`" above).

**Verify** (from `libs/rust`).

```bash
curl -sL https://static.crates.io/crates/calamine/calamine-0.36.1.crate -o /tmp/c.crate
shasum -a 256 /tmp/c.crate                       # the archive SHA-256 above
tar xzf /tmp/c.crate -C /tmp && rm /tmp/calamine-0.36.1/Cargo.lock
diff -r /tmp/calamine-0.36.1 vendor/calamine     # only the nine files in the table
(cd vendor/calamine && find . -type f | LC_ALL=C sort | xargs shasum -a 256) | shasum -a 256
(cd vendor/calamine && cargo check --all-features && cargo test --all-features --lib && rm -rf Cargo.lock target)
```

Run `cargo test --all-features --lib`, not `cargo test`. The published archive
sets `exclude = ["tests/**/*"]`, so it holds no `tests/` directory. 38 doc
tests open a path under `tests/`, and they fail with `NotFound` on the
unpatched archive too. The 46 library tests pass, the two zip 9 name tests
among them.

**Review (2026-10-31).**

- `unsafe`: none. No file in `src/`, `benches/` or `examples/` contains the
  word `unsafe`. The crate declares no `unsafe_code` lint of its own. The
  workspace's `unsafe_code = "forbid"` is unaffected: the lint table applies
  per crate.
- `zip` call sites: `ZipArchive::new`, `len`, `by_name`, `by_index`,
  `file_names`, `ZipFile::name`, `ZipError::FileNotFound`. The patch touches
  only `file_names` and `name`. The other call sites keep their zip 8
  signatures.
- Name decoding moves. zip 8 decoded every entry name when it read the central
  directory. zip 9 decodes a name on each `name()` or `file_names()` call: it
  takes the bytes as UTF-8, or else as CP437. A decode failure skips that one
  entry, in the path cache and in the picture scans. It never fails the
  workbook. The decoded value for a conforming file does not change.
- I/O, network, environment, threads: none. The reader works on the
  `Read + Seek` value the caller gives it.

Updating: replace the directory with the new archive's contents, remove its
`Cargo.lock`, re-apply the changes in the table, update the table and the review, and
run the doc-extract spreadsheet tests.

## `zavora-xlsx/` — zavora-xlsx 0.1.2 (zip 9)

A copy of the published crate, migrated from `zip` 2 to `zip` 9.1.3. Apply it
through `[patch.crates-io]` in `libs/rust/Cargo.toml` and
`services/elitea-worker-rust/Cargo.toml`. Only `elitea-office-core` names it.

**Why vendored.** The published 0.1.2 requires `zip ^2`, so it pulled a second
`zip` into every build: 2.4.2 here and 2.6.1 in the worker. The nightly image
scan failed the release on those copies (CVE-2026-115905 CRITICAL, fixed in
9.0.5; CVE-2026-115907, CVE-2026-115908 and CVE-2026-115909 HIGH, fixed in
9.0.0). 0.1.2 is the latest published version and upstream has no fix, so a
version bump cannot remove them. This copy links the platform's own `zip`
9.1.3, which `elitea-office-core` already pins.

| | |
| --- | --- |
| Source | `https://static.crates.io/crates/zavora-xlsx/zavora-xlsx-0.1.2.crate` |
| Archive SHA-256 | `c5e2a142df28712030b103d2ac9dad6d127ed026a2d9053852c799bff7b63e67` (equals the crates.io index `cksum`) |
| Upstream commit | `6e47878cc5631c48fd5cf411785a78a458dca2cb` (`.cargo_vcs_info.json`), `https://github.com/zavora-ai/zavora-xlsx` |
| Tree digest | `c2d96f0a698c52e1328ab36e1d358dfb0fd401b82f18c185c59cd2e9e8ead59b` (243 files; command below) |
| Licence | `Apache-2.0` (its `Cargo.toml`); the text is in the directory (`LICENSE`) |
| Version | `0.1.2`, unchanged. `office-core/tests/isolation.rs` asserts the exact `=0.1.2` pin and the locked version. A patch crate must keep the version it replaces. |

**Changes.** Every other file is the archive's, byte for byte.

| File | Change | Why |
| --- | --- | --- |
| `Cargo.toml`, `Cargo.toml.orig` | The `zip` requirement becomes `=9.1.3`, exact and not a caret (scripts/ci/check-zip-pin.sh holds every manifest to it). `default-features = false` and `features = ["deflate"]` stay as upstream set them, which is what `libs/rust/office-core/Cargo.toml` takes for its own `zip`. | This is the whole point of the copy. Both manifests change so the generated and the original agree. |
| `src/zip/zip_reader.rs` | `ZipReader::new` reads each entry name through `let Ok(name) = entry.name()`. | `zip` 9 returns `Result<Cow<str>, ZipError>` from `ZipFile::name`, not `&str`: a name is decoded on demand and can fail. An entry whose name does not decode stays out of the case-insensitive path cache, exactly as an entry that does not open already did. |
| `src/workbook/mod.rs` | The pass-through part scan of `open_from_buffer` reads each name with `entry.name()?`: a name that does not decode fails the open with `Error::Zip`. An entry that `by_index_raw` refuses is still skipped, as upstream does. The `pictures` scan skips a name that does not decode. | The same signature change. The pass-through parts are written back on save, and `zip` 9 writes a name only from a `str` (the one raw-name path, `raw_copy_file`, needs the source archive, which the save no longer has). A part whose name does not decode can therefore not be preserved under its own bytes, and skipping it lost the part silently on the next save. A typed error is the loud failure; `elitea-office-core` maps it to `OfficeError::Malformed`. `pictures` only reads, so a skip loses nothing. |
| `Cargo.toml`, `tests/passthrough_survives_a_round_trip.rs` | A new test target. It adds a `customXml/item1.xml` part and a part whose name bytes are not UTF-8 to a saved workbook, then opens, edits, saves and reopens it, and checks that both parts keep their content. | The round-trip proof for the change above. `zip` 9.1.3 reads a name that is not UTF-8 as CP437, which maps every byte, so that part decodes and is kept under the CP437 reading, as `zip` 2 also did. The error path is defensive on 9.1.3. |
| 10 files under `tests/` | 37 call sites add one `unwrap()` after `name()` or `name_for_index(i).unwrap()`. | The same signature change. `grep -rn '\.name()\.unwrap()\|name_for_index(i)\.unwrap()\.unwrap()' tests/` lists every one. |
| 4 files under `tests/` | 10 tests get one `std::fs::create_dir_all("output")` call, each marked `// Elitea patch`. The files are `format_variants_tests.rs` (4 tests), `named_ranges_crud_tests.rs` (2), `streaming_perf_tests.rs` (3) and `theme_color_tests.rs` (1). | The tests write to a relative `output/` path that nothing creates, so they failed with `Io(NotFound)` on a clean checkout. `tests/demo_integration.rs` already creates its directory this way. The call makes the suite pass without a prepared directory. |
| `tests/read_sheet_protection_tests.rs`, `examples/read_sheet_protection.rs` | 4 tests and 1 example get one `std::fs::create_dir_all("target")` call, each marked `// Elitea patch`. | They write to a relative `target/` path. Cargo creates `target/` inside the crate only when `CARGO_TARGET_DIR` is unset, so the 4 tests failed with `Io(NotFound)` when it points elsewhere, a common CI setting. The call makes them pass with any target directory. |
| `Cargo.lock` | Removed (see "Why no `Cargo.lock`" above). | Cargo ignores a path dependency's lockfile, and GitHub's dependency graph reads every lockfile in the repository. |
| `AGENTS.md` | Removed. | The archive ships the upstream project's own agent instructions. An agent that works here finds the file and follows it, and it prescribes a five-crate workspace and `cargo test --workspace`, which do not exist in this repository. |

The library changes carry an "Elitea patch (zip 9)" comment. Nothing else
in the crate names `zip`: the reader and the writer wrap it in
`src/zip/`, and `src/error.rs` holds `Error::Zip(zip::result::ZipError)`.
`ZipError::FileNotFound`, `ZipArchive::{new, by_name, by_index_raw, len}`,
`ZipWriter::{new, start_file, finish}`, `write::SimpleFileOptions` and
`CompressionMethod::Deflated` keep their `zip` 2 names and shapes, so no other
library call site changes. `ZipArchive::name_for_index` returns
`Option<Result<Cow<str>, ZipError>>` in `zip` 9, not `Option<&str>`; only tests
call it.

**Verify** (from `libs/rust`).

```bash
curl -sL https://static.crates.io/crates/zavora-xlsx/zavora-xlsx-0.1.2.crate -o /tmp/x.crate
shasum -a 256 /tmp/x.crate                     # the archive SHA-256 above
tar xzf /tmp/x.crate -C /tmp && rm /tmp/zavora-xlsx-0.1.2/Cargo.lock
diff -r /tmp/zavora-xlsx-0.1.2 vendor/zavora-xlsx   # the 21 files in the table,
                                                   # and `Only in ...: AGENTS.md`
(cd vendor/zavora-xlsx && find . -type f | LC_ALL=C sort | xargs shasum -a 256) | shasum -a 256
(cd vendor/zavora-xlsx && cargo check --all-features && cargo test --all-features)
rm -rf vendor/zavora-xlsx/output vendor/zavora-xlsx/target vendor/zavora-xlsx/Cargo.lock
```

**What the tests showed (2026-11-01, `zip` 9.1.3 pinned).** 46 suites, 603
tests, 0 failures with `--all-features`; 578 tests, 0 failures with
`--no-default-features`, which is how `elitea-office-core` links it. Two
doctests are `ignore` upstream (`async_io`, `serde_support`).

The round-trip suites matter most, and they pass. `demo_integration` (45 tests)
writes workbooks with charts, tables, pictures, pivots and comments, reopens
them, and reads the parts back. `edit_tests`, `formatting_survives_an_edit` and
`tasks_77_82_tests` open a saved file, edit it and save it again.
`integration_tests`, `phase3_tests` and `edit_tests` reopen the result with
`calamine` (16 call sites), a second zip and xlsx parser, so the archives this
crate writes through `zip` 9 are proven readable by something other than
`zip` 9.

Ten tests in four suites failed on a clean checkout because they write to a
relative `output/` directory, and the published archive excludes `output/`
(`exclude` in its `Cargo.toml`). Each test now creates the directory, as the
table above records, so every test passes with no prepared directory. This
was an upstream packaging gap, not a `zip` 9 effect. Do not commit the
directory; the suites create it and `.gitignore` holds it.

**Review (2026-10-31).**

- `unsafe`: 27 lines, all behind a feature this build does not enable.
  `src/cffi.rs` holds 26 (raw-pointer FFI) under `#[cfg(feature = "cffi")]`.
  `Workbook::open_mmap` holds one (`memmap2::Mmap::map`) under
  `#[cfg(feature = "mmap")]`. `elitea-office-core` takes the crate with
  `default-features = false` and no features, so neither compiles. The
  workspace `unsafe_code = "forbid"` lint is per crate and does not reach a
  path dependency.
- The `zip` paths hold no `unsafe`. `ZipReader` keeps the crate's own 200 MB
  decompressed-entry cap; the migration does not change it.
- `zip` 9 writes the same entries with the same method (`Deflated`), but its
  deflate backend is not byte-identical to `zip` 2's. Compare content, never
  archive bytes.
- `Error::Zip` now wraps `zip` 9's `ZipError`, so its `Display` text changes.
  `elitea-office-core` maps it with `e.to_string()` into
  `OfficeError::Malformed`, so a test that asserts the exact message needs a
  new expectation.
- `tests/serde_tests.rs:154` warns `dead_code`: the fields of `NumRecord` are
  never read. The warning is correct and it is kept. The struct declares the
  schema that `test_serde_type_mismatch_error` deserializes into, and that test
  asserts the read fails, so the success path never writes the fields. The
  field names map to the header cells `name` and `value`, so a rename breaks
  the test, and a read of the fields turns a negative test into a positive one.
  An `#[allow(dead_code)]` would hide an upstream signal. `elitea-office-core`
  never compiles this suite, so the warning does not reach a platform build.

Updating: replace the directory with the new archive's contents, remove its
`Cargo.lock`, re-apply the changes in the table, update the table and the
review, and rerun `cargo test -p elitea-office-core` (the hostile corpus and
the isolation test). Drop this copy when an upstream release requires `zip` 9.

**Upstream.** The `zip` 9 move, the name handling above and the test-directory
fixes, on the current `zavora-ai/zavora-xlsx` default branch: https://github.com/zavora-ai/zavora-xlsx/pull/2.

## `agent-desktop/` — agent-desktop 1.2.0 (`core`, `macos`, `windows`, `linux`) with six patches

The macOS, Windows and Linux drivers behind `elitea-desktop-control`
(ADR-0047, #1581; Windows and Linux: decision 10, #1586). That crate is its
only caller and keeps every vendor type behind its own `DesktopDriver` trait.
Each OS crate is compiled only on its own OS.

**Why vendored.** The upstream crates are not published, and they are a
new, fast-moving project. A copy keeps the code that drives a person's other
applications as a reviewed diff in this tree. The patches add a tag on
synthetic events and a few small read-only accessors that upstream does not have.

| | |
| --- | --- |
| Source | `https://github.com/vercel-labs/agent-desktop`, commit `b43ac4f6e892ef608f8851428613c4009f0e84c7`, crates `crates/core`, `crates/macos`, `crates/windows` and `crates/linux` |
| Tree digest | `65ea3eae722b0a61902c05b448e4c51d1421d4f067b10b7a1b8210c17c08f38c` (1429 files, 9.1 MB, after the patches; command below) |
| Licence | `Apache-2.0`; the repository's `LICENSE` is at `agent-desktop/LICENSE`. Upstream has no `NOTICE` file. The root `NOTICE` names the copy. |
| Copied | `LICENSE`, `core/src/**`, `macos/src/**` (Rust and the 8 Objective-C `.m` bridges), `macos/build.rs`, `windows/src/**`, `linux/src/**`; the upstream manifests as `<crate>/Cargo.toml.orig` |
| Not copied | the unit tests (`*_tests.rs`, `tests.rs`), `src/bin` (the repository's `.gitignore` ignores `bin/`), examples, integration tests, `testdata/` and the `.py` helper scripts of the Windows and Linux crates, the CLI crate (`src/` at the root), `skills/`, `npm/`, `apps/`, benchmarks, probes |

**Changes.**

1. `core/src/commands/skills.rs` is deleted. It `include_str!`s files from
   `../../../../skills/`, outside the crates. `core/src/commands/mod.rs`
   has a comment in place of its `pub mod skills;`.
2. Synthetic-event tag. The new file `macos/src/input/synthetic_mark.rs`
   holds a process-wide tag. It defaults to `DEFAULT_SYNTHETIC_EVENT_TAG`,
   `set_synthetic_event_tag` sets it and refuses zero, and
   `synthetic_event_tag` reads it. Its `mark` writes the tag into a
   `CGEvent`'s `kCGEventSourceUserData` field (field 42). Three
   constructors call `mark` before they return the event:
   `input/mouse/mod.rs::create_event_with_source`,
   `input/keyboard/keyboard_event.rs::create_key_event`, and the event
   that `input/mouse/mouse_scroll.rs` posts. Every vendored post goes
   through one of them (`grep -rn '\.post(' macos/src`). `input/mod.rs`
   declares the module, and `lib.rs` re-exports the three public items.
   The user-active guard (#1584) reads the field to tell the driver's events
   from the person's.
3. The new file `macos/src/elitea_ext.rs` adds three functions.
   `focused_element(pid, deadline)` returns the app's
   `AXFocusedUIElement`; `type_text(None)` and `key` use it for the
   secure-field check. `secure_event_input_enabled()` wraps Carbon's
   `IsSecureEventInputEnabled`. `screen_state()` returns a `ScreenState`
   read from CoreGraphics: `CGSessionCopyCurrentDictionary`
   (`CGSSessionScreenIsLocked`, `kCGSSessionOnConsoleKey`) and
   `CGDisplayIsAsleep(CGMainDisplayID())`, for the `screen_unavailable`
   gate of ADR-0047 decision 5. `lib.rs` declares the module.
4. The new file `windows/src/elitea_ext.rs` adds two read-only functions
   (#1586). `screen_state()` returns a `ScreenState` for the same gate:
   `ProcessIdToSessionId` and `WTSGetActiveConsoleSessionId` with
   `WTSQuerySessionInformationW(WTSConnectState) == WTSActive` (on the
   console and connected), `OpenInputDesktop` + `GetUserObjectInformationW
   (UOI_NAME)` (the input desktop is not `Default`, or cannot be opened:
   the lock or sign-in screen or a UAC/credential secure desktop), and
   `SystemParametersInfoW(SPI_GETSCREENSAVERRUNNING)`. `foreground_pid()`
   is `GetForegroundWindow` + `GetWindowThreadProcessId`; the input watch
   uses it to leave out input aimed at Elitea. A non-Windows build gets
   stubs. `lib.rs` declares the module, and the manifest adds the
   `windows-sys` features `Win32_System_RemoteDesktop` and
   `Win32_System_StationsAndDesktops` for it.
5. `windows/src/elitea_ext.rs` adds `window_facts(window_id)` and its
   `WindowFacts` (#1586): the owner's image name, the window class, the
   image of the app an `ApplicationFrameWindow` hosts (the adapter's own
   `frame_identity::hosted_application_pid`), and, for a `CabinetWClass`
   window, its `IShellWindows` / `IWebBrowserApp::LocationURL`. Reads only.
   The driver's deny rule needs them because Settings and Windows Security
   are framed by `applicationframehost.exe`, and the Run box and the Control
   Panel are `explorer.exe` windows. The manifest adds the `windows`
   features `Win32_System_Ole`, `Win32_System_Variant` and `Win32_UI_Shell`
   for it (the VARIANT comes from `uiautomation`, already a dependency).
6. `macos/src/system/launch_bridge.m` wraps its one
   `-[NSWorkspace fullPathForApplication:]` call (launch by app name) in
   `#pragma clang diagnostic ignored "-Wdeprecated-declarations"`. The
   bridges are compiled with `-Werror`, and the method is deprecated from
   macOS 11. The default 10.15 deployment target never saw it, but the app's
   release build sets `MACOSX_DEPLOYMENT_TARGET=12.0` (tauri.conf.json
   `minimumSystemVersion`), and that build failed (#1697). The behaviour is
   unchanged; upstream has no by-name replacement.

The four `Cargo.toml` files are rewritten as standalone manifests:

- the `workspace = true` keys are written out with the upstream root's values;
- `rust-version` is 1.89, the upstream value, which is at or below the
  `rust-toolchain.toml` pin;
- core is taken by path;
- `[lib] test = false, doctest = false`, because the tests are not copied;
- `autobins`, `autoexamples`, `autotests` and `autobenches` are false;
- the upstream lint table is dropped;
- the no-op features `dev-tools` and `interactive-tests` stay in macos, so
  its `cfg(feature = ...)` lines are known;
- windows and linux drop their `[[bin]]` targets (the clipboard-owner and
  overlay helpers, not copied) and their dev-dependencies;
- linux relaxes two exact pins to carets, `futures-util = "0.3.33"` and
  `rustix = "1.1.5"`, so the lock keeps the 0.3.34 and 1.1.6 every other
  crate here already uses; its other pins (`zbus`, `x11rb`, `async-io`,
  `futures-lite`, `png`) stay exact.

Every other file matches upstream byte for byte.

**Verify** (from `libs/rust`; the clone is data only, so never build in it).

```bash
git clone https://github.com/vercel-labs/agent-desktop /tmp/ad && git -C /tmp/ad checkout b43ac4f6e892ef608f8851428613c4009f0e84c7
for c in core macos windows linux; do
  diff -r -x '*_tests.rs' -x tests.rs -x bin -x testdata -x '*.py' /tmp/ad/crates/$c/src vendor/agent-desktop/$c/src
  diff /tmp/ad/crates/$c/Cargo.toml vendor/agent-desktop/$c/Cargo.toml.orig
done                       # only the patched files above differ
diff /tmp/ad/crates/macos/build.rs vendor/agent-desktop/macos/build.rs
(cd vendor/agent-desktop && find . -type f | LC_ALL=C sort | xargs shasum -a 256) | shasum -a 256
```

**How it is built.** `elitea-desktop-control` uses the crates as path
dependencies: `core` and `macos` only under `cfg(target_os = "macos")`,
`core` and `windows` only under `cfg(target_os = "windows")`, `core` and
`linux` only under `cfg(target_os = "linux")`. A build compiles its own OS's
adapter and nothing else (`uiautomation`, `windows`, `willhook` on Windows;
`x11rb`, `zbus` on Linux), and Cargo still resolves all of them into
`Cargo.lock`. `.github/workflows/ci-desktop-control.yml` builds the crate on
windows-latest and ubuntu-latest. On macOS, `macos/build.rs` compiles the `.m` bridges with
`xcrun clang` and links AppKit, ApplicationServices and the other system
frameworks. That build script runs in this tree, never in the upstream
clone. The crates are not workspace members (`libs/rust/Cargo.toml`
excludes `vendor`).

**Capture and input.** Screenshots use the vendor's own path, which runs
`/usr/sbin/screencapture`, and input uses the vendor's own CGEvent code.
`screencapturekit-rs` was not used: its `build.rs` runs `swift build` on a
Swift package and pulls `apple-cf` and `apple-metal`, which does not fit
cleanly.

**Review (2026-11-05).**

- `unsafe`: 61 files use it, for the AX, CoreFoundation and CoreGraphics
  FFI and the `.m` bridges. The lint table applies per crate, so
  `elitea-desktop-control` keeps the workspace `unsafe_code = "forbid"` and
  has none.
- Subprocesses: `xcrun` (only in `build.rs`), and at run time `/usr/bin/osascript`,
  `/usr/bin/pgrep`, `/bin/ps`, `/bin/sh`, `/bin/sleep` and
  `/usr/sbin/screencapture`, all at fixed paths.
- Network: only `core/src/system/cdp_endpoint.rs`, a local Chrome DevTools
  endpoint probe. The driver never calls it.
- The vendor's interaction lease writes a file under `/tmp`. The driver
  bypasses it with an in-process `InteractionLease::guarded`, and snapshots
  are built in memory (`snapshot::build`), so the `RefStore` disk cache is
  never written.

**Review of `windows` and `linux` (2026-11-08, #1586).**

- `unsafe`: `windows` uses it in 87 files (522 lines, the UI Automation,
  COM, Win32 and Graphics Capture FFI, and patch 4); `linux` in 6 files
  (15 lines: `libc` calls for signals, memfd and process identity). It
  stays in these vendored crates, reviewed as vendored code on the macOS
  precedent; `elitea-desktop-control` keeps `unsafe_code = "forbid"` and
  has none.
- Subprocesses at run time: Windows launches the application `open_app`
  names (UI Automation's own launch path, `windows/src/system/launch.rs`)
  and refuses to start its cursor-overlay renderer from any image but its
  own CLI, so under Elitea it never forks itself. Linux launches the
  desktop entry `open_app` names (`linux/src/system/launch/launch_spawn.rs`),
  and its Wayland clipboard runs `wl-copy`/`wl-paste` and a helper binary
  that is not vendored (so a Wayland clipboard write fails). Every other
  `Command::new` (`xwininfo`, `xprop`, `xdotool`, `python3`, `kill`, `cmd`,
  fixtures) is in a `#[cfg(test)]` module and is not compiled.
- Network: only `linux/src/system/x11/bounded.rs`, which connects to the X
  server named by `DISPLAY` (a TCP display when `DISPLAY` names a host).
- Files: the vendors' interaction leases are bypassed as on macOS
  (`InteractionLease::guarded`); the other file writes are test fixtures.

Updating: re-copy the listed paths at the new commit, re-apply the four
patches, refresh the tree digest and this table, then run
`cargo clippy -p elitea-desktop-control -- -D warnings` and the ignored
live test (`desktop-control/tests/macos_live.rs`) on a Mac; let
`ci-desktop-control.yml` build Windows and Linux.

## Moving zip

`zip` is pinned exactly, `=9.1.3`, in every manifest that names it: the host
crates and the five vendored copies above (`calamine`, `zavora-xlsx`,
`zavora-docx-opc`, `zavora-slide-opc`, `zavora-slide-xlsx`).
`scripts/ci/check-zip-pin.sh` fails when two manifests disagree, when a pin is
not exact, or when a lockfile resolves another `zip`. Dependabot cannot edit a
vendored manifest, so `.github/dependabot.yml` ignores `zip` in every cargo
entry: a scanner bump of the host pins alone fails resolution against the
vendored pins and turns the shared nightly group PR red.

A `zip` bump is a re-vendor, in one reviewed PR:

1. Move every `=9.1.3` in `git grep -lF '"=9.1.3"' -- '*Cargo.toml'` to the new
   version, the vendored `Cargo.toml` and `Cargo.toml.orig` files included.
2. Run `cargo update -p zip --precise <version>` in each workspace that
   `check-zip-pin.sh` lists, and run that script.
3. For each vendored copy, run its **Verify** block above, refresh its tree
   digest, and record any API change in its table.
4. Run `cargo test --locked -p elitea-office-core` from `libs/rust`.

## `sqlx-postgres/`, `sqlx-mysql/` — SQLx 0.9.0 guarded dial and environment-free options

Patched copies of `sqlx-postgres 0.9.0` and `sqlx-mysql 0.9.0`, applied via
`[patch.crates-io]` in `libs/rust/Cargo.toml` and
`services/elitea-worker-rust/Cargo.toml`.

**Why vendored.** Upstream `sqlx 0.9.0` dials `&options.host` directly in TCP
connect and uses the same `&options.host` for TLS hostname verification
(`PgSslMode::VerifyFull`, `MySqlSslMode::VerifyIdentity`), so an egress guard
cannot pin the TCP dial to a pre-checked IP without breaking certificate
hostname verification. Upstream `PgConnectOptions::new_without_pgpass` also
reads ambient `PGSSLROOTCERT`, `PGSSLCERT`, `PGSSLKEY`, and other `PG*`
environment variables with no constructor to bypass them.

| | |
| --- | --- |
| Upstream repository | `https://github.com/launchbadge/sqlx` |
| Published commit | `003b698e99e024f3621b8043a2426fde5b741171` (`.cargo_vcs_info.json`) |
| `sqlx-postgres 0.9.0` archive SHA-256 | `87a2bdd6e83f6b3ea525ca9fee568030508b58355a43d0b2c1674d5f79dcd65e` |
| `sqlx-mysql 0.9.0` archive SHA-256 | `90b8020fe17c5f2c245bfa2505d7ef59c5604839527c740266ad2214acebea27` |
| Licence | `MIT OR Apache-2.0` |
| Changes | Removed each archive's `Cargo.lock` (same reason as `leiden-rs`). Added `connect_addr: Option<IpAddr>` (`connect_addr` builder + `get_connect_addr`) to `PgConnectOptions` and `MySqlConnectOptions` and used it in `PgStream::connect` (`sqlx-postgres/src/connection/stream.rs`) and `MySqlConnection::establish` (`sqlx-mysql/src/connection/establish.rs`) so TCP dials the checked IP literal with no DNS lookup while TLS verifies `&options.host`. Added `PgConnectOptions::new_without_env` and `has_ssl_{root_cert,client_cert,client_key}` in `sqlx-postgres/src/options/mod.rs`. |

**Compile-time guard.** `elitea-agent-runtime` (`toolkit-sql`) calls
`PgConnectOptions::new_without_env`, `PgConnectOptions::connect_addr`, and
`MySqlConnectOptions::connect_addr`. Any workspace that enables `toolkit-sql`
without the `[patch.crates-io]` entries fails to compile.

**Re-vendoring on a `sqlx` update / security fix.**

1. Download the new `sqlx-postgres-<ver>.crate` and `sqlx-mysql-<ver>.crate`
   archives from `https://static.crates.io/crates/` and record their SHA-256
   digests and `.cargo_vcs_info.json` commit in the table above.
2. Replace `libs/rust/vendor/sqlx-postgres/` and `libs/rust/vendor/sqlx-mysql/`
   with the extracted archives and remove each archive's `Cargo.lock` (and
   `.cargo-ok` if present).
3. Re-apply the 4 small patched source files (keep every other file identical
   to the archive):
   - `sqlx-postgres/src/options/mod.rs`: `connect_addr: Option<IpAddr>`,
     `connect_addr()` / `get_connect_addr()`, `PgConnectOptions::new_without_env()`,
     and `has_ssl_{root_cert,client_cert,client_key}()`.
   - `sqlx-postgres/src/connection/stream.rs`: dial `&addr.to_string()` when
     `options.connect_addr` is `Some` (skipping UDS and DNS lookup) while
     `MaybeUpgradeTls` verifies `&options.host`.
   - `sqlx-mysql/src/options/mod.rs`: `connect_addr: Option<IpAddr>`,
     `connect_addr()` / `get_connect_addr()`.
   - `sqlx-mysql/src/connection/establish.rs`: dial `&addr.to_string()` when
     `options.connect_addr` is `Some` while `tls::maybe_upgrade` verifies
     `&options.host`.
4. Bump the `sqlx` / `sqlx-postgres` / `sqlx-mysql` version pins consistently
   across `libs/rust/Cargo.toml`, `libs/rust/agent-runtime/Cargo.toml`, and
   `services/elitea-worker-rust/Cargo.toml`, and refresh `libs/rust/Cargo.lock`
   and `services/elitea-worker-rust/Cargo.lock` (keep `Cargo.toml` and
   `Cargo.lock` locked to the matching version so `[patch.crates-io]` stays
   active).
5. Verify before merging:
   - `cargo test --locked -p elitea-agent-runtime --features toolkit-sql sql_tests`
   - `cargo clippy --locked -p elitea-agent-runtime --features toolkit-sql --all-targets -- -D warnings`
   - `cargo deny --manifest-path libs/rust/Cargo.toml --all-features check advisories`
   - `cargo deny --manifest-path services/elitea-worker-rust/Cargo.toml --all-features check advisories`
   - `node scripts/ci/check-vendor-manifest-notes.mjs origin/main HEAD` and
     `bash scripts/ci/check-dependabot-coverage.sh`.
6. Drop the vendored copies and `.github/dependabot.yml` ignore entries once
   upstream `sqlx` provides separated `connect_addr` dialing and environment-free
   PostgreSQL options.

## A vendored manifest needs its note

A pull request that changes `<crate>/Cargo.toml` or `<crate>/Cargo.toml.orig`
here must also add a line to this file that names `<crate>`.
`scripts/ci/check-vendor-manifest-notes.mjs` (dependency-scanning.yml) fails it
otherwise. PR #1547, a Dependabot group, bumped `quick-xml` inside
`calamine/Cargo.toml` through a path dependency, and the copy stopped
compiling. `.github/dependabot.yml` excludes this directory in every cargo
entry, and the gate holds even if Dependabot reaches a vendored manifest anyway.
Revert such a scanner change. A dependency of a copy moves in a re-vendor, as
described in "Moving zip" above.

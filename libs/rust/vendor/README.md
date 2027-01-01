# Vendored crates

## Why no `Cargo.lock`

A vendored copy drops the archive's `Cargo.lock`. The lockfile of a published
crate pins every dev-dependency and optional feature, most of which no build
here compiles, and GitHub's dependency graph reads every `Cargo.lock` in the
repository, so it raised alerts for code that does not ship. Cargo ignores the
lockfile of a path dependency (each consuming workspace's `Cargo.lock`
resolves the crate's dependencies), so removing it changes nothing in the
build. `vendor/rustfmt.toml` keeps `cargo fmt --all` (which also formats path
dependencies) from rewriting the copies.

## `leiden-rs` — from crates.io since 2026-12-23 (no copy here)

Leiden community detection (ADR-0026 decision 6), shared since ADR-0027.
Nothing calls it directly: `elitea-graph-algos` (`leiden::partition`) is
its one caller, and the engines reach it through that crate — DeepWiki's
Phase 3 through `graph::clustering::LeidenPartitioner`.

This was a vendored copy because it is a single-author crate whose repository
is on gitcode, not GitHub. The copy equalled the published archive byte for
byte (only the archive's `Cargo.lock` was removed, and cargo never reads that
file of a dependency), so it protected nothing the registry pin does not: a
published crates.io version cannot be replaced, and each `Cargo.lock` stores
the archive digest, so a changed archive fails every locked build. Only a
crate that disappears from the registry is not covered; the digest below
lets anyone check a copy of the archive.

| | |
| --- | --- |
| Dependency | `leiden-rs = { version = "=0.8.1", default-features = false }` in `libs/rust/graph-algos/Cargo.toml` |
| Archive SHA-256 | `c7bbf4703fdbd25078c1842083c8f4e5551ed118a9d00342e309fee0bea46d42` (equals the crates.io index `cksum` and the `checksum` in every `Cargo.lock`) |
| Upstream commit | `fad950eea78feab2c9a839c93986edc3ac8d716f` (`.cargo_vcs_info.json`), `https://gitcode.com/lileeei/leiden-rs` |
| Licence | `MIT OR Apache-2.0` (both allowed by `deny.toml`) |

**Review (2026-10-05, of the same bytes).**

- `unsafe`: none. `src/lib.rs` has `#![deny(unsafe_code)]` and no file
  contains an `unsafe` block.
- Used: `GraphDataBuilder` (CSR build, undirected; a self-loop counts twice
  in the degree, as in igraph), `Leiden::run`,
  `Leiden::run_with_initial_partition`, `QualityType::RBConfiguration`
  (`Σ_c [e_c − γ·K_c²/(4m)]`, the same objective as leidenalg's
  `RBConfigurationVertexPartition`).
- Randomness: `StdRng::seed_from_u64(seed)`; the OS generator is used only
  when no seed is given, and the engine always gives one.
- I/O, network, environment, threads: none in the paths used.
- No default features: no `cli` (clap), no `rayon` (the algorithm runs on one
  thread, so a seed gives one result on every machine), no `gryf`.

Updating: change the version in `libs/rust/graph-algos/Cargo.toml`, update the
table, and run `cargo test --test phase3_golden` in
`services/elitea-deepwiki-engine` (its committed digests move when the
partitions move).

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
For native Python Code, `docker_code_jobs.rs` also holds the wheels volume
(`provision_code_job_with_wheels`): a per-job volume named `elitea-code-wheels-<job key>`
that an unprivileged hydrator container fills from the prepared bundle, mounted
read-only at `/workspace/wheels` in the Code container. `terminate_code_job`
and `remove_code_job` remove it again, and removal ignores a volume that is already
gone. Its tests are not among the opt-in real-container tests yet. When you re-sync
the crate from upstream, keep this volume code with the rest of `docker_code_jobs.rs`.
Its native bundle transfer (`docker_dependency_content.rs`) admits the bundle
kind `node` next to `deno` and `cargo` for native Node.js Code, through the
helper `native_kind_admitted`, which has a test. When you re-sync the crate,
keep that kind.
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
`requires_confirmation_for_call` is the same check with the id of the call, and
the loop asks it at both places; its default is `requires_confirmation`. The
worker's check of a webhook grant overrides it (ADR-0069 decision 14.2a).
`refusal_for_call` is asked once when the confirmation of a call is settled, and
before the call takes a concurrency permit: with `Some(text)` the call is answered
with that text and the tool does not run. Its default refuses nothing. The worker's
check of found tools overrides it (ADR-0080): what was allowed when the card was
shown can be forbidden when the person answers.

`answer_at_step_limit` (an answer when the steps are used up) adds an opt-in to
`LlmAgentBuilder`. On the last permitted step of a run that has tool results, the
loop appends one user message with the given instruction and sets the
`elitea_tool_choice` extension of the request to `none`; the model routes keep the
tool definitions and send `tool_choice: none`. A tool call in the reply is
dropped, a reply with no text ends the run with the `Max iterations` error as
before, and a reply with text is followed by one marker event
(`elitea_step_limit_answer` in its provider metadata). Unset, nothing changes.
The covering tests are in `services/elitea-worker-rust` (`agents/session_tests.rs`),
because the tests of this crate are not built.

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

`free_iteration` (ADR-0073, tools on demand) gives the loop a check that is asked,
with the names of a step's calls, once the step's tool results are in the history
and before the steering safe point. When it answers `true` the step is given back
to `max_iterations`. Elitea answers `true` for a step that only called
`read_tools`, within the limits of the tool surface control (5 in a row of history,
20 in a run). Unset, nothing changes. The compile-time guard in
`elitea-agent-runtime` names it.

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

## `zavora-slide/`, `zavora-slide-render/`, `zavora-slide-pdf/` — zavora-slide 0.2.0 with three patches

Patched copies of three published 0.2.0 crates (ADR-0032 Risks and decision 5),
applied through `[patch.crates-io]` in `libs/rust/Cargo.toml` and
`services/elitea-worker-rust/Cargo.toml`. Only `elitea-office-core` names them
(through `zavora-slide`); the exact `=0.2.0` pin and the isolation test that
reads the lock are unchanged, because the patched crates keep their version.
The other four crates of the family (`zavora-slide-layout`, `-oxml`, `-opc`,
`-xlsx`, all 0.2.0) come from the registry. The desktop host does not link any
of them (no `toolkit-office`).

| Crate | Archive SHA-256 (crates.io) | Tree digest (files) |
| --- | --- | --- |
| zavora-slide 0.2.0 | `83c634f792decd833f9202c2025e12468e244864fd495274a0cd8f66c97e8a28` | `b6b059a353c9963b74acc3bb0627cacdbcf9b8630bc6d25deac013ec54f56bb2` (55 files) |
| zavora-slide-render 0.2.0 | `45bb9329f000e614161f6cdec5826023079276f0b4fd4c3a9ba541445cf1ff17` | `842dddc1ca4ab2c85d2ba98f87d2150e0c61c3324cff19a28b05405cda3781ba` (8 files) |
| zavora-slide-pdf 0.2.0 | `a7b2f30895348b4102fdb9ed3e1d052977302ba87029d6fd348f798399a4bb62` | `1f053f311cc4fe2161c135de6293c982e236049432019fe21017d833f33ac58e` (6 files) |

Upstream commit `4deeb77c32b01bf9f6f4288c5998e9a1335a6e3b`
(`.cargo_vcs_info.json`, `crates/zavora-slide`, `-render` and `-pdf`),
`https://github.com/zavora-ai/zavora-slide`. Published 2026-12-07, not yanked,
owner `jkmaina`, licence `MIT OR Apache-2.0` (their `Cargo.toml`),
`rust-version` 1.94.1. Each archive's `Cargo.lock` is removed (as in "Why no
`Cargo.lock`" above); every other file is the archive's, byte for byte, except
the files below. Tree digest command: see **Verify**.

| File | Change | Why |
| --- | --- | --- |
| `zavora-slide-render/src/lib.rs`, `zavora-slide-render/src/text_shaper.rs`, `zavora-slide-pdf/src/lib.rs` | The three `load_system_fonts()` calls are removed; the bundled Liberation Sans face is the only font. | A render or PDF depended on the fonts of the host it ran on, so previews differed between machines and a deck that names a font the host has was drawn and measured with it. 0.2.0 still scans the system fonts (it only builds the database once per process). Decks that name fonts we do not bundle (Calibri, Arial, others) render with the bundled substitute. `office-core/tests/vendor_patches.rs` fails if any vendored crate calls `load_system_fonts` or `load_fonts_dir`. |
| `zavora-slide/src/slide.rs` | New `Slide::table_set_cell_paragraphs` (about 45 lines): one paragraph per entry, an empty entry stays an empty paragraph, each copied from the cell's first paragraph. | `table_set_cell_text` writes a single paragraph, so a cell with several paragraphs lost its structure on any edit. `office-core/src/deck.rs` `Deck::set_cell_paragraphs` calls it; `office-core/tests/facts.rs` `a_cell_keeps_one_paragraph_per_line` checks it. |
| `zavora-slide/src/from_dom.rs` | `push_table` sums, multiplies and offsets the widths and heights a table states with saturating arithmetic. The `gridSpan` walk is unchanged; the office-core gate (`TableSpan`, 1000) bounds it before the file gets here. | Table sizes come from the file; the copy computes them with saturating arithmetic. `vendor_patches.rs` `a_table_with_very_large_sizes_is_drawn` pins it. |

**What the 0.1.1 copy carried that is gone.** 0.1.1 had a splice in
`overlay_package` (tables, charts and pictures added to an opened slide survived
a save), `Table::graphic_frame_xml` made `pub(crate)` for it, and an
`add_bullets` change for a slide with no body placeholder. 0.2.0 holds every
slide as XML, so the save keeps what the file held and what was added
(`Slide::add_table`, `add_image`, `set_background` and `add_chart` on an opened
slide are fixed upstream), and `add_bullets` adds a body placeholder.
`vendor_patches.rs` `tables_and_charts_added_to_opened_decks_survive_and_keep_what_was_there`
(a table, a chart, a picture and text across four sessions, unique shape ids)
passes on the stock crate, which is the proof that nothing is lost.

**What a user sees.** A preview or a PDF now draws charts from their cached
values, pictures, tables and backgrounds of an opened deck, preset shapes and
paragraph spacing (0.1.1 drew a grey box for a chart and dropped pictures of an
opened deck). Bullets added to a slide with no body get a real body placeholder
that inherits the master's list style, not a text box with a typed bullet.
Applying a theme, changing the slide size or adding the first notes to an
opened deck edits the file in place, where 0.1.1 rebuilt it from its text and
lost pictures, tables and charts. `to_markdown` keeps titles and tables. A
slide authored in the session now takes run-level edits (`Deck::run_count`
answered `Unsupported` for it before). A JPEG picture is declared in
`[Content_Types].xml` for its own extension, which ends PowerPoint's repair
prompt. Shape indices are one space for every call.

**What the patches do not fix.** The pptx toolkit still guards what it can
(`families/pptx/ops.rs::save_guarded`): it reopens the saved file, compares what
it holds with what the file held before, and refuses the edit (nothing is
written) if anything was lost.

**Verify** (from `libs/rust`).

```bash
for c in zavora-slide zavora-slide-render zavora-slide-pdf; do
  curl -sL https://static.crates.io/crates/$c/$c-0.2.0.crate -o /tmp/$c.crate
  shasum -a 256 /tmp/$c.crate                       # the archive SHA-256 above
  tar xzf /tmp/$c.crate -C /tmp && rm /tmp/$c-0.2.0/Cargo.lock
  diff -r /tmp/$c-0.2.0 vendor/$c                   # only the files in the table
  (cd vendor/$c && find . -type f | LC_ALL=C sort | xargs shasum -a 256) | shasum -a 256
done
```

**Updating.** Replace the directories with the new archives, re-apply the
changes (each is marked by an "Elitea patch" comment), update the tables, and
rerun `cargo test -p elitea-office-core` (the hostile corpus, the isolation test
and `vendor_patches`). Drop a patch when the upstream release carries an
equivalent, verified by the same tests. The three upstream submissions are
written in `docs/upstream-patches/zavora-slide/`.

## `zavora-docx-opc` and `zavora-docx` — from crates.io since 2026-12-23 (no copy here)

The OPC reader and writer under `zavora-docx`. `elitea-office-core` reaches it
through `zavora-docx = "=0.2.0"`; nothing names it directly.

This was a patched copy of `zavora-docx-opc` 0.1.4 on `zip` 9.
The three changes in it went upstream as
https://github.com/zavora-ai/zavora-docx/pull/3 (merged 2026-12-06) and are in
the published 0.2.0 in the same form, so the copy is deleted:

| Our change in the copy | In 0.2.0 |
| --- | --- |
| `zip` 8.1 to an exact 9 pin | `zip = "9.9"`. `^9.9` accepts our `=9.10.1` (it would not have accepted the former `=9.1.3`). |
| `zip` with `default-features = false` and `features = ["deflate"]` | The same block. The release notes say `zip` "is built with only its `deflate` feature". |
| `OpcPackage::from_reader` reads `entry.name()?` | The same line (`src/package.rs`), so a name that does not decode fails the open with `OpcError::Zip`. |

`zavora-docx-opc` 0.2.0 needs `zavora-docx` 0.2.0 (the other way round, 0.1.4
of `zavora-docx` takes only `zavora-docx-opc` `^0.1.4`), so the docx family
moves as a set: `zavora-docx`, `-html`, `-layout`, `-opc`, `-oxml` and `-pdf`,
all 0.2.0, published 2026-12-07, not yanked, owner `jkmaina`, `MIT OR Apache-2.0`,
`rust-version` 1.94.1. The lock moves those six packages and nothing else.

| Archive | SHA-256 (equals the crates.io index `cksum` and every `Cargo.lock`) |
| --- | --- |
| `zavora-docx-opc` 0.2.0 | `79e9de5e727133b1fccbf98d26dad1dbe40b47fb5a09f4af00a3324d359b6dd7` |
| `zavora-docx` 0.2.0 | `0b6dcb1363179fde633df25aaaabafe5781f9211166d9d3938e9abc4cf120893` |

What a user sees: a new document declares Word 2013 compatibility, so Word opens
it without "Compatibility Mode" (`tests/docx_output.rs`); opening a package is bounded by
`ReadLimits` (10,000 entries, 512 MiB a part, 1 GiB in all) on top of the
platform's own bounds; HTML output drops script-capable links; zip entries
carry the fixed 1980-01-01 timestamp. `OpcError::Zip` and `OpcError`'s new
`LimitExceeded` variant are `to_string()`ed by `elitea-office-core` like
every other library error.

## `zavora-slide-opc`, `zavora-slide-xlsx`, `zavora-slide-layout`, `zavora-slide-oxml` — from crates.io since 2026-12-23 (no copy here)

The OPC reader and writer and the embedded-workbook builder under
`zavora-slide`, and its layout and XML crates. `elitea-office-core` reaches
them through `zavora-slide`; nothing names them directly.

`zavora-slide-opc` and `zavora-slide-xlsx` were copies of 0.1.1 on `zip` 9.
`zavora-slide-xlsx` differed only in its `Cargo.toml` (`zip` 8.1 to an exact 9
pin; the sources were byte-identical to the archive), and `zavora-slide-opc`
added `entry.name()?` to `OpcPackage::from_reader`. Both went upstream as
https://github.com/zavora-ai/zavora-slide/pull/3 (merged 2026-11-03) and are in
0.2.0: `zip = "9.1"` with `default-features = false` and `features = ["deflate"]`
(`^9.1` accepts our `=9.10.1`, and the feature set equals the one
`elitea-office-core` declares, so the lock gains no `zip` feature), and
`entry.name()?.into_owned()` in `src/package.rs`, so a name that does not decode
fails the open with `OpcError::Zip`.

| Archive | SHA-256 (equals the crates.io index `cksum` and every `Cargo.lock`) |
| --- | --- |
| `zavora-slide-opc` 0.2.0 | `a158c1202d0fc0247f22170c2acf00f85b1ae631040fef68e7709335a4434a60` |
| `zavora-slide-xlsx` 0.2.0 | `307958e460b3835576544c8a813e856b2f58691dd2f48201b4f924b5c653160e` |
| `zavora-slide-layout` 0.2.0 | `a2fa528a4d8481e6773ccaddd9af307e4281f16f2504358effcc54820d8193ea` |
| `zavora-slide-oxml` 0.2.0 | `a357b2f22a4afb0c1815506111de74c81671b662d9adb9ce707dec0c21f508d3` |

All four: published 2026-12-07, not yanked, owner `jkmaina`,
`MIT OR Apache-2.0`, `rust-version` 1.94.1. 0.2.0 opens a package under
`PackageLimits` (20,000 entries, 512 MiB a part, 2 GiB in all), on top of the
platform's own bounds. The lock moves `zavora-slide-layout` and `-oxml` from
0.1.1 to 0.2.0, adds the other two from the registry, and nothing else.

## `calamine/` — calamine 0.36.2 (upstream 0.36.1 + zip 9 + quick-xml 0.42)

The XLSX, XLSB, XLS and ODS reader. `xberg` 1.3.10 pulls it in as an optional
dependency; `libs/rust/doc-extract` pins `xberg` at `=1.3.10`. Nothing in this
repository names `calamine` directly.

**Why vendored.** The published 0.36.1 requires `zip ^8.6`, and it resolves
`zip` 8.6.0. The nightly image scan fails that version: CVE-2026-115905
(CRITICAL, fixed in 9.0.5) and CVE-2026-115907, CVE-2026-115908 and
CVE-2026-115909 (HIGH, fixed in 9.0.0). Upstream 0.37.0 moves to `zip` 9, but
`xberg` requires `calamine ^0.36.1`, which excludes 0.37.0. 0.36.1 is the last
release of the 0.36 line. A copy here moves the crate to `zip` 9.10.1, the
version every direct declaration in this repository already pins.

| | |
| --- | --- |
| Source | `https://static.crates.io/crates/calamine/calamine-0.36.1.crate` |
| Archive SHA-256 | `5fa68281b1a76b54a62156474adb06bb380a67e07dd60656e3217152b42183f3` (equals the crates.io index `cksum`) |
| Upstream commit | `0a24c2a9f1e38c0932c1299e633270dc730db505` (`.cargo_vcs_info.json`), `https://github.com/tafia/calamine` |
| Tree digest | `9980d62b2b0d01812cb66ad71e83699fcfd11594310d9e59c9ebce1f0c6dfa36` (44 files; command below) |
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

The copy stays on `quick-xml` 0.42 until an `xberg` release admits 0.43. Moving it earlier would keep two versions in the lock and need a source port that CI has not compiled.

**Changes.** Nine files, plus the removed lockfile. Every other file is the
archive's, byte for byte.

| File | Change | Why |
| --- | --- | --- |
| `Cargo.toml`, `Cargo.toml.orig` | `zip` moves from `8.6` to `=9.10.1`. | zip 8.6.0 carries the four CVEs above. The feature set is unchanged: `default-features = false`, `features = ["deflate"]`. The requirement is exact, not a caret: `^9.10.1` let elitea-inventory-engine and the desktop doc-extract-sidecar, which reach zip only through this crate, resolve a later, unvetted 9.x on the next `cargo update` (scripts/ci/check-zip-pin.sh). |
| `Cargo.toml`, `Cargo.toml.orig` | `version` moves from `0.36.1` to `0.36.2`. | The patch must stay inside `^0.36.1`. The new patch level marks the copy in `cargo tree` and in each lock. |
| `src/utils.rs` | `build_zip_path_cache` keeps its 0.36.1 signature (`HashMap<String, String>`, not fallible) and skips a `file_names()` item that is an error. A test module, `zip_path_cache_tests`, adds `a_non_utf8_entry_name_does_not_abort_the_cache` and the fixture helper that the xlsx test uses. | zip 9 returns `ZipResult<Cow<'_, str>>` for each entry name. zip 8 returned `&str` and never refused a name. Upstream 0.37.0 applies `?` there, so one entry name that does not decode aborts the open of the whole `.xlsx` or `.xlsb`. A lookup of a skipped entry falls back to the path itself, as for any absent entry. |
| `src/xlsx/mod.rs` | `read_pictures` skips an entry whose `zfile.name()` is an error. A test, `a_workbook_with_a_non_utf8_entry_name_opens`, opens a minimal workbook that also holds the entry name bytes `xl/\xff\xfe-opaque.bin`, and reads its sheet. | `ZipFile::name` is now fallible. A name that does not decode cannot match a media path. Without the skip, one odd entry fails the read of the workbook. |
| `src/xlsb/mod.rs` | `read_pictures` skips an entry whose `zfile.name()` is an error. | The same change. |
| `src/ods.rs` | `read_pictures` skips an entry whose `zfile.name()` is an error. | The same change. |
| `Cargo.toml`, `Cargo.toml.orig` | `quick-xml` moves from `0.41` to `0.42`. | The nightly Dependabot group of PR #1561 moved it. `xberg` 1.3.10 requires `quick-xml ^0.42.0`, so the copy now shares the `quick-xml` that `xberg` resolves. |
| `src/attrs.rs`, `src/formats.rs`, `src/ods.rs`, `src/utils.rs`, `src/xlsb/mod.rs`, `src/xlsx/cells_reader.rs`, `src/xlsx/mod.rs` | The upstream `quick-xml` 0.42 port, https://github.com/tafia/calamine/pull/711 (merge commit `0af05f4f6030351e3b8a999ea0810c8618368776`, in 0.37.0), applied as is. One hunk (`workbookPr` in `src/xlsx/mod.rs`) is applied by hand: it keeps the 0.36.1 rule that an absent `date1904` clears the flag. | quick-xml 0.42 decodes names and attribute values to `str` (`local_name()`, `raw_attr()`, `xml10_content()`) and removes `Decoder` from attribute decoding. The 0.36.1 code does not compile on 0.42. |

Each source change carries an "Elitea patch (zip 9)" comment. zip 9.10.1 reads
a name that is not UTF-8 as CP437, which maps every byte, so on 9.10.1 the skip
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

## `zavora-xlsx` — from crates.io since 2026-12-23 (no copy here)

The xlsx library under `elitea-office-core`. Only that crate names it
(`zavora-xlsx = { version = "=0.2.0", default-features = false }`).

This was a patched copy of 0.1.2 on `zip` 9. Every change in it went upstream
as https://github.com/zavora-ai/zavora-xlsx/pull/2 (merged 2026-12-07) and is
in the published 0.2.0 in the same form, so the copy is deleted:

| Our change in the copy | In 0.2.0 |
| --- | --- |
| `zip` 2 to `zip` 9, exact pin | `zip = "9.1"` with `deflate-flate2-zlib-rs` only. `^9.1` accepts our `=9.10.1`, and the feature is part of the `deflate` that `elitea-office-core` already enables, so the lock gains no `zip` feature. |
| `ZipReader::new` skips an entry whose name does not decode | The same `if let Ok(name) = entry.name()` (`src/zip/zip_reader.rs`). |
| The pass-through scan fails the open with `Error::Zip` on a name that does not decode; the pictures scan skips it | The same, in `src/workbook/mod.rs` (CHANGELOG 0.2.0, Changed). |
| `unwrap()` after `name()` in 10 tests, `create_dir_all` in 10 tests and 1 example | Both are in the 0.2.0 tests. Registry crates build no tests, so this is moot for us. |
| `tests/passthrough_survives_a_round_trip.rs` | Not upstream. The proof moved to `libs/rust/office-core/tests/xlsx_passthrough.rs` (it runs through `Workbook::open` and `save` of the crate that names the library). |

| | |
| --- | --- |
| Archive SHA-256 | `3ee47eba7c92e53d293b7ef51945269ebfac50b204e1922c6b77f4c810c5f211` (equals the crates.io index `cksum` and the `checksum` in every `Cargo.lock`) |
| Published | 2026-12-07, not yanked, owner `jkmaina` (the owner of every zavora crate we use) |
| Licence | `Apache-2.0`; `rust-version` 1.89 (the repository is on 1.99) |

What a user sees: a formula that this platform writes without a known result
is saved without a cached value (0.1.2 saved `0`), so a reader that does not
recalculate shows an empty cell and not a wrong `0`; our own reads show the
formula text. `Error::Zip` carries `zip` 9's error, which `elitea-office-core`
already printed with `to_string()`. The lock moves `atoi_simd` 0.16.1 to
0.18.1 and nothing else.

## `agent-desktop/` — agent-desktop 1.2.0 (`core`, `macos`, `windows`, `linux`) with seven patches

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
| Tree digest | `2c815f9b44a6a8b9e03eebe00ddc5d9149eaa0d3b917d069da4c6eebb4538252` (1429 files, 9.1 MB, after the patches; command below) |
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
7. `AtomicUsize::fetch_update` and `AtomicU8::fetch_update` are called by
   their new name, `try_update`, in `macos/src/system/launch_completion.rs`,
   `linux/src/input/x11/progress.rs` and `linux/src/system/x11/bounded.rs`.
   Rust deprecated the old name, so each build printed a warning (#2320). The
   arguments, the result and the behaviour are the same.

The four `Cargo.toml` files are rewritten as standalone manifests:

- the `workspace = true` keys are written out with the upstream root's values;
- `rust-version` is 1.89, the upstream value, in core and windows, and 1.95
  in macos and linux, where `try_update` is stable (patch 7); both are at or
  below the `rust-toolchain.toml` pin;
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
  `futures-lite`, `png`) stay exact;
- linux pins `zbus` at 5.19.3, not upstream's 5.19.0, for the fixes of
  RUSTSEC-2026-0724, RUSTSEC-2026-0740, RUSTSEC-2026-0741 and
  RUSTSEC-2026-0752. `desktop-control` has the same pin.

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

`zip` is pinned exactly, `=9.10.1`, in every manifest that names it: the host
crates and the one vendored copy that takes it (`calamine`). The zavora crates
that were copies for the same reason (`zavora-xlsx`, `zavora-docx-opc`,
`zavora-slide-opc`, `zavora-slide-xlsx`) take `zip` 9 from the registry now
(`^9.1` for the xlsx and slide crates, `^9.9` for the docx family), so a `zip`
bump no longer touches them; a bump past what they accept (a `zip` 10) would.
`scripts/ci/check-zip-pin.sh` fails when two manifests disagree, when a pin is
not exact, or when a lockfile resolves another `zip`. Dependabot cannot edit a
vendored manifest, so `.github/dependabot.yml` ignores `zip` in every cargo
entry: a scanner bump of the host pins alone fails resolution against the
vendored pin and turns the shared nightly group PR red.

A `zip` bump is a re-vendor, in one reviewed PR:

1. Move every `=9.10.1` in `git grep -lF '"=9.10.1"' -- '*Cargo.toml'` to the new
   version, the vendored `Cargo.toml` and `Cargo.toml.orig` files included.
2. Run `cargo update -p zip --precise <version>` in each workspace that
   `check-zip-pin.sh` lists, and run that script.
3. For each vendored copy, run its **Verify** block above, refresh its tree
   digest, and record any API change in its table.
4. Run `cargo test --locked -p elitea-office-core` from `libs/rust`.

Last move: 2026-12-23, from `=9.1.3` to `=9.10.1`. It changed only the pin in
`calamine/`, `zavora-xlsx/`, `zavora-docx-opc/`, `zavora-slide-opc/` and `zavora-slide-xlsx/`;
no source line of a copy changed.

## `sqlx-postgres/` — SQLx 0.9.1 with environment-free options; `sqlx-mysql` from crates.io

A patched copy of `sqlx-postgres 0.9.1`, applied via `[patch.crates-io]` in
`libs/rust/Cargo.toml` and `services/elitea-worker-rust/Cargo.toml`. The
inventory and DeepWiki engine workspaces use the registry crate.

**What went away (0.9.0 to 0.9.1).** The 0.9.0 copies of `sqlx-postgres` and
`sqlx-mysql` carried a `connect_addr` patch: the egress guard resolves and checks
a host itself, then must dial that exact IP (no second lookup) while TLS still
verifies the certificate against the original name. SQLx 0.9.1 has this in the
stock crates (its changelog, #4514 and #4529), so that patch and the whole
`sqlx-mysql` copy are gone. `elitea-agent-runtime` (`toolkit-sql`) now uses:

- PostgreSQL: `PgConnectOptions::hostaddr(ip)`, which dials the IP and keeps
  `host` for SNI and `VerifyFull`.
- MySQL: `.host(<checked IP>)` (the dial target) and
  `.tls_sni_servername(<original name>)` (the name the certificate is verified
  against under `VerifyIdentity`).

**What stays, and why.** Upstream `PgConnectOptions::new_without_pgpass` (and
`new`) still read the ambient `PGSSLROOTCERT`, `PGSSLCERT` and `PGSSLKEY` (and
the other `PG*` variables) of the worker process, and no stock constructor skips
them. A tenant-chosen server must not be offered a file that the operator named
for the platform's own database, so the copy adds one constructor and four
getters, all in `src/options/mod.rs`; every other file is the archive.
`stream.rs` and all of `sqlx-mysql` are stock (the MySQL driver reads no
environment variable). Refusing at run time when one of the three variables is
set was weighed and rejected: it would switch the toolkit off for any worker
that sets one of them for its own database.

| | |
| --- | --- |
| Upstream repository | `https://github.com/launchbadge/sqlx` |
| Published commit | `30f4eae0793ecaafbf6808623c84ff57e8001222` (`.cargo_vcs_info.json`) |
| `sqlx-postgres 0.9.1` archive SHA-256 | `b0e9e02f764a1fe640eeefc8eb33eeddd274204654ec9f2db8ff851a1dee2364` (equals the crates.io index `cksum` and the `checksum` in every `Cargo.lock`) |
| Licence | `MIT OR Apache-2.0` |
| Changes | Removed the archive's `Cargo.lock` and `.cargo-ok` (see "Why no `Cargo.lock`" above). In `src/options/mod.rs`: `PgConnectOptions::new_without_env()` (no `PG*` variable, no `.pgpass`, no OS user name, no Unix socket), `get_hostaddr()`, and `has_ssl_{root_cert,client_cert,client_key}()`. |

**Compile-time guard.** `elitea-agent-runtime` calls
`PgConnectOptions::new_without_env`. Any workspace that enables `toolkit-sql`
without the `[patch.crates-io]` entry fails to compile.

**Host names that start with `/`.** Stock 0.9.1 routes such a host to a Unix
socket before it looks at `hostaddr` (the 0.9.0 copy let the pinned address
win). `SqlToolkitConfig` refuses every host that is not a DNS name or an IP
literal (`validate_host`), so no tenant value reaches that path; a test pins it.

**Re-vendoring on a `sqlx` update / security fix.**

1. Download `sqlx-postgres-<ver>.crate` from `https://static.crates.io/crates/`
   and record its SHA-256 and `.cargo_vcs_info.json` commit in the table above.
2. Replace `libs/rust/vendor/sqlx-postgres/` with the extracted archive and
   remove its `Cargo.lock` and `.cargo-ok`.
3. Re-apply the additions to `src/options/mod.rs` (the constructor before
   `apply_pgpass`, the getters after `get_options`); keep every other file
   identical to the archive.
4. Bump `sqlx` consistently in `libs/rust/agent-runtime/Cargo.toml`,
   `libs/rust/pg-migrate/Cargo.toml` and `services/elitea-worker-rust/Cargo.toml`
   (`sqlx` pins `sqlx-postgres` and `sqlx-mysql` with `=`, so the copy and the
   registry crates move together), and refresh the two lockfiles.
5. Verify before merging:
   - `cargo test --locked -p elitea-agent-runtime --features toolkit-sql sql_tests`
   - `cargo clippy --locked -p elitea-agent-runtime --features toolkit-sql --all-targets -- -D warnings`
   - `cargo deny --manifest-path libs/rust/Cargo.toml --all-features check advisories`
   - `cargo deny --manifest-path services/elitea-worker-rust/Cargo.toml --all-features check advisories`
   - `node scripts/ci/check-vendor-manifest-notes.mjs origin/main HEAD` and
     `bash scripts/ci/check-dependabot-coverage.sh`.
6. Drop the copy and the `.github/dependabot.yml` ignore entries once upstream
   `sqlx-postgres` has a constructor that reads no `PG*` variable.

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

## `tree-sitter-tsql/` and `tree-sitter-postgres/` — compacted SQL grammars

Vendored path dependencies of `libs/rust/code-parsers` for Level-2 SQL parsing
(`src/sql_ast/tsql.rs` and `src/sql_ast/postgres.rs`). Large SQL grammars expand
uncompressed dense parse tables into 15–19 MiB `.text`/`.rodata` payloads per
binary. Applying `grammar-grove/tree-sitter-sql@f0384a27255c26649cd55cea7217751a60b77cb3`'s
`scripts/compact-parser.py` (`DENSE_STATE_LIMIT = 256`, converting wide states to sparse
small-table representations without changing grammar rules or node types) plus gzip
compression (`parser.c.gz`, decompressed in `build.rs` into `OUT_DIR` with exact
byte-length and SHA-256 verification) keeps git objects small and cuts stripped binary
growth by ~22 MiB combined.

| Crate | Upstream Source | Revision / Version | Licence | Uncompacted `parser.c` | Compacted `parser.c` (`256`) | Compressed `.gz` | SHA-256 (`.gz`) / Unpacked SHA-256 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `tree-sitter-tsql` | `https://github.com/grammar-grove/tree-sitter-tsql` | `6c97face589f66440eaf95f5c8d83c538230b655` (`src/parser.c` SHA-256 `0623901ce7495d3291080138d9b9eb61c531e836f57d61fcefc44a1bd921da40`) | `MIT AND BSD-2-Clause` | 52,956,640 B | 40,008,084 B | 1,287,806 B | `.gz`: `e4e9708a3162a8fe2224e0cf9c0a4c55c9e5fcf6d16aebe51de7fab1f30ce12c`<br>unpacked: `aec17fe7192a067d0690bb1cf4dca32e41083433128de4d5762395617f6fbaa3` |
| `tree-sitter-postgres` | `https://static.crates.io/crates/tree-sitter-postgres` (`https://github.com/gmr/tree-sitter-postgres`) | `19.0.0` (`83c0cc2f4401d5e5944834a09d3f8c24184398fa`, crate SHA-256 `ee003d98a669c14ae898130211c06d5978b3ec715d01414e9741f5233ce139e5`, `postgres/src/parser.c` SHA-256 `3323887209035d7a8fc9a5df62b8a22d544e3f87c759597f49c84b524a601f52`) | `BSD-3-Clause` (`LICENSE` copied verbatim from upstream `83c0cc2f4401d5e5944834a09d3f8c24184398fa`, SHA-256 `b336477d5469bf335e7d173814e1da57d4f13c23968959a71523668ac4a9a6c2`) | 97,664,389 B | 56,532,219 B | 1,776,575 B | `.gz`: `917789fd8e193f0388605a908ec43d8d01114fa04239f8438b8cd1a6aecb73c3`<br>unpacked: `7c98c610435d8a1273efb03e793bfb880ca9f578aaafab3a4ea50ca50ee1a568` |

Exact compaction command from the upstream `grammar-grove/tree-sitter-sql@f0384a27255c26649cd55cea7217751a60b77cb3` checkout:

```bash
python3 -c '
import pathlib
s = pathlib.Path("scripts/compact-parser.py").read_text()
ns = {}; exec(compile(s.replace("DENSE_STATE_LIMIT = 1_200", "DENSE_STATE_LIMIT = 256"), "compact", "exec"), ns)
for p in ["tsql/src/parser.c", "postgres/src/parser.c"]:
    path = pathlib.Path(p)
    path.write_text(ns["compact"](path.read_text(encoding="utf-8")), encoding="utf-8")
' && gzip -9 -n tsql/src/parser.c postgres/src/parser.c
```

`compact-parser.py` (`DENSE_STATE_LIMIT = 1200`) SHA-256: `4e9cccfed8aa989f2f6ea81a0043665500e968903b4660b49b73ba1c25cfd479`. Re-running it with `DENSE_STATE_LIMIT = 256` against the upstream files reproduces both decompressed `parser.c` files byte-for-byte (`40,008,084 B`, SHA-256 `aec17fe7192a067d0690bb1cf4dca32e41083433128de4d5762395617f6fbaa3`; `56,532,219 B`, SHA-256 `7c98c610435d8a1273efb03e793bfb880ca9f578aaafab3a4ea50ca50ee1a568`).

**Exhaustive C `(state, symbol)` parse-table equivalence proof:** a C verification program linking both upstream uncompacted and compacted `TSLanguage` structs directly checked every `TSLanguage` scalar field (`abi_version = 15`), every expanded `(state, symbol)` cell (dense `ts_parse_table` and sparse `ts_small_parse_table` + `ts_small_parse_table_map`), `lex_modes`, `primary_state_ids`, `symbol_metadata`, `public_symbol_map`, `symbol_names`, `field_names`, and `external_scanner` state/symbol tables:

| Grammar | ABI | `state_count` | `symbol_count` | `large_state_count` (`orig -> comp`) | Total `(state, symbol)` cells checked | Non-zero cells | Table & metadata mismatches |
| --- | ---: | ---: | ---: | --- | ---: | ---: | ---: |
| `tree-sitter-tsql` | 15 | 22,597 | 915 | `9,224 -> 256` | 20,676,255 (`exact_val_eq = 20,676,255`) | 1,024,873 | 0 |
| `tree-sitter-postgres` | 15 | 17,061 | 1,276 | `5,388 -> 256` | 21,769,836 (`exact_val_eq = 21,769,836`) | 2,597,635 | 0 |

**Empirical size/speed trade-off (`DENSE_STATE_LIMIT = 256` vs uncompacted & `1200`)** and bit-for-bit S-expression (`ts_node_string`) equivalence (0 diffs across 23 T-SQL and 29 PostgreSQL corpus files):

| Variant | Compile time (`-O3`) | Stripped binary delta | 1 MiB parse time | AST S-exp diffs vs uncompacted |
| --- | --- | --- | --- | --- |
| `tsql` uncompacted | 2,781.7 ms | +19,419,880 B (18.52 MiB) | 90.92 ms | baseline |
| `tsql` `limit=1200` | 2,024.2 ms | +6,391,912 B (6.10 MiB) | 98.44 ms | 0 / 23 files |
| `tsql` `limit=256` (selected) | 1,912.0 ms | +4,889,320 B (4.66 MiB) | 100.06 ms | 0 / 23 files |
| `postgres` uncompacted | 4,208.2 ms | +15,143,200 B (14.44 MiB) | 70.14 ms | baseline |
| `postgres` `limit=1200` | 3,399.9 ms | +8,786,080 B (8.38 MiB) | 128.83 ms | 0 / 29 files |
| `postgres` `limit=256` (selected) | 3,728.8 ms | +7,498,144 B (7.15 MiB) | 101.84 ms | 0 / 29 files |

**Manifest & build notes (`tree-sitter-postgres`, `tree-sitter-tsql`).**

- `tree-sitter-postgres/Cargo.toml` defines optional feature gating (`[features] default = []; plpgsql = []`) so the unused `824,791 B` `plpgsql` C grammar and `LANGUAGE_PLPGSQL` binding are omitted from default builds; enabling `plpgsql` compiles them cleanly without changing `Cargo.lock`.
- `tree-sitter-postgres/LICENSE` preserves the upstream BSD-3-Clause licence and copyright notice from commit `83c0cc2f4401d5e5944834a09d3f8c24184398fa`.
- `tree-sitter-tsql/src/scanner.c` (SHA-256 `401f558384fdb0ca5ef2a9e3e3fc3af9e962e0957f1ee5b67405bfc992a99118`): includes only `"tree_sitter/parser.h"`, `<stdint.h>`, `<stdlib.h>`, `<wctype.h>`; uses `calloc`/`free` solely for scanner payload allocation; zero file, network, environment, or thread APIs.
- `tree-sitter-postgres/postgres/src/scanner.c` (`3fa1faa9817ee1fbddc3ef3bb9c05b70ade6c4d2f57f3b666f24fb6c789d7cfe`) and `plpgsql/src/scanner.c` (`d9d77aee3ac73319066b322dfd3c0a8e34fe86332ac7a9e92552e74cefe49513`, `plpgsql/src/parser.c` = `824,791 B` plain C): include only `"tree_sitter/parser.h"` and `<string.h>`; zero heap allocations or OS I/O.
- `unsafe`: limited to the `unsafe extern "C"` FFI `LanguageFn` wrappers inside the vendored binding crates (`elitea-code-parsers` keeps `unsafe_code = "forbid"`). Both `build.rs` scripts inspect `CARGO_CFG_TARGET_ENV` for target MSVC `-utf-8` flags, decompress using pure-Rust `flate2` (`rust_backend`, `default-features = false`), verify exact uncompressed byte counts (`40,008,084 B` and `56,532,219 B`) **and** full pure-Rust SHA-256 digests against hardcoded constants before compiling, and add to every `Cargo.lock` that links `elitea-code-parsers` (`libs/rust`, the desktop app, the DeepWiki engine, the Inventory engine and the worker) the two vendored packages and nothing else, except that the DeepWiki engine's lock also gains `flate2` with its backend (`miniz_oxide`, `adler2`, `simd-adler32`), which the other locks already held.


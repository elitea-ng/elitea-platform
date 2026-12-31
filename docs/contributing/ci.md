# How CI runs a pull request

A pull request runs the workflow `CI` (`.github/workflows/ci.yml`). It runs in two tiers and ends in one
verdict job, `ci-gate`.

## The two tiers

| Tier | Starts | What runs | Signal |
|---|---|---|---|
| Fast | Every push to the pull request | Static gates, Go lint (golangci-lint, govet included) and unit shards, web unit, typecheck and lint, Rust format and Clippy, the small contract suites, the dependency scanners | About 5 minutes to the first result |
| Heavy | Only when the pull request is **not a draft** and the fast tier passed | Web E2E (every lane, visual), web coverage, the Rust test chains, desktop, Helm and kind smoke, WebKit | About 35 minutes |

The path filter decides which jobs of a tier run. It lives in `scripts/ci/tier-paths.json`. A docs-only change
runs the docs and static gates and nothing else.

### Work as a draft, then mark ready

1. Open the pull request as a **draft**: `gh pr create --draft`.
2. Push until the fast tier is green. Only the fast tier runs while the pull request is a draft.
3. Mark it ready: `gh pr ready`. The event `ready_for_review` starts `CI` again. The fast tier runs first and
   the heavy tier follows.
4. A push to a ready pull request runs the fast tier, then the heavy tier. A newer push cancels the older run.

To go back to the fast loop, run `gh pr ready --undo`.

A draft never gets the heavy tier. This is on purpose: 43% of the runner time before this change went to runs
that a later push cancelled.

## `ci-gate`

`ci-gate` is the one verdict. It runs even when other jobs fail or skip (`if: always()`):

- A job that the path filter skipped counts as a success.
- A job that failed or was cancelled fails the gate.
- A job that should have run and did not (for example, a heavy job skipped because the fast tier failed) fails
  the gate as **missing**.
- One exception: `ci-web-e2e` reported as skipped, when `ci-build-once` succeeded and its lane filter
  (`scripts/ci/e2e-lane-filter.sh`) set `reaches-stack`, `reaches-model`, `reaches-handoff` and
  `reaches-sandbox` all to `false`. A chart-only pull request reaches `ci-web-e2e` through `deploy/**` but no
  lane in it, so every lane skips and GitHub reports the calling job as skipped. That skip is the lane
  filter's verdict. If `ci-build-once` did not succeed, or any of those outputs is missing or `true`, the skip
  still counts as missing.
- On a draft, ci-gate is skipped; fast-gate green means mark it ready. A skipped gate lets nothing through: a
  draft cannot be merged, and marking it ready (`ready_for_review`, one of `CI`'s trigger types) runs the
  workflow again on the same head, where ci-gate stays pending until the heavy tier finishes and then passes or
  fails on its result. (`scripts/ci/ci-gate.mjs` still fails a draft if it is ever run for one.)

- A run that a newer one superseded ends **cancelled** (grey), not red. When a new push or `ready_for_review`
  starts a newer CI run for the pull request, the `ci-<pr>` concurrency group cancels the older run, including
  its path filter (`changes`). Each gate then runs `scripts/ci/ci-gate-superseded.mjs` before its verdict. When
  the filter was cancelled **and** a newer `pull_request` run of the same pull request exists, the script
  force-cancels its own run, which is why both gate jobs hold `actions: write`. In every other case a cancelled
  filter fails the gate red: a timeout, the only run cancelled by hand, a fork's read-only token, or a listing
  that failed. A cancelled check never satisfies a required status check, so nothing passes by absence.
  `scripts/ci/check-tiering.mjs` refuses a gate without that step, with the step after the verdict, or without
  `actions: write`.

A required status check can point at `CI / ci-gate` alone. Since 2026-12-18 the ruleset of `main` requires it:
the check `ci-gate` from GitHub Actions, with 0 required approvals and an empty bypass list. A pull request
cannot merge until `ci-gate` passes, and nobody can skip it. One required approval comes later, just before
the factory GitHub App gets write access.

### A job GitHub never acquired

GitHub gives a hosted job three tries at a runner, five minutes apart. If no runner takes the job, GitHub ends
it as cancelled about 15 minutes after it was queued. The job has no runner and no steps, and it carries the
annotation "The job was not acquired by Runner of type hosted even after multiple attempts". None of our
workflows cancels a queued job: `cancel-merged-pr-runs.yml` cancels only the runs of a merged pull request,
and its 15-minute `timeout-minutes` limits its own job.

On 2026-11-23 this ended the macOS host job of `ci-desktop.yml` five times (PRs #2947, #2976, #2979, #2934 and
#2980). The cause was GitHub's macOS arm64 capacity, not our concurrency:

- Each of those jobs carried GitHub's notice "Due to capacity constraints, jobs targeting macOS arm64 runners
  may experience longer queue times".
- When each job was queued, none of our macOS jobs was running, and 3 to 17 of our hosted jobs were running,
  under the cap of 20.
- On the same day the macOS jobs that did start waited about 5 or 10 minutes, so they got a runner on the
  second or third try.

Two changes address it:

1. **Fewer macOS jobs.** A web change no longer starts `ci-desktop.yml`. Before, any change under
   `apps/elitea-web/src`, `vite.config.ts` or `libs/ts/client-core` started its four hosted jobs (the macOS
   host, two Windows jobs and one Linux job) just to build the desktop bundle. `ci-web.yml` `build` now builds
   that bundle on the pool for both brands (ELITEA and brand/sample). `ci-desktop` keeps the web paths the host
   itself reads:
   - the desktop entry `src/entries/desktop/**` (the host's tests read its i18n catalogues);
   - the desktop transport `src/shared/desktop/**`;
   - the lockfile, which pins the tsc that compiles the page scripts.

   Over 2026-11-20 to 2026-11-23, 37 of the 87 runs that started the macOS host would not start it now. Four of
   the five jobs GitHub never acquired came from those runs.
2. **One second attempt.** `ci-desktop.yml`'s macOS host (`desktop`) and `ci-local-tools-macos.yml`'s
   `seatbelt` each have a probe job (`host-runner`, `seatbelt-runner`, on the pool) and a second attempt
   (`desktop-second-attempt`, `seatbelt-second-attempt`). When the first attempt did not pass, the probe reads
   the API through `scripts/ci/runner-acquired.mjs`. The job counts as never acquired only when all of these
   hold: it had no runner, it ran no step, and it carries GitHub's annotation. In that case the second attempt
   runs the same steps once on `macos-latest`, from the same local action (`.github/actions/desktop-host-checks`,
   `.github/actions/local-tools-macos-checks`). The desktop one restores the same cache entry and never writes
   it. A job that ran and failed, timed out, or was cancelled by a newer push gets no second attempt. A second
   attempt is named after the first plus " — second attempt (the first got no runner)": the gate finds it by
   that name, and `runner-acquired.test.mjs` holds both workflows to it.

   **`abandoned`, not `cancelled` (#3979).** The jobs API reports a never-acquired job as `cancelled`, but in
   the expression context `needs.<job>.result` reads `abandoned`, a value GitHub does not document. The
   calling job in `ci.yml` reads `abandoned` too, and its `outputs` are empty. Run 49859250761 (PR #3928)
   shows both: the probe's `if` listed `failure` and `cancelled`, so it was false and the probe and the second
   attempt were skipped; and the old `verdict` job set `verdict=fail`, but `ci-gate` read `"outputs": {}`. So
   nothing compares a result with a list of failure words any more. A probe's `if` asks only whether the job
   did not pass (`!= 'success' && != 'skipped'`), and `ci-gate.mjs` treats every result other than `success`
   or `skipped` as "did not pass".

3. **The gate reads the jobs, not an output.** For every workflow in its `needs` that did not pass,
   `ci-gate` (and `fast-gate`) lists this run's latest jobs and judges each workflow
   (`judgeCalledWorkflow` in `runner-acquired.mjs`):

   - **pass**: every job of it that did not pass was never acquired, and its second attempt ran and passed.
     The gate counts the workflow as passed and posts a notice.
   - **not run**: every job that got no runner on its last try asks for a macOS or Windows machine, and
     nothing else of the workflow failed. The gate counts the workflow as passed and posts a warning that
     names the jobs. The pull request can merge without that check. The nightly runs of `ci-desktop.yml` and
     `ci-local-tools-macos.yml` on main test it, and a release builds the desktop app on both systems.
     A macOS or Windows job that ran and failed is **fail**, as before.
   - **no runner**: any other job got no runner on its last try (a second attempt that was never acquired either, or
     a never-acquired job with no second attempt). Nothing failed and nothing ran, so there is no verdict.
     The gate force-cancels its own run and ends grey, not red and not green, like a superseded run. A grey
     gate does not satisfy the required check, so the pull request cannot merge on it. Push again or re-run
     later.
   - **fail**: anything else, including any job that ran and failed. The gate is red. A failure anywhere
     is red even when another job had no runner.

   `pass` needs that evidence: a workflow that did not pass while every job of it reads success or skipped
   is `fail`. If the gate cannot read the jobs (no token, an API error), a workflow that did not pass fails
   the gate.

   Grey is left for a hosted Linux job that GitHub never acquired, for example a fork's pull request, whose
   jobs run on `ubuntu-latest`. Nothing of the change ran there, so red would be a failure that did not
   happen. To clear it, re-run the run's failed jobs (cancelled and never-acquired jobs re-run with them) or
   push again; the jobs that passed do not need to.

   macOS and Windows machines come only from GitHub, and we cannot add our own. In the last 60 `ci.yml` runs of
   2026-12-29, 30 macOS jobs ended without a machine (this count includes runs that a newer push cancelled)
   and 26 ran and passed. Waiting for them held pull requests that had nothing wrong. The trade-off: a break that only macOS or Windows can
   show may reach main, and the nightly run finds it. Before you merge a change to the desktop app with this
   warning, re-run the job if the change is specific to one of these systems.

The trade-off: in the never-acquired case the first job still shows in the check list as cancelled. That
mark is GitHub's, and `ci-gate` is the verdict.

### Logging in to ghcr.io

The pull request jobs that push or pull CI images (`ci-build-once`, `ci-web-e2e`, the `code-runner-images`
action) log in through `.github/actions/ghcr-login`, not `docker/login-action`. `docker/login-action` tries once.
A hosted runner's resolver sometimes times out on its first lookup of `ghcr.io`, and that one timeout failed a
whole build-once job (#3626). The local action retries up to five times with a growing pause, passes the token on
stdin, and fails after a second refusal of the credential (one `denied` is retried: ghcr.io and its token service
sometimes answer it for a moment). It has no post-job logout, so every job that uses it, directly or through
`code-runner-images`, ends with a `docker logout ghcr.io` step under `if: always()`. A new job that logs in to
ghcr.io on a pull request should do the same. The release workflows (`publish.yml`, the nightly scans) still use `docker/login-action`.

### Docker Hub

CI never pulls from Docker Hub directly. It pulls Docker Hub images through `mirror.gcr.io`, Google's public
pull-through cache of Docker Hub (#4000). Our workflows never log in to Docker Hub, and Docker Hub throttles
anonymous pulls per source address. Hosted runners share their addresses with everyone else's jobs. On
2026-12-16 every anonymous pull on them failed with `429 Too Many Requests: too many failed login attempts`: the
build-once bakes, `ci-browser-session`'s `# syntax=` frontend, the `postgres:18` service containers and kind's
node image. Nothing in the changes under test had run yet.

Why `mirror.gcr.io` and not copies on ghcr.io: the mirror serves any public Docker Hub image on demand, so there is
no copy job to keep in step with every tag and digest we use, no package to make public, and no credential. It
serves Docker Hub's own manifests, so a pinned `@sha256:` digest resolves to the same image. The Containerfiles
keep their plain Docker Hub names, which the release builds, Dependabot and `check-rust-toolchain.mjs` read. The
one ghcr.io copy, the BuildKit builder image (`mirror-buildkit.yml`), stays: the builder has to start before it
can be given a mirror.

Each way a job pulls takes the mirror differently, and `scripts/ci/check-dockerhub-mirror.mjs` (run in
`no-binaries.yml`) fails the pull request when one does not:

- **`services:`, `container:` and `docker://` images** are pulled before any step runs, so they name the
  mirror: `mirror.gcr.io/library/postgres:18` for an official image, `mirror.gcr.io/qdrant/qdrant:v1.19.2` for
  another. In the pool-empty expression only the image changes
  (`check-runner-routing.mjs` reads either spelling). These references have no Docker Hub fallback, so a new
  image or tag is checked against the mirror before it lands: `curl -fsI -H 'Accept:
  application/vnd.oci.image.index.v1+json' https://mirror.gcr.io/v2/library/postgres/manifests/18` answers
  200. The mirror fetches an image it has not cached on demand; every image named this way answered 200 when
  this was written, `kindest/node` by its digest included.
- **Release builds.** `publish.yml` builds through the same buildx mirror. A pinned digest is the same image
  either way. An unpinned base tag (`golang:1.27-trixie`, `node:26-alpine`) resolves through the mirror's copy
  of the tag, which can trail a fresh Docker Hub push by the mirror's refresh time. On 2026-12-16 the
  release Containerfiles' unpinned tags resolved to the same digests on both. A release that must have a base
  pushed minutes ago pins it by digest.
- **buildx builders.** Every `docker/setup-buildx-action` step passes
  `buildkitd-config-inline` with `[registry."docker.io"] mirrors = ["mirror.gcr.io"]`. That covers each `FROM`
  and the `# syntax=docker/dockerfile` frontend of a build on that builder (bake, `build-push-action`, the
  cache dance).
- **The Docker daemon.** A job that pulls through the daemon runs `./.github/actions/dockerhub-mirror` before
  its first docker step. That covers `docker pull`, `docker run`, `docker build` on the default builder,
  `docker compose` (the stack files and their third-party images), kind's side-loaded images, and the repo
  scripts that do these. The action adds `mirror.gcr.io` to the daemon's `registry-mirrors` and reloads it
  rather than restarting it, so a job's service containers keep running. The daemon still falls back to Docker
  Hub when the mirror does not answer. The check counts a step as a docker step when it runs docker, compose or
  kind, uses a `docker/*` build action on the default builder or `helm/kind-action`, sets `COMPOSE_BIN`,
  `CONTAINER_BIN` or `KIND_ENGINE` to docker, or runs a local action or a repo script that does any of these. A
  node, Python or TypeScript script counts when it starts docker with an argv such as
  `spawnSync("docker", ["run", …])` or defaults a container-CLI variable to docker, as the OTel collector checks
  in `helm-lint.yml` do. An explicit `docker.io/` reference is a Docker Hub pull like any other, and the daemon
  mirror covers it.
- **kind.** `helm/kind-action` names its node image through the mirror, with the digest the kind release pins.
  Bump it with the kind version.
- **The eng-runner pool** has no Docker daemon, and its services run as processes, so no pool job pulls an
  image. The mirror action does nothing there and on macOS and Windows runners. The pool's own images
  (`deploy/ci-runners/values-eng-runner.yaml` and `image/Containerfile`) come from ghcr.io and
  mcr.microsoft.com, and the check fails if one comes from Docker Hub.

A new job that runs docker adds `- uses: ./.github/actions/dockerhub-mirror` after its checkout (after
`eng-runner-env` on a routed job). A new service names its image through the mirror.

### Make `ci-gate` required (repository owner)

The ruleset of `main` already requires `ci-gate` (2026-12-18). Use these steps to check it, or to set it up
again on a fork or a new repository.

1. Open **Settings > Rules > Rulesets** and edit the ruleset that targets `main` (or create one).
2. Enable **Require status checks to pass**.
3. Add the check `ci-gate` (the app is GitHub Actions). Its full name is `CI / ci-gate`.
4. Do not add the individual jobs. `ci-gate` covers them and a skipped job would block the merge.

## Rules for a workflow

`scripts/ci/check-tiering.mjs` (run in `no-binaries.yml`) fails the pull request when:

- a heavy job has no `github.event.pull_request.draft == false` in its `if`;
- `ci-gate` does not list every other job of `ci.yml` in `needs`, or does not run with `if: always()`;
- a job of `ci.yml` has no entry in `scripts/ci/tier-paths.json`;
- a workflow starts on `pull_request` and is not a job of `ci.yml` (a new workflow would run untiered);
- a called workflow builds its concurrency group from `github.workflow`. In a called workflow that name is
  `CI`, so all called workflows would cancel each other;
- `ci-governed-conformance` is not started by a change to the worker's egress, governed or MCP code
  (`libs/rust/egress-guard`, `agent-runtime`'s `egress*` and `toolkits/{mcp,governed}*`, the worker's
  `protocol/egress.rs` and `governed*` modules) or to `deploy/docker-compose.governed.yml`
  (`GOVERNED_MUST_REACH`). PR #2976 changed that code and the job was skipped, so the governed stack's test
  hosts were refused as private addresses on main (#2981).

To add a workflow to the pull request pipeline:

1. Give it a `workflow_call` trigger. Keep its `schedule` and `workflow_dispatch` triggers.
2. Add a job to `ci.yml` named like the file, with `uses: ./.github/workflows/<name>.yml`, in the fast or the
   heavy tier. Copy a neighbour: a heavy job needs `[changes, fast-gate]`, and its `if` starts with `!cancelled() && needs.fast-gate.result == 'success'` before the draft condition. Without that, the implicit `success()` is false whenever any fast job was skipped (by its path filter, or by a ready run that reused the fast tier), and every heavy job is skipped with it.
3. Add the job to the `needs` of `ci-gate` (and of `fast-gate` for a fast job).
4. Add its paths and its tier to `scripts/ci/tier-paths.json`.

A change to `ci.yml`, to `tier-paths.json` or to the gate scripts runs every job.

## What else changed with the tiers

- **Folded jobs.** `No Binaries` (9 jobs), `Dependency Scanning` (4) and `Helm lint` (4) are 2, 1 and 3 jobs of
  named steps. Every gate step runs even when an earlier one failed, so one run shows every red gate.
- **The fault-code scan.** The old-style fault-code gate (FU-299: a new dotted or underscored literal in a Rust
  `fn code`/`fn as_str` body, or a Go `"reason"` literal in elitea-main's API, must be registered in
  `libs/go/faults/registry`) runs in the fast tier on every pull request, whatever it changes: the step
  `Old-style fault codes only shrink` of `No Binaries` runs `scripts/ci/check-legacy-fault-codes.mjs`. ci-go runs
  the same gate as `TestLegacyCodesOnlyShrink` (shard `infra-suites`) only when its path filter matches, and that
  filter lists only a few Rust files, so a Rust-only pull request once merged a new literal and turned every
  later Go pull request red (#3643, issue 3686). Both read the same lists in `libs/go/faults`
  (`legacy-codes.txt`, `contract-enums.txt`, `registry/*.json`) and the signal taxonomy, and both must answer the
  shared fixture `libs/go/faults/testdata/legacy-scan-fixture.txt` exactly. Change a scan rule in both scanners
  and the fixture together. To shrink the baseline after a migration, run the script with `--write` and review
  the diff.
- **Numeric ids only shrink.** Every object of the platform is named by a GUID (ADR-0068): projects, chats, agents,
  users, tokens, messages, runs, releases, configurations and all the others. The step `Numeric ids only shrink` of
  `No Binaries` runs `scripts/ci/check-numeric-ids.mjs` on every pull request. `OBJECT` in the script holds the words
  that name an object. The step fails when the pull request adds:
  - an integer `*_id` or `*_ids` column that is not in `services/elitea-main/migrations/id_columns.json`. Add the line
    that the message prints. A new table needs none: give its object a `uuid` id. A number that is not an object (a counter, a
    row of a journal) has the decision `stays` and says why in `internal`;
  - a jsonb column that is in neither `id_columns.json` (one line for each path that holds an id) nor
    `services/elitea-main/migrations/id_statements.json` (a reason why it holds no id). The Go test
    `TestEveryJSONColumnSaysWhetherItHoldsIDs` fails; read what the code writes into the column first;
  - a tenant schema name built or parsed outside `libs/go/tenantschema`. In elitea-main, use
    `internal/infra/db/tenantschema`;
  - a number type for an id of these objects in TypeScript (`projectId: number`). Use `ProjectId`, `ChatId`,
    `AgentId`, `VersionId`, `ToolkitId`, `SkillId`, `TeamId` or `ObjectId` from `@elitea/client-core/ids`;
  - an integer-typed id of these objects in Go or Rust, in an area where the sum of such ids grows (see the base
    commit rule below), or at all in a closed package or crate (see below). Use the id type of the object if the
    code has one. Do not turn the id into text only to remove the failure: that makes the conversion harder. If the
    number belongs to another product, say so in the name (`jiraProjectID`);
  - in the web app, the mobile app, the CLI, Pi and `libs/ts`: `Number()`, `parseInt()`, `parseFloat()`,
    `Number.isInteger()` and the like, arithmetic (`+ 1`, `++`) or an order check against a number (`> 0`) on an id
    of these objects. A GUID is text, so these turn it into `NaN` or give a wrong answer. Read an id from a link, a
    route, a saved file or a payload with `parseObjectId` (a GUID in lower case, or nothing: digit text is dropped) or
    `idOrNone`, test that it is set with `hasId`, compare two ids with `sameId`, and pass an id to a generated API
    function as it is. All of them are in `libs/ts/client-core/src/ids`. The check sees the name of the
    variable, so an id in a variable called `id` is not seen; the review has to catch it;
  - an integer-typed id of these objects in a `.proto` file or in `v2.yaml`.

  **Closed Go packages (#4464, #4465, #4466).** `CLOSED` in the script lists the Go packages whose ids are typed
  with `libs/go/objectids`. The baseline of such a package is empty: any integer-typed id of these objects in one of
  its Go files fails the pull request, whether the pull request touched that line or not. The methods of an
  interface are read like the rest of the package: a port takes the id type too. A handler parses an id with
  `objectids.Parse<Type>`, passes the type on, and writes `Int64()` only where it calls code that takes a number
  for another reason (a generated query, a map of arguments for an executor, a wire message). An id that sits in a
  `map[string]any` must be written with `Int64()`: a typed id there is read as missing by `scalarArgument` and the
  like.

  No Go package under `services/elitea-main` (the `cmd` and `internal` directories) holds a plain id any more,
  except the ids listed in `EXCEPTIONS`. A package that only gets its first id of these objects is added to
  `CLOSED` in the pull request that adds it, and a pull request that renames or removes a closed package changes
  the list too. A plain id in another Go area may not grow either (per area, over the changed files). `node scripts/ci/check-numeric-ids.mjs --report` lists the uses.

  The configuration family (`application/configurations`, `application/indexregistry`, `application/indexing`)
  and the packages that implement or call its ports (`infra/db/repos`, `infra/storage`, `api/v2/deepwiki`,
  `api/adminsurface`) are closed. They hold every id as a type.

  An id that names an object by the type or kind beside it (the audit row, a folder item, the MCP builder
  changeset) has no single type. It is listed in `EXCEPTIONS` with the file, the name and the reason. A plain id
  that has a type is typed, not listed.

  **Closed Rust crates (#4468).** `CLOSED_RUST` lists the crates whose ids are typed with `libs/rust/object-ids`
  (`ProjectId`, `ConversationId`, `ApplicationId`, `ApplicationVersionId`, `ToolkitId`, `SkillId`,
  `SkillVersionId`, `AgentTeamId`). The rule is the one for `CLOSED`, over the whole tree of the crate: any
  integer-typed id of these objects fails the pull request, wherever the line is, and test modules and
  `*_tests.rs` files are not read. A pull request that adds a plain id to a crate that is not
  closed yet fails when the sum of that area grows. A crate that still holds plain ids (their number is in the
  wire format or the database) leaves them to shrink by the base-commit rule below, and joins `CLOSED_RUST` in the
  pull request that removes the last one. `node --test scripts/ci/check-numeric-ids.test.mjs` holds the scenarios.

  The baseline of the other packages is the base commit, not a file: the check counts the uses in the changed files before and after, per
  kind and per area (`services/elitea-main`, `libs/go`, `apps/elitea-web`). Moved code passes, and so does a change
  that removes as many uses as it adds. A use that is already on `main` is never reported. Before you push,
  commit and run `node scripts/ci/check-numeric-ids.mjs --base origin/main`. `--report [path]` prints the counts of
  the whole tree, and `--list [path]` prints each use. `TestIDColumnListMatchesTheMigratedDatabase` (ci-go) compares
  the list with a freshly migrated database.
- **Rust.** `ci-rust-lint.yml` runs `cargo fmt` and one `cargo clippy` per Cargo workspace in the fast tier. The
  test jobs no longer run them. Those runs use `--all-features`, which turns on the agent runtime's
  `test-support` and with it switches off its panic guard, so the `libs/rust` leg also lints the agent runtime
  with the worker's exact feature list (`toolkit-sql`, `toolkit-office`, `toolkit-data-analysis`,
  `toolkit-delta-lake`) and with none (the desktop host).
- **Code runner adapters.** `ci-code-runner-adapters.yml` runs every `services/elitea-code-runner/adapters/*_test.mjs`
  (`deno test`, with the Deno the code-runner Containerfile pins) in the fast tier, on every change under
  `services/elitea-code-runner/` and nightly. `scripts/ci/code-runner-adapter-tests.mjs` prepares the fixtures the
  image build prepares (wheel caches, the test package profiles, a prepared Python bundle), then runs each file
  with the network denied, except the native preparation tests. A new test file needs an entry in its `TESTS`;
  an ignored test fails the job. Skipped by the path filter, it counts as passed in `fast-gate` and `ci-gate`.
- **The shared crates' tests.** `ci-rust-shared.yml` tests `libs/rust` in four parallel legs, split along the
  dependency graph, each on its own pool pod: `agent hosts` (the agent runtime with every feature, and the local
  tools, workspace runner and local index built on it), `agent runtime (worker features)` (the runtime as the
  worker links it: `toolkit-sql`, serde_json order off), `engines` (every other member) and `office core` (its
  slow suites). It was one job that ran all of it in sequence: 36 minutes on PR #2740 (4 of them cloning two
  git dependencies, 14 compiling 941 crates, 7 running tests, 10 building the agent runtime twice more). The
  runtime's second feature-set run (`test-preserve-order` with the toolkits) is gone: `--all-features` in
  `agent hosts` is that set plus `test-support`, which changes nothing in a test build of the runtime.
- **The worker's feature sets.** The worker (`services/elitea-worker-rust`) is never linted or tested with
  `--all-features`. Its Containerfile builds two binaries: the worker image with no feature flag, and the code
  sandbox supervisor with `--features sandbox-supervisor`. `--all-features` adds the two bench-only features
  and compiles the supervisor's code into every target, so it hid what only the default build sees. The first
  default-set Clippy found ten dead test helpers (unused imports, test fixtures and `test_pg` helpers that only
  supervisor-gated tests call). So `ci-rust-lint.yml` has one leg per image set (`lint (worker)` with no
  features, `lint (worker, sandbox supervisor)`), each with Clippy and rustdoc. They run in parallel, so the fast
  tier gets no longer. `ci-rust.yml`'s `test` job runs every target with `--features sandbox-supervisor`
  (PostgreSQL, NATS and Docker included), then `cargo test --lib` on the default set: the lib that every
  deployment runs, compiled as it ships, with no database. That step shares the job's target cache. It rebuilds
  the dependencies whose features differ between the sets (`tower`, `hyper-rustls`, `jiff` and what links them)
  and the worker. `ci-rust.yml` builds with `CARGO_PROFILE_DEV_DEBUG=0`, as the macOS desktop host does, so the
  cache entry that holds both sets' dependencies is smaller than the one-set entry was (a panic still names its
  file and line; only a backtrace loses its line numbers). The two benches need their bench-only
  features, so `--all-targets` skips them. `lint (worker)` lints them on their own (`cargo clippy --benches
  --features graph-shaping-bench,node-settings-bench`), which is the one place a bench feature is allowed; that
  run never counts as an image set's lint.
  `scripts/ci/check-worker-feature-sets.mjs` (run in `no-binaries.yml`) reads the image sets from the
  Containerfile's `cargo auditable build` lines. It fails when a workflow (or `scripts/runtime/test_sandbox_ledger.py`)
  runs `cargo build|check|clippy|doc|test` on the worker with `--all-features` or with a feature list that no
  image builds, and when an image set has no Clippy or no test run.
- **Rust image builds never auto-clean the shared cargo cache.** Every Rust Containerfile mounts the same
  BuildKit cache at `/usr/local/cargo/registry` and `/usr/local/cargo/git`, and one bake builds several Rust
  images at once. Cargo's last-use record (`/usr/local/cargo/.global-cache`) is in each image's own layer, not
  in the mount, and a layer imported from the registry cache can be months old. Cargo's daily auto-clean then
  deletes extracted sources that another image is compiling from at that moment, and rustc fails with `No such
  file or directory`, because cargo starts it inside the deleted crate directory (nightly-real-llm runs
  48860091443 and 49009068691). Each such stage sets `CARGO_CACHE_AUTO_CLEAN_FREQUENCY=never`, and
  `scripts/ci/check-cargo-cache-clean.mjs` (run in `image-matrix.yml`) fails on a stage that mounts a cargo
  cache without it, either in the stage itself or in a stage it is built `FROM`.
- **Platform arguments have no default.** `ARG TARGETARCH=amd64` replaces the platform that the builder passes in, so
  the published arm64 images of the Go services held amd64 binaries (#4453). Declare it bare: `ARG TARGETARCH`.
  `scripts/ci/check-target-platform-args.mjs` (run in `image-matrix.yml`) fails on a default.
- **Go vet once.** `ci-go.yml` runs no standalone `go vet`: the `lint` job's golangci-lint runs `govet` over
  the same `go.work` modules, with the default build tags and the test files, and with golangci-lint's default
  analyzer set, which is `go tool vet help`'s Go 1.27 list less `loopclosure` (a no-op from go1.22, and every
  module is at 1.27). `go vet` also checks generated code, so `.golangci.yml` sets `exclusions.generated:
  disable` and keeps the other linters off the 92 generated files by path. `task vet` still runs `go vet`.
  The gateway (`ci-gateway.yml`, Go 1.27 and golangci-lint 2.15) and the `conformance`-tagged vet in
  `ci-governed-conformance.yml` keep their own `go vet`.
- **Go shards.** `scripts/go/test-shards.json` has a shard `infra-suites` for the slow packages. The fault
  registry test no longer compiles a regexp per code over the whole tree (21 minutes to 4 seconds). One package
  can be split by test name over several shards: a pattern `path#1/2` gives half of it to a shard, and `check`
  fails unless every part of the package is claimed once. `internal/infra/db/repos` (610 to 825 s, which reached
  go test's 1200 s limit on a hosted runner) is in `db-storage` (1/2) and `db-repos` (2/2). At run time the
  top-level tests come from `go test -list`, name number i of the sorted list goes to part (i mod 2) + 1, and the
  part runs with one anchored `-run` expression that the script checks by listing again. Both shards start the
  storage emulators, because one repos test reads them. The coverage merge writes a block that both halves hold once.
- **Go tests once.** `no-binaries` (no path filter) runs the elitea-main gates `./internal/api/` and
  `./tests/deployedge/...`, and `ci-contract` runs `./tests/contract/`, only when `ci-go` does not run: ci-go's
  shards (api-core, infra-suites, db-storage, db-repos) run the same packages with `-race`. ci.yml passes `no-binaries`
  ci-go's filter as `go_runs`; `ci-contract` carries `"unless": "ci-go"` in `tier-paths.json`, so the changes
  output itself says it does not run and the gates read its skip as correct. `check-tiering.mjs` holds both.
- **GUID switch rehearsal.** `ci-guid-switch-rehearsal.yml` (ADR-0068, story 27) is the upgrade job of the
  switch to GUIDs. It runs only for a change of the switch code (the path list is in `tier-paths.json`: the
  command, `internal/guidswitch`, `internal/guids`, the id list, `tenantschema` and the two scripts) and only in
  the heavy tier. `scripts/ci/guid-switch-rehearsal.mjs` makes a database with the schema of this tree (every id
  is still a number) and an agent-state database of the release before the GUIDs, fills them with `scripts/ci/guid-switch-seed.mjs` (several projects with the same object
  numbers, agents and versions, toolkits, skills, chats, triggers, schedules, webhooks, Marketplace listings,
  open and paused runs, legal holds, audit rows, the budget ledger), takes a snapshot (a template copy), runs
  `elitea-migrate switch -check` and `-confirm-switch`, checks the result, compares the catalog with a fresh
  install, runs the command again (it must do nothing), and restores the snapshot. It prints the time of each
  step and of each step of the switch itself, into the job summary and the `guid-switch-rehearsal` artifact. It
  fails when a step or a check fails. `KNOWN_DIFFERENCES` in the script lists the differences from a fresh
  install that are tracked (each has its reason); a difference that is not in the list fails the job, so the list
  only shrinks. Make the data larger with the `size` input of a manual run, for example
  `{"projects":200,"chats":50}`. The job proves the steps and the checks, not the time of a large deployment: that
  is the rehearsal on a copy of its data (`deployment/guid-upgrade`).
- **GUID upgrade on real stacks.** `ci-guid-upgrade.yml` (ADR-0068 Amendment 2, story 27) runs the upgrade as an
  operator does, from a released version, once per leg. It is in the heavy tier and starts for a change of the
  upgrade code, the chart, the kind and compose stacks or its own scripts (`tier-paths.json`). Its `plan` job
  runs the unit tests of `scripts/ci/guid-upgrade-lib.mjs` and writes the legs (`scripts/ci/guid-upgrade-matrix.mjs`).
  On a pull request the legs are: kind from 8.1.0 with the cases `upgrade`, `failing-check` and `killed-job`, kind
  from 8.0.0 with `upgrade`, and compose from 8.1.0. The weekly run (Monday) and a dispatch add the nightly of 8.2
  on kind and compose from 8.0.0. Each kind leg installs the old release with the old tree's own
  `deploy/kind/kind-stack.sh up` and the old release's published images (`ghcr.io/elitea-ng/<image>:<version>`),
  makes a DeepWiki fixture generation (files in the bucket), side-loads this commit's five images as `:kind-guid`,
  and runs ONE `helm upgrade` with `--timeout`. `scripts/ci/guid-upgrade-kind.mjs` then reads the job logs, the
  databases, the mapping table, the schemas, the bucket and the pods. The case `failing-check` plants a stored
  secret that does not open: the upgrade must fail inside the window, go back by itself, leave the original
  database as it was, start the old release image on it, and finish after the row is removed. The case
  `killed-job` deletes the upgrade pod in two phases and the next pod must resume and finish. The compose leg
  (`scripts/ci/guid-upgrade-compose.mjs`) brings up the old stack with the old tree, then `up` of this tree, and
  checks both one-shot jobs, the databases and that every service runs. Checks that need a server story that may
  not be in the build (a GUID in a path, the 401 of the old webhook address) run only with
  `GUID_UPGRADE_CONTRACT=1`; otherwise they are listed as "not run" in the job summary and counted, so a skipped
  check does not read as a passed one. The legs are hosted: kind and compose need the Docker daemon. They pull
  this commit's images by digest from `ci-build-once.yml` and bake them only when nothing was built for the run.
- **Handoff load gate.** `ci-handoff-loadgate.yml` gates the workspace publish path at a p99 under 50 ms
  (ADR-0034 decision 15), measured on the shared pool, whose pods have no guaranteed CPU. A stall of the pod
  must not read as a regression (#2940), so every measured window runs a stall canary: a goroutine that ticks
  every 1 ms and records its largest lag, plus the largest gap between two `pg_stat_activity` samples beyond
  their 2 ms sleep (the database server's side). Both count only inside the window. A gated window whose
  canary saw more than 25 ms is invalid. It is logged and measured again on a fresh fixture, up to 3 attempts.
  There is one exception: a stalled window whose p99 minus the stall still breaches the gate fails at once,
  because no stall explains it, so a regression that also stalls the process is not re-rolled until a quiet
  window passes. The first clean window decides: a breach there fails as a regression and is never measured
  again. When every attempt stalled, the case fails as `measurement invalid: runner stalled N in every attempt`,
  with each attempt's p99 and stall. That is a different failure from a regression, and it is never a pass.
  The canary of every window is in the log and the job summary (`stall canary`). A full re-measure of every
  gated case adds about nine windows of roughly 5 s each, well inside the 15-minute test timeout.
  The job starts only on changes that can reach the publish path: the workspacestore and handoff packages,
  the `workspace_*` files of the repos package (the test included), the workflow, and the shared migrations
  that name a table of the publish transaction (`workspace_segments`, `workspace_refs`, `workspace_handoffs`
  in `elitea_runtime`; `buckets`, `transfer_grants` in `elitea_storage`). Those migrations are listed one by
  one in `tier-paths.json`. `check-tiering.mjs` reads every shared migration's SQL, comments removed, and
  matches the table names in any form (qualified or not, quoted or not). It fails when a migration that names
  such a table is missing from the list, when a listed one names none or is gone, and when any pattern
  reaches every shared migration (a wildcard). The nightly run on main tests everything regardless of the filter.
- **Web coverage.** One web unit suite per run. On a draft, and in the nightly, the unit shards run without
  coverage in the fast tier (`ci-web.yml` `unit-tests`). On a ready pull request `ci-web-coverage.yml` runs every
  unit test with coverage in the heavy tier and enforces the thresholds, and the plain shards are skipped:
  ci.yml passes `ci-web` the coverage job's own filter as `coverage_runs`. `check-tiering.mjs` holds that
  expression, so no run has neither suite. The coverage shards run on eng-runner: instrumentation makes tests
  2 to 3 times slower, so under `--coverage` `vitest.config.ts` multiplies every test, hook and wait budget by 3
  (`src/test/timeouts.ts`; `VITEST_TIMEOUT_SCALE` overrides it). There are no retries.
- **WebKit.** The WebKit E2E legs run on a pull request only when `apps/elitea-web/src`, the E2E harness, the
  package set or `libs/ts/client-core` change. The nightly run on main runs them always.
- **Image reuse.** The build-once jobs tag each `ci-*` image with a hash of its inputs
  (`ci-<image>:cas-<hash>`, `scripts/ci/stack-image-hash.mjs`) and skip the build when that tag exists. A run on
  main always builds. A fork pull request builds in its own job, as before. The code sandbox supervisor is
  published the same way as `ci-elitea-sandbox-supervisor`.
- **Code runner images.** The code sandbox's runner images (`services/elitea-code-runner/Containerfile`
  targets `verification`, `default` (Deno/Pyodide) and `rust-runtime`) are built once, by the
  `code-runner-images` job in `ci-build-once.yml`, through `.github/actions/code-runner-images`. Each target is
  published as `ci-elitea-code-runner:<target>-cas-<hash>`. The hash comes from `stack-image-hash.mjs`: the
  build spec, the pinned base digests and every COPY source of the target's stages. The job builds a target
  only when that tag is missing, so only a change to `services/elitea-code-runner/` builds it. A run on main
  always builds, because it is the one writer of the three `elitea-code-runner-<target>-linux-amd64` GHA layer
  cache scopes. Pull requests only read those scopes. Two jobs consume the images, and each pulls them by
  digest. `ci-web-e2e.yml`'s `code-sandbox` takes the digests from the `code-runner-image-digests` artifact.
  `ci-rust.yml`'s `test` runs beside `ci-build-once`, not after it. It resolves the same content tags and
  waits up to 20 minutes for them (ci.yml passes `code-runner-producer: true`). A consumer builds a target
  itself only when nothing was published for it: a fork or Dependabot pull request, or a tag that did not
  appear in time. Every build, in the producer or in a consumer, reads the GHA cache first. When that attempt
  fails, it retries once without `cache-from`.
- **Build once.** `ci-build-once.yml` (heavy tier, job `ci-build-once`) builds every stack image once per
  commit. `ci-web-e2e`, `ci-governed-conformance` and `helm-install-smoke` need it and pull its images by
  digest. Each builds in its own job only when nothing was built for it: a fork or Dependabot pull request,
  or its own schedule or dispatch. The job runs when any of the three would run, or when the change touches
  Rust. Its `tier-paths.json` entry is a `union` of those jobs, with no paths of its own.
- **Release builds.** The Rust workflows build no `--release` binaries. The worker, engine, vector and
  doc-extractor images are their release builds, and `ci-build-once` builds them on every pull request that
  touches Rust. The engine and doc-extractor jobs run the Go host tests and the `--version` smoke against the
  debug binary that `cargo test` built.
- **Actions cache.** The cache has a 10 GB cap. `ci-image-cleanup.yml` runs
  `scripts/ci/prune-actions-caches.mjs` every night: it keeps one entry per key family, removes pull-request
  copies, and removes the least recently used entries above 9.25 GiB. It then prints what main's entries hold by
  key family, warns when that differs from the plan by more than 1 GiB (update the measured sizes), and fails
  when main's entries hold more than the 9 GiB budget. That failure is a real overrun: the next new entry makes
  GitHub evict the least recently used ones, which are the ones pull requests restore. On 2026-11-23 main held
  8.33 GiB against a plan of 7.71, and a measured plan would have failed the check below.
- **The cache plan.** `scripts/ci/check-cache-budget.mjs` derives every cache entry from the workflows, sizes it
  from `scripts/ci/cache-budget.json` (measured with `gh api repos/{owner}/{repo}/actions/caches`), and fails
  when:
  - the plan is over 9 GiB;
  - a cache key has more than one writer (rust-cache and go-cache; every other job restores with
    `save: "false"` or `save-if: false`);
  - a reader's key has no writer on a schedule;
  - a Rust cache is registry only. A registry-only entry measured 0.3 to 0.6 GiB and saves only the seconds
    cargo takes to fetch the crates;
  - a workflow's own `actions/cache` save has no size in the file (each key family is an entry), or a restore
    reads a family that no scheduled workflow saves.

  Each size is looked up as `projected` (an entry a change resized that no nightly has measured yet, with the
  reason in `projectedWhy`), then `measured`, then the estimate. When the janitor prints the new sizes, move
  them to `measured`.

  Re-measured 2026-12-22 (the janitor failed on main at 8.97 GiB against 8, and 10.16 GiB a few minutes later):
  - CodeQL's "overlay-base" database was the new entry. The action saves it on a default-branch run and reads it
    only on a pull request's analysis, and `codeql.yml` has no pull request arm: 1.18 GiB nothing reads, past
    GitHub's 10 GiB cap. `codeql.yml` now sets `CODEQL_ACTION_OVERLAY_ANALYSIS=false` (and the JavaScript
    variants), and the janitor deletes an entry of that family at once (`NEVER_KEPT` in
    `scripts/ci/prune-actions-caches.mjs`; only keys that start `codeql-overlay-base-database-`). The variable
    names come from the codeql-action source (`feature-flags.ts`), not from its documentation. If a later action
    version ignores them, the nightly writes the entry again (1.18 GiB, between the CodeQL run at 03:37 UTC and
    the janitor) and the janitor deletes it: the budget check after the prune stays green, but for those hours
    the cache is over 10 GiB and GitHub may evict a hot entry. The sign is a `codeql-overlay-base-database-*`
    line in the janitor's deletions.
  - The rest was growth of entries every job reads: the workspace Go key 1.33 to 2.14 GiB (the `-race` build cache
    of every module grows with the code), the gateway's 0.56 to 1.06, BuildKit's mounts 1.05 to 1.36. The plan,
    re-measured, was 9.19 GiB. The first answer raised the budget to 9.25 and left 0.06 GiB of margin; the second
    cut the plan instead (2026-12-23, below), so the budget is 9 (a full budget leaves 1 GiB under GitHub's 10
    GiB cap) and the janitor trims at 9.25.

  Module zips out of the Go caches (2026-12-23). Main's entries were all live (every one restored the day it
  was measured), so nothing was stale to prune. The Go module cache holds each dependency twice, the zip
  `go mod download` fetched and the tree extracted from it; a build reads the tree.
  A shell `find` step deletes the zips before the save (the nightly writer in `ci-go.yml`, the
  writer in `ci-gateway.yml`; shell because those jobs have no node on the pool and installing it costs more than the one `find`). The zips are 307 MiB for main's graph (319 modules) and 156 MiB for the
  gateway's (119): the workspace key 2.14 to about 1.84 GiB, the gateway's 1.06 to about 0.91, the plan 9.19 to 8.74, projections until the first nightly prints the real sizes. Checked on a throwaway cache with the zips
  removed and `GOPROXY=off`: `go list -deps`, `go build`, `go vet` and `go mod verify` pass;
  `go mod download` fails ("module lookup disabled"), so it would fetch every zip.

  Who ran `go mod download` against that cache, and what each does now:
  - the cache action's own step (`go-cache`): only on a miss; it fetches the zips as before;
  - `ci-deepwiki-engine.yml`, `ci-inventory-engine.yml`, `scripts/e2e/build-native-bin.sh` and
    `scripts/ci/govulncheck.mjs` (dependency-scanning) ran it unconditionally. They would have fetched 307 MiB on
    every run. They now run `go list -deps -test ./...` with the retry they had: in shell in the two engine jobs and
    the build script (the pool's image has no node), through `scripts/ci/go-modules-ready.mjs` in govulncheck. It needs only the extracted trees, fetches only a module that is missing, and still fails on a go.sum
    entry that is missing or wrong. The load asks for fewer modules than the download (only what the build and
    its tests import), so these jobs are not slower and fetch less on a miss;
  - `scripts/e2e/build-native-rust.sh` (the gateway) restores no Go cache and keeps `go mod download`;
  - the BuildKit Containerfiles (elitea-main, scheduler, gateway, subapp-host, egress-proxy) run it through the
    BuildKit Go mount, a separate cache. It is not trimmed: the zips there were about 0.11 GiB and every image
    build would fetch them again. `ci-rust.yml` (egresslib) has no Go cache and is unchanged.

  Cost per job: an exact hit restores about 0.3 GiB less (about 2 to 4 seconds on a hosted runner). A pull
  request that changes a go.sum restores an older entry, misses, and the cache action's download step fetches the
  zips (307 MiB, an estimated 10 to 20 seconds). The key family is now `go-v2-`: an exact hit never re-saves, so
  the old entries would have kept their zips until a go.sum changed; the first nightly restores a go-v1 entry (last
  `restore-keys` line) and saves a trimmed go-v2 one, and the janitor deletes go-v1 entries once both
  go-v2 ones (workspace and gateway) exist. One Go key for the workspace and the gateway is the next lever if this is not enough (about 0.5 GiB: the
  build output is content-addressed and would be shared). It needs one pinned Go patch version for every job
  (the gateway job uses `check-latest`, so once a newer patch is out its key would differ and it would be cold
  for good) and the 13 `go-cache` call sites to list the same files. Proof needs two real runs: the nightly on
  main (the janitor's printed sizes), and a pull request that changes a go.sum (the fallback restore).

  `apt-get upgrade` layers and Debian's fixes (#4397). `libs/rust/workspace-runner`, `libs/rust/browser-session`
  and the runner stages of `services/elitea-code-runner` run `apt-get update && apt-get upgrade -y` to take
  Debian's security fixes. The text of that command never changes, so the registry layer cache (`cache-from`) served
  the layer for ever. Each declares `ARG DEBIAN_SECURITY_STAMP=unpinned` right before it and prints it in the RUN.
  `scripts/ci/debian-archive-stamp.mjs` returns a hash of the `Date:` of the trixie, trixie-updates and
  trixie-security Release files (with the newest date in front): the same while Debian has published nothing, so the
  layer is reused; different after it has, so the layer and those after it are rebuilt. The `release` job of `publish.yml` asks once per release, and every image and platform build
  takes that value (amd64 and arm64 of one image run in separate jobs, so a Debian publication or an unreachable
  archive mid-release cannot give them different layers); the step cannot fail the release. It passes it
  to every image whose Containerfile declares it (`--if-declared`), `docker-bake.hcl` takes it as a variable
  (default `unpinned`: the same layer as before), and `.github/actions/code-runner-images` passes it and puts it in
  the content address (`scripts/ci/stack-image-hash.mjs`: a build argument is an input). A consumer job takes the
  producer's value from the digests file, so a Debian publication between the two jobs cannot make their addresses
  differ. An image whose Containerfile does not declare it is given none, and its address does not move. When Debian
  cannot be reached the stamp is `unreachable-<date>`: the layer is refreshed daily, the build does not fail.

  A slow Ubuntu mirror (2026-12-22, job 157638699241). `ci-desktop.yml` downloaded 64.7 MB at 22.7 kB/s from
  `azure.archive.ubuntu.com`: 47 minutes, then the job's 60-minute limit. The steps that install packages after
  `.github/actions/ubuntu-apt-sources` (`ci-desktop.yml`, `ci-web-e2e.yml`, `desktop-package.yml`,
  `ci-browser-session.yml`) now run `scripts/ci/apt-install.mjs`. Each attempt uses one mirror and is bounded:
  `apt-get update` 3 minutes, the download alone (`--download-only`) 4 minutes. A stage that exceeds its bound is
  killed (nothing is unpacked yet) and the next mirror (`archive.ubuntu.com`, `mirrors.edge.kernel.org`, then
  `azure.archive.ubuntu.com`) is written into the Ubuntu archive URIs of the sources, where the job's later apt steps
  read it. Only when everything is downloaded does the install run, unbounded by that timeout, because killing
  dpkg half way breaks the system. A failed install is not retried on another mirror. The Debian pool image and a
  non-amd64 host have no peer mirror: they get the same bounded attempts on their own sources. `mirror-buildkit.yml`
  (sparse checkout, no `scripts/`) and `eng-runner-image.yml` (one `skopeo` install, guarded) keep plain apt.

  Three Rust jobs keep a target cache:
  - the worker tests (`ci-rust.yml` `test`);
  - the macOS desktop host (`ci-desktop.yml` `desktop`, shared key `desktop-host`);
  - the macOS package dry run on a pull request, which restores the host's entry.

  Both writers end with `scripts/ci/trim-cargo-cache.mjs` on a run that saves. It cuts cargo's git database
  down to the commits the lockfiles pin, and it deletes the build scripts' `.o` files, which are already
  archived into the static libraries that get linked. `libs/rust/code-parsers` pins two tree-sitter grammars by
  git rev. Cargo clones each repository's whole history to read one commit: 240 MB, 4 minutes of every cold job
  on a pool pod, and 0.23 GiB of each Rust entry. Trimmed, the cpp grammar's database went from 96 MB to 1.8 MB.
  `ci-rust-shared.yml` (`engines` leg) saves the trimmed `libs/rust` database as its own entry,
  `cargo-git-db-v1-<os>-<hash of code-parsers' manifest>`. Its other legs and the `ci-rust-lint.yml` legs that
  lock the grammars restore that entry, so cargo fetches nothing. The trim runs only on a run that saves, and an
  exact hit never saves, so the desktop host's key moved to `prefix-key: v1-rust` (the package dry run reads the
  same) to get a trimmed entry written; the worker's key changed with its debug-info setting.

  The Pi extension's lockfile (`extensions/pi-elitea/package-lock.json`, `ci-pi-elitea.yml`) has its own small npm
  entry, restored by its exact key only (about the docs lockfile's size, 0.1 to 0.2 GiB; the budget estimates 0.2 until the
  nightly measures it).

  The npm cache is Linux only. On macOS the web lockfile's entry was a second copy, 0.19 GiB, so the macOS jobs
  fetch from the registry, as the Windows jobs already did.

  The workspace Go key has one writer, `ci-go.yml` `test-checks`. Its nightly run compiles every `go.work`
  module with `go test -race -run '^$' -exec true`.

  The key names the Go toolchain, so after a toolchain bump merges, pull requests restore no Go build cache
  until the next nightly run (or a dispatched `ci-go` on main) writes the new key. Jobs that restore the key
  and set `timeout-minutes` (the four `ci-go.yml` jobs that carry one, `ci-governed-conformance.yml` `unit` and `ci-handoff-loadgate.yml`) are sized for that cold build (30 minutes; about 3 warm), so the first
  pull requests after a bump pass without anyone dispatching a warm-up (#3567). Dispatching `ci-go` on main
  after a bump still makes those pull requests faster, and is optional.
- **Path parity.** A cache entry has a key and a version, and a restore matches only when both match. The
  version is a hash of the `path:` lines exactly as written. So `~/.npm` and `/home/runner/.npm` are two
  versions, and a reader with one never restores what a writer with the other saved. Until 2026-11-20 no pull
  request restored main's Go or npm cache for this reason. Every save and restore of one key uses the same
  literal `~/...` lines, in the same order. An expression path is not allowed.
  `scripts/ci/check-cache-path-parity.mjs` (in `No Binaries`) fails when a restore differs from its writer.
- **Compression parity.** The version also hashes the compression: zstd when the `zstd` binary is on `PATH`,
  gzip otherwise. On 2026-11-21 main held the web npm key twice: a zstd entry from the hosted writers, and a
  gzip entry saved by the Storybook job inside the Playwright image, which has no zstd. So a job that runs in
  a job-level `container:` never saves a cache. It restores only, with `save: "false"` or
  `actions/cache/restore`, or it runs on the host. The eng-runner image ships zstd, and `eng-runner-env`
  checks for it. The same parity check fails when a containerised job reaches a save, directly or through
  local actions.
- **One npm slot per job.** `main-write-cache` lets a job use each slot once. A nested action that installs
  `scripts/ci` dependencies, such as `code-runner-images`, calls `ci-scripts-deps` with `npm-cache: "false"`,
  so it never claims the slot its caller has already used.
- **Reading the cache report.** `main-write-cache` ends with one `cache:` line: exact hit, restored from a
  prefix, or MISS. On a writer run, the full `actions/cache` reports only `cache-hit`, which is `true` on an
  exact hit, `false` on a prefix hit and unset on a miss. It never exposes the matched key, so the report
  says "restored from a restore-keys prefix" without naming the key. Its `Cache restored from key` log line
  names it.
- **Home layout.** The Go and npm caches save on a run on main (hosted or eng-runner), and save and restore only wherever `../../..` of the workspace
  is `HOME` (hosted runners and eng-runner): the tar holds paths relative to the workspace, so a runner with
  another home layout would extract them to the wrong directory.
- **Desktop packages.** `desktop-package` (heavy tier) runs on a pull request only when `apps/elitea-desktop/**`,
  `libs/rust/vendor/agent-desktop/**`, the Rust toolchain pin, `desktop-package.yml`, the three packaging actions, the brands
  (`brand/**`, `scripts/brand/**`) or the brand output scan change. The macOS run is an unsigned debug dry run of brand/sample (the app, the
  `.pkg` and the styled `.dmg`, whose Finder layout is read back and checked on the mounted image), and it is the desktop lane of the brand output scan (the macOS host job in `ci-desktop.yml` no longer builds a second binary
  for it; `ci-local-tools-macos.yml` runs the local-index tests that job used to). The Windows run builds the ELITEA MSI and
  MSIX in full, unsigned (`tauri build` in the release profile, the sidecar, makeappx). The Linux run (#3034, on the pool)
  builds the ELITEA AppImage and `.deb` in full, smoke-tests the AppImage under `xvfb-run` (`--version`, and still up
  after 30 s), and keeps both as the `desktop-linux` artifact (7 days). All three stage the release asset names.
  `publish.yml` (the nightly pre-release on main, and every release) runs the release build, macOS signed and verified,
  Windows unsigned until a signer exists, and its `desktop-assets` job (on the pool) attaches the packages and `SHA256SUMS`
  to the release. `check-tiering.mjs` holds the path list, the dry-run inputs, `require_signed_macos: true`, a stated
  `require_signed_windows` and `upload_release_assets: true` in `publish.yml`, and Windows and Linux jobs with no `if:`.
  The macOS app is Apple silicon only.

## Runners

Most jobs run on GitHub-hosted `ubuntu-latest`. The free plan caps hosted jobs at 20 at a time for the whole
organisation, and queueing was most of a pull request's wall time. The organisation also has a self-hosted
pool, `eng-runner`. It is an ARC runner scale set on GKE whose pods have 4 vCPU, 16 GiB, an 80 GiB work
volume and 10 GiB of ephemeral storage. It runs the custom image `ghcr.io/elitea-ng/eng-runner:2.338.2-20261120.10`:
the `actions-runner` image plus build tools such as cc and zstd.

### What the pool can run

A job runs directly in the pod (Ubuntu 24.04):

- **No Docker daemon.** No `container:`, no docker, podman, compose or kind. A job's `services:` run as
  processes instead (below).
- **No root.** No sudo and no apt.
- **Build tools, no toolchains.** The image (`deploy/ci-runners/image/`) has build-essential (cc for cgo and
  the `cc` crate), cmake, pkg-config, zstd, shellcheck, gh, helm, yq and skopeo. node, Go, Python and rustup come
  from the job: `setup-*` actions, or `eng-runner-env` with `node: "true"` or `rust: "true"`. Its `python3` is
  Ubuntu's, whose pip refuses to install (PEP 668), so a job that runs `python`, `pip` or `python3 -m pip
  install` sets up Python. `setup-python` needs no root here: the image points `RUNNER_TOOL_CACHE` and
  `AGENT_TOOLSDIRECTORY` at `/home/runner/_work/_tool`, and the Python installer only copies into that
  directory. The aws CLI is not in the image; `repo-gates` installs it with pip on the pool.
  **Keep `LD_LIBRARY_PATH` in child environments.** Outside `/opt/hostedtoolcache` the setup-python
  interpreter finds `libpython3.12.so.1.0` only through the `LD_LIBRARY_PATH` setup-python exports, so a script
  or test that starts `python3` with a scrubbed env (`{PATH, GITHUB_*}`) must pass it through, as
  `eng-runner-hook.test.mjs` does. This libpython rpath issue is also why the Python jobs first stayed hosted.
- **10 GiB of disk outside `/home/runner/_work`.** That is the container's ephemeral-storage limit. Only
  `_work` is the separate 80 GiB volume, and a pod that writes past the limit is evicted. The default places
  for `~/go/pkg/mod`, `~/.cache/go-build`, `~/.npm`, `~/.cargo`, `~/.cache` and `/tmp` all count against it.

### Action archives come from the image (codeload 429)

In "Set up job" the runner downloads the tarball of every action the job uses from `codeload.github.com`.
Every pool pod leaves the cluster through the same egress address, and codeload limits by address, so a
burst of pool jobs got `429 (Too Many Requests)` three times in a row and failed before its first step
(#3003). The runner already sends the job token with that download, so the requests are authenticated and
another token would not lift the limit.

The runner (2.320 and later) first looks for a local copy under `ACTIONS_RUNNER_ACTION_ARCHIVE_CACHE`, at
`<owner>_<repo>/<commit sha>.tar.gz` (`src/Runner.Worker/ActionManager.cs` in `actions/runner`). The pool
image sets that variable to `/opt/action-archive-cache`, which is read-only to the runner user, and bakes the
archives in:

- `scripts/ci/action-archive-list.mjs` reads every remote `uses:` in `.github/workflows` and
  `.github/actions`. With `--resolve` it resolves each ref to its commit through the GitHub API (a tag such
  as `v7` to the commit it names, as the runner does) and follows the `uses:` of remote composite actions,
  because the runner downloads those too. With `--download <dir>` it writes the archives in the runner's
  layout. A sub-path action such as `actions/cache/restore` shares the `actions_cache` archive.
- `eng-runner-image.yml` runs `--download` on a hosted runner before the build, and its smoke step checks
  the variable, the count, the layout and that no archive is writable.
- **A miss is not a failure.** An action whose commit is not in the image (a Dependabot bump, or a major tag
  that moved) is downloaded as before. The weekly image build bakes the new commits in, and a new image
  reaches the pool when the owner pins its digest in the GitOps values. The service binaries are not
  like that: a job's NATS, Qdrant and OpenBao versions must match the image's, so a pin that changes
  them lands together with the workflow pins (deploy/ci-runners/image/README.md, step 2; #3527).

To list the set locally: `node scripts/ci/action-archive-list.mjs` (refs, offline) or
`GH_TOKEN=$(gh auth token) node scripts/ci/action-archive-list.mjs --resolve` (one `owner/repo@sha` per
archive). The runner prints "Download action repository" for a hit too; a hit has no codeload warning after
it, and with step debug logging on the log adds `Copied action archive '/opt/action-archive-cache/...'`.

These jobs are routed (when `ENG_RUNNER` is on, on our own pull requests):

| Workflow | Jobs |
|---|---|
| `ci.yml` | `changes`, `fast-gate`, `ci-gate` |
| `ci-web.yml` | `quality`, `unit-tests` (every shard), `gates-static`, `build` |
| `ci-web-coverage.yml` | `unit-tests` (every shard), `coverage-merge` |
| `ci-go.yml` | `proto`, `sqlc`, `env-drift`, `lint`, `test-plan`, `test-checks`, `test` (the aggregator), `test-shard` (every shard, storage included), `integration`, `editor-lifecycle`, `compiled-snapshots-postgres`, `secretstore-openbao` |
| `ci-gateway.yml` | `lint`, `test` |
| `ci-contract.yml` | `compile` |
| `ci-vector.yml` | `vector` |
| `ci-inventory-engine.yml` | `engine` (with the Go host against the binary) |
| `ci-handoff-loadgate.yml` | `loadgate` |
| `ci-guid-switch-rehearsal.yml` | `rehearsal` |
| `ci-governed-conformance.yml` | `unit` |
| `ci-docs.yml`, `ci-mobile.yml` | `docs`, `check` |
| `ci-pi-elitea.yml` | `pi-elitea` (also runs the shared client core's tests, `libs/ts/elitea-client-core`) |
| `ci-elitea-cli.yml` | `elitea-cli` (the `elitea` command line, `apps/elitea-cli`) |
| `ci-build-once.yml` | `model-path-changes` |
| `image-matrix.yml` | `gate-selftest`, `issue-script` |
| `no-binaries.yml` | `repo-gates`, `history-gates` |
| `dependency-scanning.yml` | `scan` |
| `helm-lint.yml` | `template` (both charts) |
| `ci-rust-lint.yml` | `lint` (every workspace) |
| `ci-rust-shared.yml` | `shared-crates` (the four test legs) |
| `ci-rust.yml` | `code-runner` |
| `ci-doc-extractor.yml` | `extractor` |
| `ci-deepwiki-engine.yml` | `serde-order`, `engine` (with the Go host against the binary) |
| `ci-mock-llm.yml` | `unit`, `loadgen` (`tools/loadgen`: vet, race tests, lint, with `GOWORK=off`) |
| `ci-code-runner-adapters.yml` | `adapters` (Deno from `denoland/setup-deno`) |
| `ci-deepwiki-conformance.yml` | `fixtures` |
| `ci-web.yml` | `storybook`, `desktop-journeys` (Chromium from the image's `/ms-playwright`; a hosted run installs it) |
| `ci-governed-scale.yml` | `scale` (PostgreSQL and NATS as processes) |
| `ci-mock-llm-capacity.yml` | `capacity` (by hand: 1,200 mock streams, one process and replicas) |
| `ci-web-mutation.yml`, `codeql.yml`, `docs-pages.yml` | `mutation-spotcheck`, `analyze` (Node and `file(1)` installed per leg; see Security scanners), `build-and-deploy` |
| `publish.yml`, `release-retention.yml`, `ci-image-cleanup.yml` | `release`, `prune`; `admin`, `prune`; `prune`, `actions-cache` |
| `desktop-package.yml` | `linux` (the AppImage and the `.deb`: the image has the Tauri build libraries and xvfb; no FUSE, so linuxdeploy runs extracted; appimagetool's `file(1)`, which the image lacks, comes from Ubuntu noble's packages pinned by SHA-256 and unpacked in the job) |
| `eng-runner-image.yml` | `runner-pin` |
| `sunset-reminder.yml` | `remind` (the ADR-0059 sunset tracking issue, daily on `main`) |
| `mobile-eas-build.yml`, `mobile-eas-submit.yml` | `build`, `submit` (EAS builds in Expo's cloud) |

Everything else stays hosted, because it needs what the pool does not have (audited 2026-11-21: 46 hosted
job definitions, down from 59; every other job is routed):

- **Docker next to the services.** `ci-rust.yml`'s "Test with PostgreSQL 18" runs the sandbox images in
  Docker (it pulls them from `ci-build-once`, or builds them with buildx when nothing was published), and
  `check-worker-ignored-tests.mjs` credits only unconditional steps, so it cannot gate those steps to hosted
  runners; "Workspace runs on Docker" needs a registry container.
- **Image builds and pushes**: the `ci-build-once.yml` image legs, `publish.yml` (`build`, `scan`,
  `publish-image`, `chart`, `rollback`), `eng-runner-image.yml` (`build`, `publish`), `mirror-buildkit.yml`,
  `nightly-image-scan.yml`, `image-matrix.yml` (`docker buildx bake --print`), the code sandbox's
  supervisor image in `ci-web-e2e.yml`, and its runner images (`code-runner-images` in `ci-build-once.yml`).
- **Docker, compose, kind or gVisor**: the E2E suites (`ci-web-e2e.yml`, `deepwiki-real-engine.yml`,
  `nightly-real-llm.yml`), `ci-governed-conformance.yml` `stack`, `helm-install-smoke`, `ci-guid-upgrade.yml` (`kind`, `compose`), `ci-browser-session.yml`
  and `browser-bakeoff.yml` (gVisor). helm-lint's `lint` job too: a step it runs calls `docker compose config`.
- **System packages through apt**: the Tauri host on Linux (`ci-desktop.yml` `pane-drivers`, webkit2gtk).
- **The pool's own janitor**: `cancel-merged-pr-runs.yml` (`cancel`, `delete-caches`) cancels the runs of
  merged pull requests to free the pool. Queued on the pool, it would wait behind the very runs it cancels.
- **macOS and Windows**: `ci-desktop.yml` `desktop` (and `desktop-second-attempt`, which runs only when GitHub
  never acquired `desktop`) and `windows-host`, `ci-local-tools-macos.yml` `seatbelt` (and
  `seatbelt-second-attempt`), `desktop-package.yml` (`macos`, `windows`), and `ci-desktop-control.yml`, whose
  matrix has a Windows leg. The probes `ci-desktop.yml` `host-runner` and `ci-local-tools-macos.yml`
  `seatbelt-runner` run on the pool. A web-only change starts none of `ci-desktop.yml` (see "A job GitHub never acquired").

The routed jobs pin their parallelism to the pod's 4 CPUs, because the node reports 8. `eng-runner-env` sets
`GOMAXPROCS=4`, `CARGO_BUILD_JOBS=4` and `RUST_TEST_THREADS=4` on the pool only, and a job's own `env:` still wins
(`CARGO_BUILD_JOBS=1` in `code-runner`); the web jobs pass `--maxWorkers=4`. A step that
frees hosted-runner disk with `sudo rm` runs on hosted runners only (`if: runner.environment ==
'github-hosted'`): the pool builds on its 80 GiB work volume. Binaries a job downloads (kubeconform,
cargo-deny) go into a directory under `RUNNER_TEMP` on `PATH`, not `/usr/local/bin`.
`scripts/ci/install-golangci-lint.sh` fetches golangci-lint with curl and jq (no gh), on both kinds of runner.

Every routed job runs `./.github/actions/eng-runner-env` straight after its checkout. On a GitHub-hosted runner
it does nothing, so the hosted path is unchanged. On the pool it does these things:

- It fails at once, naming the tool, when the pod's image lacks one the routed jobs take from it (cc, c++,
  make, cmake, pkg-config, zstd, git, jq, curl, unzip, gh, helm, yq, shellcheck, mountpoint), and when
  `~/.npm`, `~/.cache` or `~/go` is not a mount.
- It pins the parallelism (above).
- It keeps `HOME` at `/home/runner`, as on a hosted runner. The scale set's pod template mounts `~/.npm`,
  `~/.cache` and `~/go` from the work volume (`_homecache/*`), so the hosted cache paths are on the 80 GiB
  disk. It points `XDG_CACHE_HOME`, `GOPATH`, `GOMODCACHE`, `GOCACHE`, `GOLANGCI_LINT_CACHE` and
  `npm_config_cache` back at those paths (the image ENV names `_work/_cache`), and sets `TMPDIR` to
  `RUNNER_TEMP`, which covers jest's cache in `os.tmpdir()`; vitest caches in `node_modules`. `CARGO_HOME`,
  `RUSTUP_HOME` and the tool cache stay under `_work`, where the image puts them.
- With `node: "true"`, it installs node, for jobs that run node scripts without a `setup-node` step of their own.
- With `rust: "true"`, it installs rustup (a pinned `rustup-init`, checked against its published SHA-256) with
  no toolchain. The job's `assert-rust-toolchain.sh` step then installs the toolchain `rust-toolchain.toml`
  pins, as it does on a hosted runner, where rustup is preinstalled.

### Services as processes

A routed job keeps its `services:` block for hosted runners, and names every image through
`poolEmptyImage(<image>)` from `scripts/ci/check-runner-routing.mjs`:

```yaml
image: ${{ !(<the routing condition>) && 'mirror.gcr.io/library/postgres:18' || '' }}
```

The condition is the routing condition, word for word, so the image is empty exactly where the job runs on
the pool, and GitHub does not start a service whose image is empty. (The inverted form,
`<condition> && '' || 'mirror.gcr.io/library/postgres:18'`, is always the image: `''` is falsy.) The job then runs
`./.github/actions/native-services` after `eng-runner-env`. On the pool that action starts the same servers
from the image's binaries (PostgreSQL 18, nats-server, Qdrant, OpenBao, and with `storage: "true"` RustFS,
Azurite and fake-gcs-server in place of `deploy/docker-compose.storage-test.yml`). They run as the runner user
under `RUNNER_TEMP`, on 127.0.0.1, at the ports and with the credentials the block maps (the storage ports and
keys are read from the compose file). The binary must be the release the block names, and PostgreSQL is
initialised with the image's locale (`en_US.UTF-8`), so text sorts the same on both legs. The action waits until
each server is healthy and fails with the log's tail when one is not. PostgreSQL runs with `fsync`,
`synchronous_commit` and `full_page_writes` off: it is a throwaway CI database. The job's last step,
`./.github/actions/native-services-logs` with `if: failure()`, uploads the servers' logs whichever step failed. On
a hosted runner both actions do nothing. The few steps that call docker directly (the storage compose file,
copying `nats-server` out of its container) run on hosted runners only; `scripts/nats/ci-secure-test-env.sh` takes
the image's `nats-server` on the pool and checks it is the chart's pin. `index_v2_preflight`'s system test creates
its database on the job's server (`ELITEA_TEST_DATABASE_URL`) instead of starting a container, on both legs.

### The E2E legs on the pool (no containers)

`ci-web-e2e-native.yml` runs the seven E2E legs of `ci-web-e2e.yml` (chromium 1/2 and 2/2, webkit 1/3 to
3/3, `platform-flags`, `platform-flags-webkit`) on the pool as `E2E native (<leg>)`, with the same matrix,
shards and weights (`e2e-journey-shape.test.mjs` holds the two equal). Its `native-build` job builds the Go
binaries and web bundles the two e2e images carry (`scripts/e2e/build-native-bin.sh`, the way their
Containerfiles build them), packs them as one artifact, and the legs unpack it after checking its sha256. They
need no image and no `ci-build-once`. Each leg runs `e2e-stack.sh up` and `seed` with `E2E_STACK=native`, so
`scripts/e2e/native-stack.mjs` runs the compose services as processes from `deploy/native/e2e-standalone.mjs`.
Every service binds the address the pod's hostAliases give its compose name. Playwright then runs on the host,
using the browsers the image bakes in. It runs 4 workers, the config's CI default: the pod has 4 CPUs, as a
hosted runner does, and the weights were measured at 4. On failure a leg uploads every service's log
(`native-stack-logs-<leg>`). `check-native-stack-parity.mjs` (no-binaries) fails when the table drifts from the
compose file: an environment key, a value (beyond the mechanical rewrites: interpolation defaults, mount paths
moved to host paths, listen addresses bound to loopback; anything else is listed in the table's `REWRITTEN_ENV`
with its reason), a `depends_on` edge, a healthcheck or a one-shot.

**Loopback only.** The pool is a shared cluster, so no native service may listen on the pod's network
address. The parity check fails a table whose address, bind-shaped env value (`*_ADDR`, `*_ADDRESS`, `*_HOST`,
`*_LISTEN`, `*_BIND`), argument or config file names `0.0.0.0`, `::`, `*` or a bare `:port`. After `up --wait`,
`native-stack.mjs` also reads `/proc/net/tcp{,6}` and fails the stack when any socket its processes hold listens
on a non-loopback address, which catches a bind a program hard-codes. Each service binds its own `127.0.0.x`
from the name map, except rustfs: it refuses a bind host that is not an interface address, so it binds
`127.0.0.1:9000` and its native clients use `http://127.0.0.1:9000` (`RUSTFS_ENDPOINT`).

Nothing is published on the host's localhost either, so the host-side readers name a service by its compose
name (the pod's hostAliases): the specs read the mock journals from `STANDALONE_MOCK_ORIGIN`,
`STANDALONE_QTEST_ORIGIN` and `STANDALONE_ADO_ORIGIN`. The browser-origin probes in `standalone-stack.sh`
bind the host's own non-loopback address as their source (`stack_browser_source`), so elitea-main sees a
non-loopback peer, as through compose's port forward, and still refuses it `/readyz`.

**Test timeout.** The native E2E legs set `E2E_TIMEOUT_SCALE=1.5` (`playwright.config.ts`, 1 to 3, default 1),
which scales the per-test timeout and nothing else. The pod is a 4-CPU CFS quota on a shared 8-thread node, and a
burst from the browser's threads throttles the whole cgroup, stack included: at 4 workers, 91-96% of periods
were throttled (run 44917909298). The Playwright step prints the cgroup's throttled periods for the run, so the
reason stays measured. Retries are the compose legs', unchanged.

These jobs run only where the routing condition sends them to the pool. Where they run, `ci-web-e2e.yml`'s
compose legs stand down on a pull request to one smoke leg, chromium 1/2. That leg runs only when the change
reaches what only images prove: a Containerfile, a compose file, the web image's nginx or entrypoint, or the
bake and image actions (`e2e-lane-filter.sh` `reaches-images`). A fork's or Dependabot's pull request, a run
with `ENG_RUNNER` off and the nightly run keep the full compose matrix on hosted runners. Each leg therefore
runs under exactly one name. The compose legs are `scripts/ci/e2e-legs.mjs` (`LEGS`), and the matrices of
`e2e` and `chat-stream-rust` are `fromJSON` of the list the run needs, which ci-build-once.yml's lane filter
job computes (`e2e-legs`, `chat-stream-rust-legs`). A stood-down leg is not in the list, so it starts no runner;
it used to start a hosted runner that skipped every step. `visual` and `docs-shots` stay compose on hosted runners, because their pixels
come from the pinned Playwright container.

### The standalone lanes on the pool

The same workflow runs six standalone-stack lanes natively as `E2E native (<lane>)`: chat-stream-rust (three
shards, the compose lane's weights `61:16:33`), deepwiki-stack, index-stream-rust, native-client-conformance,
handoff-journey and loadgen-seed (the seed of the load test, `deploy/scripts/loadgen-seed.sh`; it has no compose
counterpart). They run `deploy/scripts/standalone-stack.sh` with `E2E_STACK=native` over
`deploy/native/standalone-full.mjs`, the standalone-full compose file plus the Rust agent overlay as a native
table. That table also carries the deltas of the conformance and handoff overlays. The lanes need both build
jobs. `native-build` builds the Go binaries and web bundles, now including `elitea-scheduler`,
`elitea-grpc-health`, `e2e-span-recorder` and `grpcurl`. `native-build-rust` (`scripts/e2e/build-native-rust.sh`) builds the five
Rust services (worker, vector, doc-extractor, the DeepWiki and Inventory engines) and the LLM gateway. The
gateway is Go outside `go.work`, so it builds with `GOWORK=off` on its own `go.mod`'s Go. They are built on the
pool and never lifted from an image, because the images link a different glibc from the pool's. That job has
no Rust cache: the cache budget has no room for a release target directory, and the one Rust entry caches the
test profile. It builds cold, in two parallel legs of one pod each (`E2E native build (Rust, worker)` and
`(Rust, engines)`, `NATIVE_RUST_SERVICES`). As one job the five built one after another for 33 minutes, which
was the pull request's critical path. The time went to 3 minutes of fetching git crates, 12 of worker, 2 of
vector, 5 of doc-extractor, 3 of DeepWiki, 6 of Inventory and 1.5 of gateway. The worker leg builds the worker,
vector and the gateway. The engines leg builds Inventory first, then the doc-extractor and the DeepWiki
engine, whose dependency graphs are almost all inside Inventory's. Each leg shares one target directory across
its workspaces and uploads its own artefact (`native-e2e-rust-bin-<leg>`, checked by its own sha256). The lanes
download both. Lifting the binaries from the `ci-build-once` images stays ruled out by the glibc, and the
images also build the full release profile. It keeps the release
semantics (no debug assertions, `panic = "abort"` where set) but drops the whole-program optimisation (thin
LTO, one codegen unit, opt-level 3) through `CARGO_PROFILE_RELEASE_*`. The compose image smoke runs the
shipped profile; `NATIVE_RUST_FULL_RELEASE=1` builds it natively. Neither build job
depends on `ci-build-once`. The feature set is the image's: each Containerfile runs `cargo auditable build
--frozen --release` with no feature flag (default features), and the script runs `cargo build --locked
--release --bin <service>` with none either, so the lanes never run an `--all-features` binary (the worker's
`sandbox-supervisor` and the engines' test-only `loopback-git-http` stay off). `--bin` only skips the
DeepWiki engine's bench and parity binaries; each service is a one-package workspace, so the features resolve
the same.

What the native table does differently from compose, and why:

- The runtime PKI is minted on the host (`standalone-stack.sh certs`), which needs Python's `cryptography`,
  so each lane installs a pinned copy with `actions/setup-python`. The handoff lane adds a pinned `awscli`.
- Host names in `worker-runtime.rust.json` resolve through the pod's `127.0.0.x` name map. The gateway's
  egress allowlist gains `127.0.0.0/8`. The worker's allowlist matches host names, not addresses, so it
  needs no change.
- doc-extractor's `network_mode: none` becomes `PEER_UIDS` set to the runner's uid. It only listens on its
  Unix socket. Its read-only root, dropped capabilities and memory and pid limits have no native equivalent.
- The Python and Go mocks run from source. The migrate and init jobs are one-shots. The OpenTelemetry
  collector is `deploy/e2e-span-recorder`, a small Go program that `native-build` builds. It accepts OTLP/HTTP
  protobuf on the collector's address. On the chat legs, `chat-stream-e2e.sh` sets `CHAT_TRACE_RECORDER_FILE`,
  and the program appends every trace export to that file in the collector file exporter's JSON format. The
  compose recorder (`deploy/docker-compose.trace-recorder.yml`) writes the same format. So the trace journey
  (`e2e/observability/chat-trace.spec.ts`) and `scripts/ci/assert-chat-trace.mjs` run on the native legs too.
  Its Go test holds its output to a line the collector itself wrote (`testdata/collector.jsonl`), and
  `assert-chat-trace.test.mjs` parses both files to the same spans. Like the collector, it has no health
  check. A spans file it cannot open, or an address it cannot bind, stops it at once, so `up` fails. The chat
  script also asks its `/healthz` before the journeys and fails the leg, naming the recorder, if it does not
  answer. Metrics and logs exports are accepted and dropped.
- No Redis and no new internal HTTP: the services talk gRPC over mTLS or NATS, exactly as in compose.

Pinned parallelism per lane:

| Lane | Runner | Parallelism |
|------|--------|-------------|
| chat-stream-rust ×3, deepwiki-stack | Playwright | 1 worker (`chat-stream-e2e.sh --workers=1`) |
| index-stream-rust | Playwright | 1 worker (`index-stream-e2e.sh --workers 1`) |
| native-client-conformance | `go test` | one run against the one stack |
| handoff-journey | `cargo test` | `--test-threads=1` (`handoff-live.sh`) |
| loadgen-seed | `loadgen seed` | one seed run and its repeat against the one stack |

Where these lanes run, `ci-web-e2e.yml`'s compose versions stand down on a pull request. They come back as the
image smoke when `reaches-images` says the change touches what only images prove. That now includes the
compose half of the standalone stack scripts. Only leg 1of3 of chat-stream-rust runs as the smoke (its computed matrix list).
Pushes, the nightly run, forks, Dependabot and runs with `ENG_RUNNER` off keep the full compose versions.

What stays compose or hosted, and why:

- **chat-stream-real and `nightly-real-llm.yml`** stay compose. The model server (`llm-real`) is an image
  holding llama.cpp and two GGUF models, and the pool has neither. The table lists the service as
  `NATIVE_ABSENT` and refuses the `real-llm` profile. Taking them native needs a pinned llama.cpp release
  binary and the models, with their sha256s, in the pool image.
- **`deepwiki-real-engine.yml`** stays compose. Its `engine_image` input is an image by design, its overlay
  replaces llm-mock with an image-only stub, its script builds the images, and it runs weekly, so there is no
  queue to win back.
- **code-sandbox** stays compose: its supervisor runs containers, which the pool cannot.
- **`visual` and `docs-shots`** stay compose, for the rasteriser reason above.
- **`ci-governed-conformance.yml`** stays on hosted runners. Its clients call `graph.microsoft.com` and
  `login.microsoftonline.com`, which the governed mocks answer. Those names are deliberately absent from the
  pod's hostAliases, so a pool job cannot resolve them to the mocks. Also, governed-mocks binds port 443,
  which a non-root process cannot.

### How a job is routed

A routed job's `runs-on` is exactly `ROUTED_RUNS_ON` from `scripts/ci/check-runner-routing.mjs`. That
expression sends the job to `eng-runner` only when **all** of these hold. Otherwise the job goes to
`ubuntu-latest`.

1. The repository variable `ENG_RUNNER` is `on`. It is unset by default.
2. The repository is `elitea-ng/elitea-platform`, so a fork's own push or schedule stays hosted.
3. Neither `github.actor` nor `github.triggering_actor` is `dependabot[bot]`.
4. The event is one of:
   - `pull_request`, when its head repository is this repository (not a fork) and its author is not
     Dependabot;
   - `push` (no workflow starts on one today: `check-no-push-triggers.mjs`);
   - `schedule` and `workflow_dispatch`, the runs on main that write the caches. The Go and npm cache paths are
     the same strings on both kinds of runner and unpack into the same `HOME`, so an entry the pool saves is the
     one a hosted reader would have saved. One writer per key still holds.

These are the events the job-started hook accepts. Each is an `==` arm of an allowlist. A condition written as
"anything but X" would let `pull_request_target`, `workflow_run` and `issue_comment` through, and none of those
may reach the pool. `merge_group` stays hosted: its payload does not say who wrote the queued change, so a
Dependabot bump could reach the pool through it.

`scripts/ci/check-runner-routing.mjs` (run in `no-binaries.yml`) fails the pull request when:

- a `runs-on` can resolve to `eng-runner` without that exact expression, whether as a literal, a list, a group,
  a matrix value or any other expression;
- a routed job has `container:`;
- a routed job has `services:` and an image is not `poolEmptyImage(<image>)`, or it does not run
  `native-services` exactly once, unconditionally, after `eng-runner-env`, with inputs that match the block:
  the same kind of server, version, ports, user, password, database, `postgres -c` settings and NATS
  JetStream; with `storage` set exactly when the hosted compose step runs; and with
  `native-services-logs` on `failure()` after it. A service the action cannot run (a registry, say) keeps the
  job hosted;
- a routed job has a step, or a step inside a local composite action it uses, that runs docker, podman, kind,
  sudo, apt, systemctl or `playwright install` (the image bakes the browsers, read-only), or uses a
  `docker/*` or kind action, unless that step's `if:` starts with
  `runner.environment == 'github-hosted'`;
- a routed job is in a workflow, or is called from a workflow, that can start on an event outside
  `pull_request`, `schedule` and `workflow_dispatch`;
- a routed job runs `node`, `npm`, `npx`, `go`, `cargo`, `rustc`, `rustup` (or `assert-rust-toolchain.sh`),
  `python`, `pip` or `python3 -m pip install` but has no step that installs it (`actions/setup-node`,
  `actions/setup-go`, `actions/setup-python`, or `eng-runner-env` with `node: "true"` or `rust: "true"`);
- a routed job does not run `./.github/actions/eng-runner-env` unconditionally, before every action other than
  the checkout. A sparse checkout must include that action's directory.

Its test evaluates the expression the way GitHub evaluates it. It covers a fork, a same-repository PR,
Dependabot, `merge_group`, `push`, `schedule`, `workflow_dispatch`, `pull_request_target`, `workflow_run`, and
the variable unset or off. `check-no-push-triggers.mjs` refuses `pull_request_target` in every workflow.

**Turn it on or off.** Go to Settings → Secrets and variables → Actions → Variables and set `ENG_RUNNER` to `on`.
Set it to `off`, or delete it, to send every job back to `ubuntu-latest` on its next run. Neither change needs
a pull request.

**When the pool is down.** Routed jobs stay queued, and `ci-gate` waits for them. Set `ENG_RUNNER` to `off`,
then re-run the failed or cancelled jobs (or push again).

**Caches.** `actions/cache` works on the pool through the GitHub cache service. The writers are unchanged, one
per key: the scheduled runs on main write, on the pool when they are routed. Pull requests only read. An
entry is found only when its key AND its version match, and the
version is the SHA-256 of the `path:` strings exactly as written, plus the compression method
(`@actions/cache` `getCacheVersion`; the `version` field of the caches REST API shows it). Three things follow:

- The custom image has `zstd`, so the compression part of the version matches the hosted one.
- The Go and npm caches (`.github/actions/main-write-cache`) spell their paths `~/...`, the same string on both
  kinds of runner, so the version matches.
- The archive holds paths relative to `GITHUB_WORKSPACE`, and `../../..` of the pool's workspace
  (`/home/runner/_work/<repo>/<repo>`) is `/home/runner`, as on a hosted runner, so an entry unpacks into the
  mounted `~/.cache` and `~/go`. The action checks that before it restores, and logs `cache: SKIPPED` on a
  runner where it does not hold.
- A path written from `CARGO_HOME` (under `_work` on the pool) is a different string, so its version differs and
  the entry is never found. `Swatinem/rust-cache` builds its paths that way; none of the jobs routed here uses
  it.

### Security model

The repository is public. A fork's pull request runs the fork's copy of the workflow files, so it can write
`runs-on: eng-runner` itself. The routing above decides where **our** jobs go and keeps fork and Dependabot
jobs on hosted runners, but it is not a security control. The guards are:

1. **The runner group gives access to selected repositories only.** Organisation settings → Actions → Runner
   groups.
2. **Fork pull-request runs need approval for every external contributor.**
3. **The job-started hook (deployed 2026-11-20).** `deploy/ci-runners/job-started.sh` runs on the
   runner before any step. It refuses every job that is not from an allowed repository, and every event outside
   `pull_request`, `schedule`, `workflow_dispatch` and `push`. It also refuses a pull request whose head is a
   fork, and Dependabot. The owner's GitOps chart deploys it; the repository copy is the tested reference.
   The runbook is `deploy/ci-runners/README.md`.

The hook is the only layer that refuses a fork job whose own YAML targets `eng-runner`, so keep approving fork
runs with care. The close-time run of `cancel-merged-pr-runs.yml`, which a fork's close also queues for
approval, needs no approval: its hourly sweep covers that pull request.

`cancel-merged-pr-runs.yml` uses `pull_request: [closed]` and an hourly schedule, not `pull_request_target`.
GitHub blocks `pull_request_target` by default from 2026-12-02. A fork or Dependabot close gets a read-only
token, so the close-time pass logs a notice and does nothing. The hourly sweep then cancels the unfinished
runs of every pull request merged in the last 2 hours and deletes closed pull requests' caches.

## Security scanners

| Scanner | Where | When |
|---|---|---|
| `govulncheck` | `dependency-scanning.yml`, step in the folded job. Covers every `go.work` module and `services/elitea-llm-gateway` with `GOWORK=off` | A pull request that changes `go.mod`, `go.sum` or `go.work`; every night |
| `cargo-deny` | The same job, `deny.toml`, every tracked `Cargo.lock` | A pull request that changes a `Cargo.toml` or `Cargo.lock`; every night |
| CodeQL | `codeql.yml` (Go, the gateway with `GOWORK=off`, JavaScript/TypeScript, Actions), on eng-runner: the Go legs take `file(1)` from `eng-runner-env` (`file: "true"`) so the tracer sees the static `go` binary, and the JavaScript leg sets up Node for the TypeScript extractor. Results go to code scanning | Every night on `main`, which opens or updates one issue per language. A dispatch from a branch uploads its results under that ref and leaves the issues alone |
| Secret scanning and push protection | GitHub repository settings | Always on |

An advisory that cannot be fixed now goes in `deny.toml` (`ignore`) or `scripts/ci/govulncheck-allowlist.json`
with a reason and an expiry date. An entry with no date, or a date in the past, fails the job.

## Services on the self-hosted pool

The `eng-runner` image ([`deploy/ci-runners/image`](../../deploy/ci-runners/image/README.md)) carries the
servers that jobs otherwise get from `services:` or compose. These are PostgreSQL 18, nats-server and the nats CLI,
Qdrant, OpenBao, RustFS and `rc`, fake-gcs-server, oidc-provider-mock and nginx. It also carries the Playwright
1.62.1 browsers with their system libraries. The pool has no container engine, so a job there runs them as
processes, as the runner user, with their data under `_work`. Their versions are the ones the workflows and the
compose files pin. A change to one of those pins needs the same change in the Containerfile.
`check-playwright-image-tag.mjs` enforces this for Playwright. A native stack reaches its services by their
compose names through the pod's per-service loopback addresses
([name map](../../deploy/ci-runners/README.md#native-stack-name-map)).

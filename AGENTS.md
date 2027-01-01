# Elitea Platform

## Scope and maturity

This repository is the greenfield replatform prototype for Elitea. Go services
own the product domains and the product data. The Rust worker
(`services/elitea-worker-rust`) runs agent and indexing execution. Rust engines
serve DeepWiki, Inventory, vector search, code running and document extraction.
Architecture decisions (ADRs) live in the separate `elitea-docs` repository.
That repository is not in this tree, so do not open ADR paths as local files.
ADRs are linked by URL, for example
`https://github.com/elitea-ng/elitea-docs/blob/main/docs/internal/03-architecture/adrs/`.
This repository carries its own documentation: the published site in
`apps/elitea-docs/` and the notes in `docs/`.
Only `Approved` ADRs are final. `In Review` records constrain prototype work but
still require owner approval; code here is not evidence that a decision is final.

Treat the repository as pre-production until the documented compatibility,
security, tenant-isolation, migration, and failure-mode gates pass. Do not copy
prototype shortcuts into new code merely to preserve current behavior.

## Repository map

| Path | Ownership |
| --- | --- |
| `services/elitea-main/` | Go API, auth, control plane, persistence, and browser streaming |
| `services/elitea-scheduler/` | Go price-catalogue sync, budget write-back and retention sweeps. It does not dispatch product schedules; `services/elitea-scheduler/RETIREMENT.md` records the split |
| `services/elitea-llm-gateway/` | Go LLM gateway: budgets, request logs, guardrails, and the provider call itself. It sits outside `go.work`; build and test it with `GOWORK=off` |
| `services/elitea-subapp-host/` | Go host for the DeepWiki and Inventory sub-applications: provider SPI, admission, egress checks, and the engine sidecars |
| `services/elitea-egress-proxy/` | Go egress boundary for sandbox runs whose project restricts the network to a host allowlist |
| `services/elitea-worker-rust/` | The Rust agent and indexing worker. It consumes the NATS JetStream command bus |
| `services/elitea-deepwiki-engine/` | Rust DeepWiki engine, a sidecar of the sub-application host |
| `services/elitea-inventory-engine/` | Rust Inventory engine, a sidecar of the sub-application host |
| `services/elitea-vector/` | Rust vector facade: the only Qdrant client, with project scope injection |
| `services/elitea-code-runner/` | Rust sandbox code runner. Its own `AGENTS.md` states its ownership boundary |
| `services/elitea-doc-extractor/` | Rust document extraction sidecar of the worker, over a Unix socket |
| `apps/elitea-web/` | The web UI (React SPA); also builds the console and the maintenance page. The web image also builds `apps/elitea-docs` and serves it at `/docs/`. Its style checks are in [Web style checks](#web-style-checks-appselitea-web) |
| `apps/elitea-docs/` | The documentation site (Astro and Starlight): user, deployment and development pages, plus one what's-new file per change in `src/content/whats-new/` |
| `apps/elitea-desktop/` | Desktop client for macOS, Windows and Linux: a Tauri 2 host around the desktop build of `apps/elitea-web`, with a local agent |
| `apps/elitea-mobile/` | Mobile app "Elitea AI" (Expo / React Native): a standalone npm project with its own `AGENTS.md`; its API client is generated from `services/elitea-main/api/openapi/v2.yaml`, and `ci-mobile.yml` fails when it is stale |
| `brand/` | The Elitea AI brand guide (static site + `BRAND.md` for agents), published to GitHub Pages at `/brand/`; read `brand/BRAND.md` before any work that touches colour, type, the logo or UI copy. Its own `AGENTS.md` says how to edit it |
| `libs/go/` | Shared Go libraries; keep dependencies narrow and consumer-driven |
| `libs/ts/client-core/` | `@elitea/client-core`: pure TypeScript that the web, desktop and mobile clients compile from source (brand defaults, chat stream parsing). Its README records what is shared and what is not; `docs/client-feature-parity.md` tracks features across the three clients |
| `libs/ts/elitea-client-core/` | `elitea-client-core`: the TypeScript core of the coding clients (sign-in, token store with a cross-process lock, API client, project resolver, event stream), no host imports. `extensions/pi-elitea` ships a copy of it (made by `prepack` into `src/core`, ignored by git); its README says how a client uses it |
| `apps/elitea-cli/` | The `elitea` command line (`login`, `logout`, `whoami`, `token`, `ask`, `resume`, `agents export\|validate\|diff\|apply`): the public npm package `@elitea-ng/cli`, built on `libs/ts/elitea-client-core` (copied into `src/core` by `scripts/sync-core.mjs`, ignored by git), no runtime dependency. CI is `ci-elitea-cli.yml`; `publish-elitea-cli.yml` publishes it to npmjs with provenance by trusted publishing |
| `extensions/pi-elitea/` | Elitea support for the Pi agent harness, published as `pi-elitea-ng`. It ships a copy of `libs/ts/elitea-client-core` |
| `libs/rust/` | Shared Rust crates (agent runtime, conversation, object ids, engine cores). Vendored code sits in `libs/rust/vendor/` |
| `libs/jsonschema/`, `libs/provider/` | Versioned JSON schemas (audit, guardrail, runtime) and provider material |
| `libs/proto/` | Versioned cross-language contracts and generated-code inputs. Buf configuration is present (`buf.yaml`, `buf.gen.yaml`); `Taskfile.yml` runs `buf lint` |
| `deploy/` | Compose stacks, the two Helm charts (`deploy/helm/elitea`, `deploy/helm/elitea-sandbox-runtime`), Argo CD and kind recipes, and the standalone stack script |
| `docs/` | Repository notes that bind work here: `ARCHITECTURE.md`, `UPGRADING.md` and `upgrading/`, `contributing/`, `runtime-command-bus.md`, `client-feature-parity.md`. Architecture decisions belong in the separate `elitea-docs` repository |

### Web style checks (`apps/elitea-web`)

- `npm run lint` runs `.oxlintrc.json`. Of the spacing rules it fails only
  on raw px (`elitea/raw-px-spacing` has no options there). It does not run
  `elitea/page-h1`, `elitea/status-chip`, `elitea/search-input`,
  `elitea/mui-icon`, `elitea/theme-value`, `elitea/raw-size` or
  `elitea/legacy-palette-id`. A clean lint does not mean that check 10 passes.
- `npm run theme-gate` runs checks 1–11. Check 11 stops `role.primary` and
  `primary.main` (any variable before `.palette`, ternaries, the value on the
  next line, `color="primary"` on Typography, Link and icons) as a `color:`.
  A text takes `role.primaryText`, which reads 4.5:1 in both themes. The `fill`
  and `stroke` of an icon need only 3:1 and are not checked. The uses that were there are counted in
  `scripts/lib/primary-text-uses.json`, which can only get shorter. Check 10
  is the ADR-0062 style
  ratchet (`scripts/style-ratchet.oxlintrc.json`): it counts rem spacing,
  spacing off the scale, raw px spacing, the rules above that lint does not
  run, MUI parts used past their `shared/ui` wrappers, raw colours, ad-hoc
  radii, internal MUI selectors and `theme.palette` reads. Per folder and
  kind, a PR must not raise the count.
- Check 10 also counts in folders where `.oxlintrc.json` turns a style rule
  off, and it counts a value under an `oxlint-disable` or `eslint-disable`
  comment. Do not add such a comment for a rule that check 10 runs, except in
  a place on the list of legal exceptions: the `overrides` of
  `scripts/style-ratchet.oxlintrc.json`. A new entry needs the approval of
  the ADR-0062 decision owner.
- Without `--base <tree>`, check 10 only prints the counts. CI writes the
  base tree with `scripts/style-ratchet-base.mjs` on a pull request.
- Take colours from the colour roles, `theme.vars.palette.role.*`. Write
  spacing as a step of the scale: `theme.spacing(n)` or a unitless `sx`
  number. Take a part that more than one module needs from `shared/ui`.
  The spacing, check 10 and `elitea/no-raw-color` messages name the fix;
  for colour it is `theme.vars.palette.role.*`.

- Take an icon from `src/shared/ui/icons`:
  `<SvgIcon component={CloseIcon} inheritViewBox />`. Check 10 counts each
  import from `@mui/icons-material`, in `shared/ui` too, and names the icon to
  use by the map `src/shared/ui/icons/mui-pairs.json`. An icon with no pair
  goes into the set: one SVG with `currentColor` in `svg/`, its module and its
  row in the map.
- Take these values from the theme. Check 10 counts each one that is written
  by hand, in `shared/ui` too, and names the fix:
  - weight, line height, letter spacing and case: a text style, such as
    `<Typography variant="labelStrong">` (600); a 12 px text of 600 takes
    `labelSmall` (500);
  - the monospace family: `monoFontFamily` from `shared/brand/typeScale`;
  - a time in a transition: `theme.vars.brandMotion.fast` (120 ms) or `.base`
    (200 ms), which are 0 when a person asks for less motion. In `sx`, write a
    plain `transition` with them, not `theme.transitions.create()`;
  - a shadow: `theme.vars.palette.boxShadow.default`; a text has no shadow;
  - a focus ring: nothing, the common rule draws it; a part that draws its own
    uses `focusRingSx` from `shared/brand/focusRing`;
  - a width in a media query: `theme.breakpoints`.
- Take a height, a width, a limit of them and the width of a border from
  `shared/brand/sizes`: `sizeRem(28)`, `${BORDER_WIDTH.thin} solid`. Check 10
  counts each one that is written by hand, in `shared/ui` too, and names the
  step or the nearest ones. When none fits, ADR-0062 Amendment 7, item 10,
  says what to do. `theme.spacing()` is not a size: it shrinks in the
  compact density. The width of a page comes from its template.

## Architecture boundaries

- Preserve public HTTP paths, legitimate-user outcomes, SDK behavior, and
  required realtime behavior during the drop-in migration. Documented security
  corrections intentionally break header trust, implicit admin, unscoped or
  unsafe token/session behavior, open redirects, raw errors and cross-tenant
  access; compatibility never requires preserving a vulnerability.
- Do not preserve, port or reintroduce the legacy runtime's plugin loading,
  Arbiter pickle payloads, global service locators, internal Python RPC aliases,
  or hot-installed dependencies as target architecture.
- Durable asynchronous worker commands use the runtime command bus, NATS
  JetStream (docs/runtime-command-bus.md); PostgreSQL is the authority and the
  bus is transport only.
- Synchronous internal service-to-service calls use gRPC over mTLS, with the
  contracts in `libs/proto` (as the worker's control, output and content planes
  on 9443–9445 already do; ADR-0031's `elitea-vector`). Internal REST is not
  added for new service-to-service paths. HTTP/JSON is for browser- and
  client-facing APIs; existing internal HTTP/JSON endpoints (identity,
  credential redemption, provider catalogs, artifact grants) move to gRPC
  when they are next reworked, not as a separate rewrite.
- Pod-local Unix-socket sidecars are the one exception to "over mTLS", not to
  "gRPC": a sidecar that runs in the SAME pod (or compose project) as its one
  caller and is reached only through a Unix domain socket in a directory the
  two containers share — `elitea-doc-extractor` for the Rust worker, as the
  Inventory and DeepWiki engine sidecars already are for the sub-application
  host — speaks gRPC with its contract in `libs/proto`, has no TCP listener,
  and carries no TLS: there is no network between the peers to protect and no
  certificate that could name a same-host process better than the kernel
  does. In its place the sidecar MUST check the peer: it reads the connecting
  process's credentials (`SO_PEERCRED`) and serves only the configured caller
  uid(s), refusing every other peer `PERMISSION_DENIED`, with the uid(s) set
  from the chart/compose values next to the caller's `runAsUser`. A sidecar
  that gains a TCP listener, a second caller outside the pod, or a caller
  whose uid cannot be fixed, falls back under the mTLS rule.
- Durable messages contain identifiers, immutable revisions, encrypted
  references and non-sensitive bounded metadata. Plaintext prompts, repository
  content, tool payloads, secret values, bearer credentials, arbitrary
  serialized objects and raw internal errors do not enter the command bus.
- Sign the exact serialized envelope body bytes and verify before decode; never
  call protobuf canonical. At-least-once exact redelivery is valid and must
  reach durable inbox/claim idempotency.
- PostgreSQL is the source of truth for execution state. The command bus is
  transport, not the workflow database. Consumers must be idempotent and generation-fenced.
- Go owns product data and migrations. The Rust worker owns execution-local
  state and checkpoints only. Vector data sits behind `elitea-vector`, the
  only Qdrant client.
- Provider access is split: Go owns provider descriptors, authorization,
  policy, routing, health, and grants. The LLM gateway
  (`services/elitea-llm-gateway`) makes the provider call itself.
- Execution grants activate only after claim and bind to command, generation,
  claim attempt, lease epoch and workload identity. Provider egress is enforced
  outside the worker process; a Go package interface alone is not a security
  isolation boundary.

## Working agreements

- Before editing, run `git rev-parse --show-toplevel` and `git status --short`.
  Preserve unrelated changes.
- Prefer explicit constructor dependencies and domain interfaces. Do not add a
  new service locator, shared mutable registry, or package named after a retired
  framework abstraction.
- Add or change a cross-language contract in `libs/proto/` before depending on
  an unversioned map or event name. Reserve removed protobuf field numbers and
  run the Buf compatibility checks (`buf lint` on `libs/proto`).
- Keep API errors typed and safe for callers. Log internal causes with trace and
  execution identifiers; never return raw `err.Error()` across a trust boundary.
- Enforce authentication, project authorization, and tenant context before
  mounting product, admin, or storage handlers. Do not add a legacy-runtime
  bridge back: the shadow comparator, the cutover reverse proxy and endpoint
  tracker, and the Redis remote-call auth client are deleted (issue #383), and
  `internal/api/TestNoLegacyBridgeWiringReturns` fails if one returns.
- Use transaction-local tenant selection and repository-owned versioned
  migrations. Never return a pooled connection after releasing it or use
  session-scoped tenant state across requests.
- Do not add credentials, private URLs, local `.env` values, or development
  defaults that act as secrets. TLS verification is mandatory outside an
  explicitly isolated test.
- Do not edit generated files, caches, or tracked binaries.
  Build outputs such as `services/elitea-main/elitea-main`
  should not be updated or newly committed.

## Unsafe Rust: two exceptions

First-party Rust crates set `unsafe_code = "forbid"`. Vendored code
(`libs/rust/vendor/`) is reviewed as vendored code. There are TWO
first-party exceptions, and no others:

1. `apps/elitea-desktop/src-tauri/browser-driver-macos` (owner decision on
   #1634, 2026-11-05), the desktop browser pane's macOS WebKit FFI crate.
   Why: objc2-web-kit declares every WebKit method as an `unsafe fn`, Tauri
   gives the webview as a raw `WKWebView` pointer, and wry and Tauri expose
   neither content rule lists nor native Back, Forward and Stop.
2. `apps/elitea-desktop/src-tauri/browser-driver-windows` (owner decision
   on #1593, 2026-11-08), the desktop browser pane's Windows `WebView2` COM
   crate. Why: webview2-com declares every `ICoreWebView2` method as an
   `unsafe fn`. The crate may call ONLY the `WebView2` COM methods that
   give the page's own CDP (`CoreWebView2`,
   `CallDevToolsProtocolMethod`, `CallDevToolsProtocolMethodForSession`,
   `GetDevToolsProtocolEventReceiver`, `add_`/`remove_DevToolsProtocolEventReceived`,
   the event arguments' `ParameterObjectAsJson` and `SessionId`) and the
   native `GoBack`, `GoForward` and `Stop`.

- Rules in both crates: `unsafe_code = "deny"` (not `allow`) in the lints;
  `#[allow(unsafe_code)]` on each function or block that needs it; a
  `// SAFETY:` comment on every `unsafe` block that says why it is sound
  (clippy `undocumented_unsafe_blocks = "deny"`); safe functions only in
  the public API.
- The desktop host crate (`apps/elitea-desktop/src-tauri`) and every other
  crate stay `forbid`, the Linux pane driver
  (`browser-driver-linux`, safe webkit2gtk bindings) and the shared driver
  core (`browser-driver-dom`) included. Put new WebKit FFI in
  `browser-driver-macos` and new `WebView2` FFI in `browser-driver-windows`,
  behind a safe function.
- Any other crate that needs `unsafe` needs its own owner decision first,
  recorded here.

## Language (ASD-STE100)

Write all agent-authored text in ASD-STE100 Simplified Technical English. This
rule applies to GitHub issues, pull-request bodies, review comments, commit
messages, and documentation changes in this repository.

- Write short sentences: maximum 20 words for an instruction, maximum 25 words
  for a description.
- Give one instruction per sentence. Use the active voice and the present tense.
- Start each instruction with the verb.
- Use one approved term for one thing. Do not switch between synonyms for the
  same object.
- Keep paragraphs short: maximum 6 sentences.

Code identifiers, file paths, command lines, log excerpts, and quoted output
are exempt from these rules.

## Verification

Start with targeted checks, then expand in proportion to the change:

```bash
task test
task vet
task lint
task build
```

Read the exit status of `task test` directly. Do not pipe it through `grep`,
`tail` or `head` and then read `$?`. A pipeline reports the status of its LAST
element, and that has produced several false green reports here.

`task test` runs `scripts/go/workspace-run.sh test`. The script runs every
workspace module and prints a summary. Read the summary:

- A `FAIL` line names the module that failed. The run continues past it, so a
  later `PASS` line does not cancel it.
- A `NOT COVERED` line names a Go module on disk that this command did not
  open. `services/elitea-llm-gateway` is always there. It sits outside
  `go.work`, it builds with `GOWORK=off`, and `ci-gateway.yml` runs it. A green
  `task test` is not evidence about that module.
- A `workspace-run skip ledger` line gives the number of tests that skipped
  themselves, and names each one with its reason. `go test` prints `ok` for a
  package whose tests all called `t.Skip`, so a suite that ran and a suite
  that did nothing look the same without this list. Eighteen suites did
  exactly that (#423). A skipped test gave you no result. Read the list before
  you call a run green.
  - `DECLARED` means `scripts/go/declared-skips.txt` states why the test
    cannot run in this environment.
  - `UNDECLARED` means nothing states why. Give the test what it needs, or add
    the reason to that file. Set `ELITEA_REQUIRE_DECLARED_SKIPS=1` to make an
    undeclared skip fail the run, as CI does.
- In CI, the run is split into shards (`scripts/go/test-shards.json`). A
  shard sets `ELITEA_GO_PACKAGES_FILE`, and its summary shows a `SHARD` line
  for each module that another shard runs. A `SHARD` line is not a pass.
  `node scripts/ci/go-test-shards.mjs check` proves that each package is in
  exactly one shard. Run it after you change the shard file. The shard with
  the pattern `...` gets each new package that no other shard names. A package
  that is too long for one shard can be split by test name: a pattern
  `path#1/2` in one shard and `path#2/2` in another (`internal/infra/db/repos`
  does this). `check` fails unless all parts are claimed, and a part run
  prints its test count. If a package grows past what its parts' `-run`
  expression can hold (about 100 000 bytes), add parts.

For Go-only work, run from `services/elitea-main/`:

```bash
go test ./...
go vet ./...
```

For deployment changes, also run `task helm:lint` and render the affected chart.
For protocol or compatibility work, add fixtures covering exact statuses,
headers, nested/null JSON, auth and tenant isolation, database effects,
idempotency, retries, ordering, reconnect, HITL, and rollback. A skipped
credential-dependent contract suite is not a passing compatibility gate.

## Delivery

Use Conventional Commits. Keep architecture-document changes in the separate
`elitea-docs` repository and implementation changes here, linked by the
relevant ADR or specification URL.
Pull requests must state the compatibility surface changed, security assumptions,
failure modes exercised, and checks that were run or intentionally skipped.

**No attribution footer.** Do not add a "Generated with Claude Code" (or similar
model- or tool-name footer) to pull requests, review comments or commit
messages. The PR author is the signing identity.

**Open a pull request as a draft.** CI runs in two tiers
(`docs/contributing/ci.md`). A draft runs only the fast tier: static gates,
vet, lint, unit tests, Rust format and Clippy. Follow these steps:

1. Open the pull request with `gh pr create --draft`.
2. Push fixes until `CI / fast-gate` is green. Act on the first failed job.
   On a draft `ci-gate` is skipped (grey), not failed: read `fast-gate`.
3. Mark the pull request ready with `gh pr ready`. This starts the heavy tier:
   E2E, the Rust test chains, desktop and kind.
4. Merge when `CI / ci-gate` is green. `ci-gate` fails when a job that must
   run failed or is missing.

Do not mark a pull request ready before the fast tier is green. Do not mark a
pull request ready only to see the heavy tier on code that you have not tested.
A new workflow needs a job in `ci.yml`, an entry in `scripts/ci/tier-paths.json`
and a place in `ci-gate`. `scripts/ci/check-tiering.mjs` checks this.

**Numeric ids only shrink.** Projects, chats, agents, toolkits and skills move
from numbers to GUIDs (#4459). `scripts/ci/check-numeric-ids.mjs` fails a pull
request that adds an integer id column without a line in
`services/elitea-main/migrations/id_columns.json`, or a tenant schema name built
outside `tenantschema`, a number type for such an id in TypeScript, or `Number()`,
`parseInt()` or arithmetic on one in the TypeScript clients (read ids with
`parseObjectId` / `idOrNone` from `@elitea/client-core/ids`), or a new integer-typed
id of these objects in Go or Rust where the count grows. It warns about one in proto
and `v2.yaml`.
What to do: `docs/contributing/ci.md`, "Numeric ids only shrink".

**Ids of these objects have a Go type.** `libs/go/objectids` holds `ProjectID`,
`ConversationID`, `ApplicationID`, `ApplicationVersionID`, `ToolkitID`, `SkillID`,
`SkillVersionID` and `AgentTeamID`. A new handler parses an id once, at the edge,
with `objectids.Parse<Type>` (`strconv.ParseInt` and `Atoi` give a bare number
that nothing can tell from a user id), checks `Valid()` where it needs a positive
id, and passes the typed value on. It writes `Int64()` only at a call into code
that takes a number for another reason (a generated query, a map of arguments, a
wire message), and never the conversion `ProjectID(n)`. In the Go packages listed
in `CLOSED` (`scripts/ci/check-numeric-ids.mjs`, ports included; no package under
`services/elitea-main` is left out) a plain integer id fails the pull request wherever
it stands, and `go` is blocking elsewhere for growth; the package comment of `objectids`
says what the types guarantee. A typed
id inside a `map[string]any` is read as missing by the executors: write `Int64()`
there.

**Ids of these objects have a Rust type too.** `libs/rust/object-ids` (crate
`elitea-object-ids`) holds `ProjectId`, `ConversationId`, `ApplicationId`,
`ApplicationVersionId`, `ToolkitId`, `SkillId`, `SkillVersionId` and `AgentTeamId`:
one newtype over the number used today, `serde(transparent)`, `Display` and
`FromStr` as the number, `Copy`, `Ord`, `Hash`. Build one with `from_i64` (or
`str::parse` or `parse_i32` for text), read the number with `as_i64` only where code or a
wire format still takes one, check `is_valid()` where a positive id is needed, and
never write a bare `i64`/`u64` for such an id. The crates in `CLOSED_RUST`
(`scripts/ci/check-numeric-ids.mjs`) fail the pull request on any plain id; `rust`
is blocking elsewhere for growth. User ids, message ids and bucket ids stay
numbers.

**Upgrade notes are one file per change.** A change that needs an operator to
act on upgrade adds `docs/upgrading/YYYY-MM-DD-<issue>-<slug>.md`
(`docs/upgrading/README.md`). Do not edit `docs/UPGRADING.md`: it is the closed
history up to 2026-11-09, and `scripts/ci/check-upgrading-notes.mjs` fails a pull
request that adds an entry to it. A shared list made every two open pull
requests conflict.

**What's new entries are one file per change.** A change that users see adds
`apps/elitea-docs/src/content/whats-new/YYYY-MM-DD-<slug>.md`: front matter
`date: YYYY-MM-DD` (the file name's date) and an optional integer `order`
(higher first among entries of one date), then one `## ` heading and plain
Markdown paragraphs. Never edit `apps/elitea-docs/src/content/docs/what-is-new.mdx`:
it renders that folder newest first, and `scripts/ci/check-whats-new.mjs` fails
a pull request that adds a section to it or an entry that breaks these rules.

# pi-elitea-ng

Elitea support for [Pi](https://pi.dev) (the agent harness): native RFC 8252 browser sign-in for development (not only a personal access token), automatic model discovery from the gateway, and the full Elitea resource surface (toolkits, agents, pipelines, usage and budgets, an ask command and a session greeting) — beyond local coding.

See [ADR-0065](https://github.com/elitea-ng/elitea-docs/blob/main/docs/internal/03-architecture/adrs/adr-0065-native-pi-extension.mdx) for the design.

## Install

```bash
pi install npm:pi-elitea-ng
```

The package is published from this repository on every stable release, to two registries (a version already on a registry is skipped, so a release that does not bump the extension's version publishes nothing new):

- **npmjs** as `pi-elitea-ng`, built by CI with a provenance attestation from the first version this pipeline publishes (0.1.0 was published by hand and has none; `npm audit signatures` verifies later ones).
- **GitHub Packages** as `@elitea-ng/pi-elitea-ng` (GitHub's npm registry only accepts a name scoped to the owning organisation). Point the scope at it and install:

  ```bash
  echo "@elitea-ng:registry=https://npm.pkg.github.com" >> ~/.npmrc
  npm login --scope=@elitea-ng --registry=https://npm.pkg.github.com   # a token with read:packages
  pi install npm:@elitea-ng/pi-elitea-ng
  ```

Releases and their changes are listed in [CHANGELOG.md](./CHANGELOG.md). To release a change to the extension, bump `version` in `package.json` and `package-lock.json` and add a matching `## <version>` entry at the top of `CHANGELOG.md`; the pull request check (`scripts/ci/check-pi-elitea-release.mjs`) fails if the three disagree.

Or load from a local checkout (development):

```bash
pi -e extensions/pi-elitea/index.ts
```

## Sign in

Run `/login elitea` and complete the browser sign-in. The extension discovers the deployment from the configured origin (`models.json` or `ELITEA_ORIGIN`), builds the authorize URL with PKCE S256 and a mandatory state, serves the loopback callback on an OS-chosen port, and exchanges the code for a native access token and rotating refresh token.

PAT fallback for headless/CI — `apiKey` in `~/.pi/agent/models.json` (canonical) or `ELITEA_API_KEY`. A stored native credential always wins over the PAT. The `models.json` value may be a literal, `$NAME` / `${NAME}` (read from the environment, as Pi does; write `$$` for a literal `$` and `$!` for a literal `!`) or `!command` (Pi runs it itself whenever you are not signed in; the extension never copies its output into the credential store). A configured PAT also works while the deployment's discovery document is unreachable.

The browser sign-in gives up after 5 minutes. If the browser showed "This app is not registered", an admin must register the native client `pi-extension` (redirect URI `http://127.0.0.1/oauth/callback`, enabled) on the deployment; the extension prints this when it gives up. Token problems are reported by kind: an expired or revoked sign-in says to run `/login elitea`, a too-old extension says which version is needed (`pi update`), and a network, 5xx or rate-limit problem says to retry later and keeps the stored sign-in. Every request has a 15 s timeout; idempotent reads are retried twice with backoff (never POSTs, never token requests).

## Configuration

| Key | Where | Purpose |
| --- | --- | --- |
| `ELITEA_ORIGIN` | env | Deployment origin. Else the origin of the `models.json` `baseUrl`, else the address typed at sign-in (kept in `extensions/pi-elitea/deployment.json`) |
| `ELITEA_API_KEY` | env | PAT fallback (canonical: `models.json` `apiKey`) |
| `ELITEA_ASK_TIMEOUT_MS` | env | Default wait of `elitea_ask` (60 s, max 10 min) |
| `models.json` `providers.elitea.baseUrl` | file | Gateway base URL (default `${origin}/llm/v1`) |

Every request carries `X-Client-Version`. The deployment registers the **`pi-extension`** native client (the extension signs in with it).

## Tools

- `elitea_discovery` — the deployment's discovery document (public, no credential).
- `elitea_list_toolkits` · `elitea_list_agents` · `elitea_list_pipelines` — the project's instances.
- `elitea_get_agent` · `elitea_get_pipeline` — one agent's or pipeline's detail.
- `elitea_get_usage` — the current-period usage report (spend, monthly limit, models[], daily[], tokens).
- `elitea_get_budget` — the project's monthly budget (limit source, spend, availability).
- `elitea_ask` — ask an agent or pipeline and return its answer. A second question to the same agent continues the conversation of this Pi session; `conversationId` names another one, and `"new"` starts a new one.
- `elitea_ask_resume` — read the answer of an earlier ask by its conversation and answer ids. It never starts a run.
- `elitea_run` — start an agent or pipeline in the background and return its execution id at once.
- `elitea_artifact_put` — upload a file or a glob (under the working directory) to a bucket. The server stores each file under a key it chooses; the result names it.
- `elitea_artifact_get` — download an object of a bucket into a file under the working directory.

The list and read tools do not change anything. An ask or a run starts an agent, which can act through its own toolkits. Output is bounded, errors are typed (401/403/409/426/429/400/5xx/transport), and text from the server is shown without control characters.

## Commands

- `/elitea-project` · `/elitea-project show` — list projects with names, suspended flags and the personal default.
- `/elitea-project switch <id>` — persist the selection (scoped by deployment and identity). With a binding file or `--elitea-project` in force, the switch is for the session only.
- `/elitea-project bind [id]` — write `.elitea/project.json` for this repository, after you confirm.
- `/elitea-skill sync | status | publish <path>` — sync the project's skills into a cache that Pi loads, list them, or import a local SKILL.md into the project, asking whether to cancel, duplicate or replace when the name exists (`--public` also publishes it to the public catalog, after a second confirmation).
- `/elitea-status` — origin, sign-in state, native auth block and current project, with the same greeting section as session start.
- `/elitea-ask <agent-id> <question...>` — the shortcut over the `elitea_ask` tool.
- `/elitea-chats` — pick one of your conversations to resume, show or export. Also `list`, `resume <id> [agent-id]`, `show <id>`, `export <id> [md|json]` (a new file in the current directory) and `new <agent-id>`.
- `/elitea-runs` — the background runs of this session. Also `check`, `decide <id>` and `stop <id>`.
- `/elitea-devices` · `/elitea-devices revoke <id>` — list the devices signed in to your account (the current one is marked) or sign one out.
- `/elitea-logout` — revoke this device's browser sign-in on the server (RFC 7009). Pi's own `/logout` only deletes the stored credential locally, so run it afterwards.
- `/elitea-whats-new` — the full bundled whats-new list with dates.

The footer shows `Elitea: <project>` for the project the tools act on (or `signed out` after a 401). The greeting appears once per extension version and only when a deployment is configured; the first run adds three setup steps. `/login` and `/elitea-status` compare the extension with the deployment's minimum client version and say when to update. A full guide is in the docs site under Integrations, Pi extension.

## Project binding

The project is, first to last: the one you switched to in this session, `--elitea-project <id>`, the repository's `.elitea/project.json`, your saved choice, your personal project, the first usable one. `.elitea/project.json` is `{"version": 1, "project_id": "254d24d7-d582-43db-8eba-218657890e39"}`, the same file the other coding clients read; it is read only when Pi trusts the project, it names a project and never an address, and a file that is wrong, or names a project you cannot use, stops the tools instead of using another project.

Contract 1.2: read `GET /social/author` for the caller's `personal_project_id`, list the accessible projects via `GET /projects/project/default/{public_project_id}` (the nil GUID segment, which names no project), then resolve **selection → personal → first non-suspended**. The selection persists in an extension state file (mode 0600); the resolution is reused for 45 s and then revalidated (re-listed, suspended check) with a single `/social/author` call, a switch in this session applies at once (a switch made in another Pi session is seen after the 45 s), and a 401 or 403 is reported as such rather than as "no usable project". Tools never send a project-scoped request without one.

## Runs that wait

An agent run can stop for a person: an approval, a question, a review step, an MCP sign-in, or the output limit. Pi opens a dialog with the agent, the tool, the arguments, the target and the project.

- "Decide later" is selected first, and Esc means the same. The run keeps waiting; nothing is approved.
- No dialog has a time limit. The wait time of `elitea_ask` stands still while a dialog is open.
- A session without dialogs (print and JSON mode) decides nothing. The result links to the run in the web app.
- A request that does not fit the dialog (8,000 characters or 60 rows for each text), that has no arguments, or that has no id cannot be approved from Pi.
- Each dialog names the question, the answer id, the conversation and the project, so you can see which run it is about.
- The extension reads the request again before it sends the decision, and sends the id of the request that you saw. The server refuses the decision when another request waits by then.
- You sign in to an MCP server on the run's card in the web app. Pi can skip the sign-in, but never sees a token of it.
- A wait for CI needs nobody. Pi reports the pull request, the checks and the time limit.

| What happens | What the run does | What you do |
| --- | --- | --- |
| Esc, or the wait time ends | It continues on the server | `elitea_ask_resume` with the ids in the result |
| The connection breaks | It continues | Nothing: Pi reads on from the last cursor, then reads the stored answer |
| Pi restarts | It continues | A background run is followed again; read an ask with `elitea_ask_resume` |
| You sign out | It continues | Pi asks nothing more; sign in to go on |

## Background runs

The Pi session file is the store. `elitea_run` writes an entry before its first request, with the UUID that both start requests carry. After a restart the extension repeats the same requests, and the server answers with the same run. A message counts as delivered when the session has it, so it is not repeated.

The messages never start or interrupt a turn. Pi follows at most 4 runs, each for at most 12 hours. A running run uses the event stream. A parked run holds no stream: one shared timer reads its answer after 5 s, then with growing steps up to 60 s. The same timer reads the count of unread notifications every 60 s. Nothing is read after a sign-out, or for a run of another project. If Pi stops to follow a run for another reason, a message says so once, with the web link; `/elitea-runs check` tries again.

## Models

The model list comes from the gateway. The limits, prices, image support and thinking levels come from the model catalogue of your personal project. The extension joins them by `gateway_model_id`. Only for an older server, which sends no such id on any entry, it uses one equal name. A model without a clear match keeps Pi's defaults (128 000 context, 16 384 output, no price).

## Session label

Each model call to Elitea carries `X-Elitea-Client-Session`: the UUID that Pi made for the session. It stays the same after `/resume`; a new session or a fork has another one. If you named the session with `pi --session-id <text>`, the extension sends a random UUID that lasts until Pi exits, because the text can name a person or a project. The label has no path, user name, project name or repository. Calls to other providers do not get the header. Pi itself also sends its session id, with a text that you typed, in `session-id`, `x-client-request-id` and the prompt cache key; the extension does not change that.

## Development

```bash
npm install
npm test           # tsx --test
npm run typecheck  # tsc --noEmit
npm run check      # typecheck, tests, the packed file set
node scripts/check-installed.mjs # pack, install in an empty directory, load (needs network)
```

Sign-in, the API client, the project resolver and the event stream are the shared client core, `libs/ts/elitea-client-core`
(see its README). It has no Pi imports and is the one place to change them. The package holds a copy under `src/core`,
which `scripts/sync-core.mjs` writes before `npm test`, `npm run typecheck` and every `npm pack`/`npm publish`; the
directory is generated and ignored by git, so edit the core, not the copy. `scripts/check-packed.mjs` follows every
import from the entry point through the file list `npm pack` would pack and fails if one is missing, so a core file that
does not ship cannot reach a release. What stays here is what needs Pi: the extension, tools, commands, the footer
and greeting, models, runs and chats, skills and artifacts. The client profile (`src/profile.ts`) sets the client id,
version and the words the core's messages use ("/login elitea", "pi update").

## License

Apache-2.0

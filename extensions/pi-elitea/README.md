# pi-elitea-ng

Elitea support for [Pi](https://pi.dev) (the agent harness): native RFC 8252 browser sign-in for development (not only a personal access token), automatic model discovery from the gateway, and the full Elitea resource surface (toolkits, agents, pipelines, usage and budgets, an ask command and a session greeting) — beyond local coding.

> **Status (v0.1.0).** All features marked shipped are implemented and tested (54 tests, typecheck clean, gateway bearer verified live). The one open operator step is the npm publish (tracked in the [pi-elitea milestone](https://github.com/elitea-ng/elitea-platform/milestone/13)). See [ADR-0065](https://github.com/elitea-ng/elitea-docs/blob/main/docs/internal/03-architecture/adrs/adr-0065-native-pi-extension.mdx) for the design.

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
| `ELITEA_ORIGIN` | env | Deployment origin (the extension reads `models.json` for the canonical value) |
| `ELITEA_API_KEY` | env | PAT fallback (canonical: `models.json` `apiKey`) |
| `ELITEA_ASK_TIMEOUT_MS` | env | Ask timeout floor (default 60 s, max 10 min) |
| `models.json` `providers.elitea.baseUrl` | file | Gateway base URL (default `${origin}/llm/v1`) |

Every request carries `X-Client-Version`. The deployment registers the **`pi-extension`** native client (the extension signs in with it).

## Tools

- `elitea_discovery` — the deployment's discovery document (public, no credential).
- `elitea_list_toolkits` · `elitea_list_agents` · `elitea_list_pipelines` — the project's instances.
- `elitea_get_agent` · `elitea_get_pipeline` — one agent's or pipeline's detail.
- `elitea_get_usage` — the current-period usage report (spend, monthly limit, models[], daily[], tokens).
- `elitea_get_budget` — the project's monthly budget (limit source, spend, availability).
- `elitea_ask` — send a question to an agent or pipeline, stream the answer back (partial answer + cursor resume hint on timeout). The conversation is private and named after the question.
- `elitea_ask_resume` — continue a timed-out or cut-off answer from its cursor.

All tools are read-only, bounded (truncated past 6000 chars) and typed (401/403/426/429/400/5xx/transport) — never a raw stack.

## Commands

- `/elitea-project` · `/elitea-project show` — list projects with names, suspended flags and the personal default.
- `/elitea-project switch <id>` — persist the selection (scoped by deployment and identity).
- `/elitea-status` — origin, sign-in state, native auth block and current project, with the same greeting section as session start.
- `/elitea-ask <agent-id> <question...>` — the shortcut over the `elitea_ask` tool.
- `/elitea-devices` · `/elitea-devices revoke <id>` — list the devices signed in to your account (the current one is marked) or sign one out.
- `/elitea-logout` — revoke this device's browser sign-in on the server (RFC 7009). Pi's own `/logout` only deletes the stored credential locally, so run it afterwards.
- `/elitea-whats-new` — the full bundled whats-new list with dates.

The footer shows `Elitea: <project>` for the project the tools act on (or `signed out` after a 401). The greeting appears once per extension version and only when a deployment is configured; the first run adds three setup steps. `/login` and `/elitea-status` compare the extension with the deployment's minimum client version and say when to update. A full guide is in the docs site under Integrations, Pi extension.

## Project binding

Contract 1.2: read `GET /social/author` for the caller's `personal_project_id`, list the accessible projects via `GET /projects/project/default/{public_project_id}` (literal segment `1`), then resolve **selection → personal → first non-suspended**. The selection persists in an extension state file (mode 0600); the resolution is reused for 45 s and then revalidated (re-listed, suspended check) with a single `/social/author` call, a switch in this session applies at once (a switch made in another Pi session is seen after the 45 s), and a 401 or 403 is reported as such rather than as "no usable project". Tools never send a project-scoped request without one.

## Execution resume

`elitea_ask` returns the settled answer (or the partial answer on timeout or a broken connection) with `execution_id`, the events URL and the frame cursor. Call `elitea_ask_resume` with the events URL and cursor to read the rest: it sends `Last-Event-ID` and returns only what came after the cursor. The events URL must be on the configured deployment origin; the bearer token is never sent anywhere else.

## Development

```bash
npm install
npm test           # tsx --test
npm run typecheck  # tsc --noEmit
npm pack --dry-run # package contents
```

## License

Apache-2.0

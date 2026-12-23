# elitea (command line)

The `elitea` command signs you in to an Elitea deployment from a terminal, keeps
the sign-in fresh, and prints access tokens for tools that take a key from a
helper command (Claude Code's `apiKeyHelper`, Codex's `auth` command).

```text
elitea login [--url <address>] [--no-browser]
elitea logout [--local]
elitea whoami [--json]
elitea token [--min-valid <seconds>]
elitea ask <agent-id> <question...> [--timeout <seconds>] [--json]
elitea resume <conversation> <answer>
```

The user documentation (admin registration of the `elitea-cli` client, exit codes,
the helper configs for Claude Code and Codex) is the docs page
`apps/elitea-docs/src/content/docs/integrations/apps/elitea-cli.mdx`.

## How it is built

- Sign-in, the token store with its cross-process lock, the API client, the project
  resolver and the resumable event stream are `libs/ts/elitea-client-core`, the same
  core the Pi extension uses. `scripts/sync-core.mjs` copies it into `src/core`
  (ignored by git) before a typecheck, test or build. This package changes no core
  file. It signs in as the native client `elitea-cli` (RFC 8252, PKCE S256, loopback
  redirect), the same flow as `pi-extension`.
- No runtime dependency: `node:` modules and `fetch`. Node 22 or newer.
- Node refuses to strip types in files under `node_modules`, so the package ships
  compiled JavaScript: `npm run build` runs `tsc` into `dist/`, and `bin/elitea.mjs`
  loads `dist/cli.js`.
- `src/main.ts` is the command parser and takes its environment, streams and signal
  as arguments, so the tests run it in-process; `src/cli.ts` is the real entry.

## Tests

`npm run check` runs the typecheck, the tests, the package-contents check and a
build. The tests run against a fake deployment (`tests/support/deployment.ts`) built
on the Pi extension's fake, which serves the real worker frames and checks requests
against the contract in `services/elitea-main/api/openapi/v2.yaml`: the native
authorization and token endpoints reject what the real server rejects (state,
PKCE, redirect, device name, rotation with reuse detection). Tests that need real
processes (two terminals refreshing together, Ctrl-C, output through a pipe) are in
`tests/processes.test.ts`. `node scripts/check-installed.mjs` installs the packed
tarball into an empty directory and runs it.

## Release

`package.json` says `"private": true` and the name is a placeholder: the npm name,
scope and registry are not decided, so nothing can be published by mistake.
`.github/workflows/publish-elitea-cli.yml` verifies and dry-runs a release by hand
and publishes nothing while the package is private. A change to this package or to
the shared core raises the version and adds a `CHANGELOG.md` entry
(`scripts/ci/check-pi-elitea-release.mjs apps/elitea-cli`).

# elitea (command line)

```bash
npm install -g @elitea-ng/cli@beta
```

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
elitea agents export|validate|diff|apply <dir>
```

In a pipeline, set `ELITEA_URL` and `ELITEA_API_KEY` (a personal access token). There is
no option for the key; it is never printed and no session file is written.

The user documentation (admin registration of the `elitea-cli` client, exit codes,
the helper configs for Claude Code and Codex) is the docs page
`apps/elitea-docs/src/content/docs/integrations/apps/elitea-cli.mdx`.

## How it is built

- Sign-in, the token store with its cross-process lock, the API client, the project
  resolver and the resumable event stream are `libs/ts/elitea-client-core`, the same
  core the Pi extension uses. `scripts/sync-core.mjs` copies it into `src/core`
  (ignored by git) before a typecheck, test or build. This package changes no core
  file for its own sake (the one shared change is that a redirect is never followed with a credential). It signs in as the native client `elitea-cli` (RFC 8252, PKCE S256, loopback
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

The npm package is `@elitea-ng/cli`; the command stays `elitea` and the native
client id stays `elitea-cli`. A version with a pre-release part (`0.2.0-beta.1`)
goes out under the npm tag `beta`, any other version under `latest`.
`.github/workflows/publish-elitea-cli.yml` verifies a release and, when started by
hand from `main` with `publish: true`, publishes it with provenance through npm's
trusted publisher. npm lets a trusted publisher be set only on a package that
exists, so an owner of the npm organization publishes the first version by hand.
A change to this package or to the shared core raises the version and adds a
`CHANGELOG.md` entry (`scripts/ci/check-pi-elitea-release.mjs apps/elitea-cli`).

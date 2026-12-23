# elitea-client-core

The TypeScript core that Elitea's coding clients share: native sign-in, a token
store that two processes can share, the API client, the project resolver and the
run event stream. It imports nothing from a host (Pi, an editor, a terminal) and
has no runtime dependency; it uses `node:` modules and `fetch`.

Consumers today: the Pi extension (`extensions/pi-elitea`) and the `elitea`
command line (`apps/elitea-cli`). Not shared with `libs/ts/client-core`, which is for the web,
desktop and mobile apps and runs in a browser or React Native.

## What is in it

| Module | What it does |
| --- | --- |
| `client-profile` | Who the client is: client id, version, and the words its messages use. Set once at start-up with `configureClient`. |
| `discovery`, `pkce`, `loopback`, `auth` | Discovery document, PKCE, the RFC 8252 loopback callback, code exchange, refresh, revoke, and typed `TokenError`s (`sessionLost` tells a dead session from a bad moment). |
| `token-store`, `session` | `TokenStore` interface, `FileTokenStore`, `HostTokenStore`, and `TokenSession`, which hands out a fresh access token. |
| `api` | `ApiClient` (timeouts, GET retries, typed `ApiError`, Retry-After). |
| `projects`, `binding` | The project resolver and the `.elitea/project.json` binding file. |
| `events`, `frames`, `turn`, `ask`, `transcript`, `pause` | Server-sent events with a cursor, folding frames into an answer, following a turn with resume, asking an agent. |

`index.ts` re-exports the public pieces.

## Use it

```ts
import { ApiClient, FileTokenStore, TokenSession, configureClient } from "elitea-client-core";

configureClient({ clientId: "elitea-cli", version: "1.0.0", productName: "elitea", signInCommand: "elitea login", updateHint: "npm update -g elitea" });

const origin = "https://elitea.example.com";
const session = new TokenSession({ store: new FileTokenStore(`${process.env.HOME}/.config/elitea/session.json`), origin });
const api = new ApiClient(origin, () => session.accessToken());   // null means signed out
```

A sign-in runs `fetchDiscovery`, `generatePkce`, `startLoopbackCallback`, then `exchangeCode`, and
stores the result with `session.signedIn(credentials)`. `session.accessToken()` returns the token while it is
good and refreshes it when it is not.

## The token store

Refresh tokens rotate: the server accepts each one once, and a second use is taken as theft and ends the
device's whole sign-in. Two terminals that both see an expired token must not both refresh. So:

- `TokenStore` is `read`, `write`, `clear` and `withLock`. `TokenSession.accessToken()` refreshes inside
  `withLock`, and reads the session again once it holds the lock: a process that waited uses the token the
  other one stored and spends nothing.
- `FileTokenStore(path)`: one JSON file, created `0600` (its new directory `0700`), replaced by writing a
  temporary file beside it and renaming, so a reader never sees half a file. A file that others can read is
  tightened on read. The lock is `<path>.lock`, made with exclusive create, holding the owner's process id.
  A lock whose owner process is gone (a crash) is broken. A lock whose owner is alive on this host is **never**
  broken while the owner keeps touching the file (it does, every quarter of the 2 min stale time), however old
  the lock is; a waiter gives up after 30 s with `TokenStoreError` `locked`. A lock that nobody touches for the
  stale time is broken even when its process id is alive, because the id may belong to another program by now.
  A lock written by another host (a shared home directory) cannot be checked for a live owner, so only its age
  counts. A refresh that succeeded but could not be saved stays in the process, so the spent refresh token is
  not presented again. Breaking is
  serialised by a second exclusive file, so two waiters cannot both break the lock and both take it.
- `HostTokenStore({read, write, clear, lock?})`: the host owns the credential and the core reads and writes it
  through the host's callbacks. Pi uses this shape: Pi keeps its own credential file and refreshes through its own
  provider callback, so the Pi extension adds no second store and calls `refreshToken` directly.
- A keychain store is another implementation of the interface (the lock can be the keychain's own, or a file
  lock). None ships here, to keep the core free of native dependencies.

The session is bound to its deployment: the stored record names the origin, and a different origin reads as
signed out. `ApiClient` sends a request to the origin it was made for, and never follows a redirect to another
one with the token (the token, refresh and revoke requests refuse any redirect). A token is never put in an error, a message or a log line.

## Development

```bash
npm ci
npm run check   # tsc --noEmit, then tsx --test
```

The tests include real processes (`tests/token-store-processes.test.ts`): two processes refreshing one expired
session against a server that accepts each refresh token once, a holder killed while it holds the lock, a live
holder that must not be robbed, and four processes taking the lock in turn.

### How it reaches the Pi package

`pi-elitea-ng` is published from `extensions/pi-elitea`, and Pi loads the TypeScript in the installed package, so
the tarball has to hold the core. `extensions/pi-elitea/scripts/sync-core.mjs` copies `src/` here into
`extensions/pi-elitea/src/core/` (ignored by git) before the extension's tests, typecheck and every pack and
publish. `scripts/check-packed.mjs` fails when a file reached from the entry point is not in the tarball, and
`scripts/check-installed.mjs` installs the tarball into an empty directory and loads it in Pi's `ModelRuntime`.
A change here changes the package, so `scripts/ci/check-pi-elitea-release.mjs` asks for a version bump.
No new package name or registry setup is needed. A separate published package would be cleaner once there are
two published consumers; it needs a name on both registries and a trusted-publisher setup first.

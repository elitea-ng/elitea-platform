# elitea-desktop

The Elitea desktop client (ADR-0029, decision 9; sign-in per ADR-0025): a Tauri 2
host around the `desktop` build mode of `apps/elitea-web`. This is the client
shell. The local agent runtime, local tools and sandbox come in later phases.

```
apps/elitea-web  --vite build --mode desktop-->  apps/elitea-web/dist-desktop
                                                        |  bundled as assets
apps/elitea-desktop/src-tauri (Rust host) <--IPC--> the bundled webview
        |   credentials.json (refresh token)|
        |   loopback sign-in listener       +-- one pooled HTTPS client --> your deployment
        +-- system browser (RFC 8252)
```

## What the host does

- **Connect**: you enter a deployment address; the host fetches
  `/.well-known/elitea-client`, shows the brand display name, and refuses
  `http://` except for `localhost` / `127.0.0.1` / `[::1]`. Every URL in the
  discovery document must be on the address you typed.
- **Sign in**: authorization code + PKCE S256 in the **system browser**, with a
  one-shot loopback redirect `http://127.0.0.1:<ephemeral port>/callback`. The
  `state` and the RFC 9207 `iss` are checked before the code is exchanged.
- **Tokens**: the refresh token lives in one owner-only file only,
  `credentials.json` in the app config directory (see "Security model"),
  read once per launch and then kept in memory. The webview is handed a 15-minute access token over IPC
  and holds it in memory; it never reaches web storage. Refresh rotates the
  token; a lost response is retried with the old token (the server re-delivers
  within its grace window). `device_revoked` wipes local state. Sign-out
  forgets the local session at once and queues the server revoke in a second
  slot of the same file (`pending-revoke`) before any network call; the revoke
  is sent in the background (falling back to the revocation endpoint stored
  with the token when discovery is unreachable) and leaves the queue once the
  server confirms it, otherwise it is retried at the next launch. No lock is
  held across the network, so nothing waits on a slow deployment.
- **Client policy**: stored verbatim (`client-policy.json` in the app config
  directory) from every token response. Enforcing `local_work` comes with the
  local runtime.
- Every request carries `X-Client-Version` (the deployment's 426 gate).

## Native features

macOS first; Linux and Windows build and degrade as noted.

- **Local work on Windows (#1828)**: the local tools run on Windows through
  `elitea_local_tools::sys` (Job Objects for process trees, ConPTY for
  terminals, no owner or mode-bit checks). There is no OS sandbox yet: a
  command that must be confined is refused (`sandbox_unavailable`); only
  `full-access` with the network on runs. Toasts use the AUMID that the MSI
  shortcut sets (the brand's desktop identifier), or `<PackageFamilyName>!App`
  under MSIX (`src/aumid.rs`).

- **Window chrome (macOS)**: no title bar of its own (`TitleBarStyle::Overlay`,
  hidden title); the traffic lights sit inside the sidebar's top area
  (`trafficLightPosition` 18, 22). The window is transparent over the
  system sidebar material (`NSVisualEffectMaterial::Sidebar`, following the
  window's active state): Tauri's own `effects` API, which applies it with
  the `window-vibrancy` crate, so no direct dependency. The web shell asks
  `app_platform` and then draws a `data-tauri-drag-region` and leaves
  `traffic_light_inset_px` free on the left; content painted opaque simply
  hides the material. **Trade-off**: a transparent WKWebView needs the
  private `drawsBackground` key. Tauri 2.12.1 always enables it (the old
  `macos-private-api` feature / `macOSPrivateApi` flag is a no-op now), so
  nothing is configured for it, but it keeps the app off the Mac App Store
  (Developer ID distribution is unaffected). Linux and Windows keep normal
  decorations and an opaque window.
- **Window state**: size, position, maximized and full screen persist
  (`tauri-plugin-window-state`, Rust-side, no webview permission); the
  minimum size is 900 × 600. On macOS closing the window (⌘W, the red
  button) hides it; the dock icon brings it back and ⌘Q quits, so a
  running turn keeps going and keeps notifying. While a turn runs,
  closing the window hides it on Windows (the tray icon brings it back) and
  minimizes it on Linux (many Linux desktops show no tray icon). Quitting while a turn runs asks first, and the computer does not
  idle-sleep while a turn runs (IPC.md, "Keep awake, close and quit").
- **Menu bar and shortcuts** (`src/menu.rs`): App (About, Settings… ⌘,,
  Services, Hide, Quit), File (New Thread ⌘N, Open Folder… ⌘O, Close Window
  ⌘W), Edit (the OS's own undo/redo/cut/copy/paste/select all, so they keep
  working in every text field), View (Command Palette ⌘K, Toggle Sidebar
  ⌘\\, Toggle Inspector ⌘⌥\\, Back ⌘[, Forward ⌘], Reload ⌘R in debug
  builds only, Actual Size ⌘0, Zoom In ⌘=, Zoom Out ⌘-, Full Screen), Window,
  Help (Elitea Help opens `<deployment>/docs/` when connected). On Linux and
  Windows Settings and Quit are in File and About in Help; shortcuts use
  Ctrl. UI actions arrive as `app://command` (IPC.md). The Thread menu
  (Send to Cloud… ⇧⌘U, Open in Chat, Plan Mode ⇧⌘P, Choose Agent… ⌘L) and
  the Folder menu (Index Settings…, Handoff Settings…) act on the thread on
  screen.
- **Menu-bar item and Dock progress** (`src/activity.rs`): a template icon
  whose title says `◐ 0:42` while a turn runs and `⚠ 1` while an approval
  waits; its menu lists them (click: show the folder). The Dock bar follows
  a send to the cloud, else an index build. **Context menus**
  (`src/context_menu.rs`): the page asks `context_menu_show` and the OS
  draws the menu.
- **Opening folders**: Open Folder… runs the native picker host-side;
  a folder dropped on the window, or on the dock icon / opened with Elitea
  from Finder (`Info.plist` declares folders as an *Alternate* document
  type, so Elitea never becomes the default for folders), is opened through
  the same `WorkspaceStore::add` as `workspace_open`, then the UI gets
  `workspace_opened`. Dropped files (not folders) are handed to the UI as
  `files_dropped` with their absolute paths; the host does nothing else
  with them. A drop on the window is handled natively, so the webview gets
  no HTML5 file drop events.
- **Notifications and dock badge** (`src/attention.rs`): while the window is
  not focused (or hidden), an `approval_request` posts "Approval needed —
  <workspace>" naming only the tool, and a turn's `done` posts "Turn
  finished / failed / stopped — <workspace>". Never a command line, a path,
  file contents or a secret. The dock badge (macOS; Linux where the desktop
  supports it; Windows has none) counts approvals still open across
  workspaces, cleared as they are answered or their turn ends. Permission
  is asked lazily on the first notification. Clicking a notification only
  activates the app: `tauri-plugin-notification` has no click callback on
  desktop, so `focus_turn` is reserved in the contract but not sent yet.
  In a dev build macOS shows the notifications as Terminal's.
- **Reveal / open** (`reveal_path`, `open_path`): a workspace-relative path,
  resolved through the same confined view as the agent's tools (no `..`
  escape, no symlink, `path_deny` refused). `open_path` also refuses
  anything the OS would run rather than show (app bundles, scripts,
  installers, executables); reveal it instead.

## Logs

One log file per install, for support (`src-tauri/src/logging.rs`,
`tauri-plugin-log`):

| OS | File |
| --- | --- |
| macOS | `~/Library/Logs/ai.elitea.desktop/elitea.log` |
| Windows | `%LOCALAPPDATA%\ai.elitea.desktop\logs\elitea.log` |
| Linux | `~/.local/share/ai.elitea.desktop/logs/elitea.log` |

The same lines go to stdout (visible when the binary is run from a
terminal). Level: info in release builds, debug in debug builds; HTTP/TLS
internals (`hyper`, `reqwest`, `rustls`, …) only from warn. The file is
rotated at 5 MiB, keeping one previous file.

What is in it: the host's own messages, and from the UI (through
`plugin:log|log`, the webview's only log permission — it can write, never
read) `console.error`/`console.warn`, uncaught errors and unhandled
rejections, and at debug every route transition (path, router status,
matched routes) and every failed or slow (> 2 s) request to the deployment
(method, path, status, time). Never request bodies or headers. Every message
is scrubbed twice — in the webview (`shared/desktop/diagnostics.ts`) and in
the host's formatter: bearer tokens, `Authorization` values,
`access_token`/`refresh_token`/`code`/`password`-style parameters and the
query string of any URL are replaced with `[redacted]`.

To collect: quit Elitea, zip the folder above, attach it to the report.

### Crash reports

A panic of the host writes a local crash dump (ADR-0058 E9.4a,
`src-tauri/src/telemetry.rs`) into `crash-dumps/` under the app data folder
(beside the thread history): one JSON report per crash, scrubbed by the same
rules as the web reporter (no home-directory path, no URL query, no token),
at most 64 KiB, mode `0600`, the newest five kept. The dumps stay on the
device.

They leave it only when the client telemetry level allows: the
`client_telemetry` entry of the desktop policy (`forbidden` is always off,
`default_off` is off until the person turns it on, `default_on` is on at the
policy's level until they turn it off, `required` is on) with the person's
choice (`telemetry_level` in `settings.json`, capped at the policy's level).
On a Mac, a configuration profile's enforced `telemetry_level` (`off`,
`errors` or `errors_and_performance`) beats the person's choice and locks it
(`src-tauri/src/managed.rs`); `forbidden` and `required` still win over it.
Only an enforced value counts (not one written with `defaults write`), another
value is ignored, and the host reads it on every call and never stores it;
the webview reporter asks again whenever the window regains focus.
`HostState.managedTelemetryLevel` carries it to the webview, and Settings ›
Privacy shows the level read only with "Managed by your organization".
Windows and Linux read no managed key yet (#1828).
At level `errors`, the next start sends each unsent dump once to
`POST /api/v2/telemetry/client` with the device session and marks it sent.

The webview's own errors are sent by the web reporter under the same desktop
policy; the host keeps only the latest one and never sends it again on its own.

The person chooses the level in **Settings › Privacy** (ADR-0058 E9.6:
`telemetry_set_level`); the control is hidden, with the reason, when the
policy or the configuration profile decides. After the first sign-in the app
shows a one-time notice: reports are off until the person turns them on.

**Send report** (E9.4b): when the host holds an unsent crash dump, the error
screens and **Settings › Troubleshoot** show **Send report** (the webview's
own errors are not offered: the web reporter sends them). Its dialog shows the
exact scrubbed text (`telemetry_dump_preview` builds it once and holds it) and
where it goes; **Send** posts those same bytes once (`telemetry_send_dump`), at
any level unless the policy is `forbidden` or not stored yet, and marks the
dump sent, so it is not offered or uploaded again. A send that fails can be
tried again from the same dialog.

## ACP agent mode (editors)

`elitea-desktop --acp` runs the local agent as an
[Agent Client Protocol](https://agentclientprotocol.com) v1 agent on stdio
(`src-tauri/src/acp/`), so an editor such as Zed drives it: the editor shows
the conversation, the tool calls and the permission prompts; the turn runs
exactly as a workspace turn in the app (same tools, sandbox, deny list,
approval rules, checkpoints and commit, `executed_by: desktop`). No window
opens. Zed's `settings.json`:

```json
{
  "agent_servers": {
    "Elitea": {
      "command": "/Applications/Elitea.app/Contents/MacOS/elitea-desktop",
      "args": ["--acp"],
      "env": { "ELITEA_PROJECT_ID": "<project GUID>", "ELITEA_AGENT_ID": "<agent GUID>" }
    }
  }
}
```

- **Sign-in and policy**: it starts only when the app is signed in
  (`credentials.json`, re-read at every use because the app may rotate the
  token meanwhile) and the cached policy allows local work; otherwise it
  exits with the reason on stderr. It never signs in itself.
- **Which agent**: the folder's project binding from the app, else
  `ELITEA_PROJECT_ID` (the folder is then bound to it); the agent from
  `ELITEA_AGENT_ID`, at `ELITEA_AGENT_VERSION_ID` or its default version.
  The three values are GUIDs; an old number is refused with the variable's name.
  Nothing is read from the opened folder as configuration.
- **Sessions**: `session/new` opens the editor's folder as a workspace and
  creates a Local work conversation (the folder's name only, never its
  path); the session id is the conversation UUID, which `session/load`
  reopens (replaying the turns this computer ran in it). One prompt at a
  time per session (`busy`).
- **Permissions**: only what the approval rules *ask* becomes a
  `session/request_permission` (`allow_once`, `allow_always` only where the
  answer would be remembered, `reject_once`); policy, plan-mode and rule
  denials are final and never shown as a choice. An answer naming an option
  that was not offered is a rejection.
- **Modes**: `default` and `plan` (read-only tools, then a plan to accept),
  applied from the next prompt.
- **Not used**: the editor's `fs/*` and `terminal/*` (files and commands
  stay under the workspace and the sandbox), MCP servers the editor passes
  (never started), additional directories, audio prompts.
- **Bounds**: a message is one line of at most 24 MiB; a prompt at most 256
  blocks, 1 MiB of text and five images.
- **Logs**: `elitea-acp.log` next to the app's log (stdout is the
  protocol); same format, level and scrubbing.

## Registering the client

The deployment must list this client in its `native_clients` configuration:
client id, display name and the loopback redirect URI
`http://127.0.0.1/callback`, registered without a port (any port is accepted
at sign-in, RFC 8252 §7.3). The path must match exactly: `http://127.0.0.1/`
is refused with "the app's return address is not registered". The default client id is `desktop`. To use another one, in order of
precedence: the `ELITEA_DESKTOP_CLIENT_ID` environment variable at run time,
`client_id` in `settings.json` in the app config directory, or
`ELITEA_DESKTOP_CLIENT_ID` at build time.

## Security model

- **The stored sign-in is a file, not the OS keychain** — the same model as
  `~/.aws/credentials` or the Claude desktop app. `credentials.json` sits in
  the app config directory: `~/Library/Application Support/ai.elitea.desktop/`
  (macOS), `$XDG_CONFIG_HOME/ai.elitea.desktop/` (Linux),
  `%APPDATA%\ai.elitea.desktop\` (Windows). On Unix the directory is `0700`
  and the file is created `0600` from the start, written to a temp file in the
  same directory, fsynced and renamed into place (no partially written or
  briefly world-readable file). A file of yours that group or others can only
  read (a backup restore that lost the mode) is narrowed to `0600` with a
  warning. A file that is a symlink, not a regular file, owned by another
  user, or group/world-writable is never read, followed or written over
  (logged); sign-in then says to open **Help › Run Diagnostics…**, whose
  repair moves that entry aside (into `credentials.json.broken-<time>-<random>/`,
  never a symlink's target) so you can sign in again. Sign-out and wipe delete it once no pending
  revoke is left. The trade-off, honestly: it is protected by file
  permissions and disk encryption (FileVault, BitLocker, LUKS), not by
  per-application keychain ACLs, so any process running as you can read it —
  as it can read your AWS or SSH credentials. In exchange an unsigned or
  ad-hoc-signed build (every dev build) no longer asks for the login password
  on every keychain read. The keychain item older builds wrote is never read
  (reading it is what prompted); see "Upgrading from a keychain build".

- **The assembler key lives beside the session** (ADR-0058,
  `src-tauri/src/assembler_key.rs`). A signed release build makes one
  Ed25519 key per device on the first sign-in and keeps its seed in the
  `assembler-key` slot of the same owner-only `credentials.json` (the
  `0700` directory, the `0600` file, the atomic replace and the cross-process
  lock above; never the OS keychain, for the same reason as the session). It
  registers the public half with the deployment
  (`PUT /api/v2/auth/native/devices/{device_id}/assembler_key`, with a proof
  that it holds the key), registers it again when the session names another
  device, and deletes it on sign-out, on wipe and when the session ends (a
  revoked device). Each local-turn model request then carries
  `X-Elitea-Part-Kinds` (the kind of every message: `user_turn` for the
  person's own message, `tool_result`, `envelope`, which includes a message
  another participant of a shared conversation wrote, named
  `participant_message`; vector:
  `conformance/nativeclient/participant-history.json`) and `X-Elitea-Assembler-Signature`, an Ed25519
  signature over the device id, the execution id, the SHA-256 of the exact
  body bytes sent and the part kinds (vector:
  `conformance/nativeclient/assembler-signature.json`). Nothing reads the
  key back: no host command, event, log line or serialised struct carries
  it, and the buffers that held its seed are zeroed. Only a release build
  marked signed at build time (`ELITEA_DESKTOP_SIGNED_RELEASE=1`, set by the
  packaging workflow for a build signed with a stable identity) has a key:
  an unsigned build attests nothing. Such a build has no key and sends
  unsigned requests, which the gateway treats as caller text. The file's
  permissions are the protection, as for the refresh token: any process
  running as you can read it. The key proves which binary built a request,
  not who wrote its parts: you still control the local tools and files. The
  app and its ACP agent mode read the record again under the file's lock
  before a key is made or registered, so they share one key; only
  registration, sign-out and wipe touch the file (off the async runtime),
  and signing reads memory. A file that cannot be read or written is tried
  again after ten minutes, never on every request.

- **Local tools cannot read the app's own data or your credentials.** The
  config, data, log and cache directories the app resolves once at launch
  (wherever `XDG_*` or the platform puts them; one that cannot be resolved
  is logged), the default locations under the bundle identifier from
  `tauri.conf.json` (Application Support, Caches, Logs, WebKit,
  HTTPStorages, Preferences, saved window state; `~/.config`,
  `~/.local/share`, `~/.cache`) as a fallback, and your credentials
  (`~/.ssh`, cloud, git and browser credentials, the keychains) form one
  deny list per session. The OS sandbox of every command, the app's own
  git, the file tools (`read_file`, `list_tree`, `search_files`,
  `find_files`, `read_document`) and the local index all honour it, even for a workspace
  opened at your home folder: the stored sign-in, the history, other
  workspaces' checkpoints and indexes stay out of reach, while the
  session's temporary directory inside them stays usable. A command whose
  sandbox cannot hide them (Linux with only Landlock, a workspace too large
  for bubblewrap's walk, no sandbox) is asked every time, and its result
  says why. Indexes built before this list existed are rebuilt before they
  answer.

- The window loads **only bundled assets**. `on_navigation` refuses every other
  origin, so remote content never sits next to the IPC commands.
- IPC is an explicit allowlist: eight `host_*` commands plus the local-work
  commands (workspaces and the D0 local agent turn), granted by
  `capabilities/default.json` to the `main` window only (no remote origin is
  listed). No command returns the refresh token. The whole surface, with the
  `agent://event` stream, is in `src-tauri/IPC.md`.
- Local agent turns (`src-tauri/src/d0/`, the temporary D0 assembler) call
  the connected deployment only, with the native access token: the resolved
  definition, the local turn start/commit, the remote toolkit call and
  `/llm`. No toolkit secret reaches the device; an agent whose definition
  withholds secrets is refused locally.
- Images and media load from `self`, `data:` and `blob:` only (no remote
  `https:`). The deployment is chosen at run time, so a static CSP cannot name
  it; and the webview sends no cookies, so an `<img>` pointed straight at the
  deployment could not authenticate anyway: authenticated images (chat
  attachments, artifacts) are fetched with the bearer and shown as `blob:`
  URLs. The cost is that third-party images (an identity provider's avatar
  URL, an image link inside Markdown) do not render and fall back to
  initials / alt text. In exchange, model-written Markdown cannot use an image
  URL to send conversation data to another host.
- The opener hands only `https` and loopback `http` URLs to the system browser.
- The CSP allows scripts from `self` only. The webview reaches the deployment
  through the host's `http_fetch` command (`src-tauri/src/net.rs`, IPC.md
  "Network"): a Rust-side request, so no CORS change is needed on the
  deployment. It only reaches the connected deployment's origin (granted at
  launch for the stored one, and on every connect; origins accumulate per
  process, so one connected earlier stays reachable until the app restarts),
  never follows a redirect, drops the fetch spec's forbidden headers and keeps
  no cookies. The bearer token is still attached only to the current origin
  (checked in the webview's HTTP core and SSE client).
- **One HTTP client.** Every host call (discovery, the token endpoint, the D0
  platform and model calls) and every webview request share one pooled
  `reqwest` client (keep-alive, HTTP/2). It is built once, on a background
  thread at launch: building a client loads the TLS roots from the system
  trust settings (85–470 ms, serialised across the process), which the HTTP
  plugin used before did on every request, along with a new TCP + TLS
  connection. Deadlines are per request (10 s token/discovery, 90 s platform
  and model), never client-wide, so SSE streams stay open.
- **Launch.** When a session is stored, the host starts the launch's token
  refresh in its setup, while the window and the page load; the page's first
  token request joins it, and the refresh token still rotates once.

### Diagnostics

**Help › Run Diagnostics…** (any screen, signed in or not) and **Settings ›
Troubleshoot** open the Doctor (`src-tauri/src/doctor.rs`). It checks the
stored sign-in (`credentials.json`: regular file, yours, `0600`, parses), the
settings, data and logs folders (`0700`, yours, writable), the thread history
(opens, `PRAGMA integrity_check`, schema version), `workspaces.json` (parses;
every folder still there), each workspace's local code index (owner-only,
`PRAGMA quick_check`, schema version; rebuilt from the folder when damaged, once
confirmed), the deployment (reachable, discovery valid), the
session (a refresh works), the client policy's `local_work.allowed` (and how
an administrator turns it on) and the sign-outs still waiting to reach the
server. Each problem it can repair has a **Fix** button: restrict a file to
`0600` / a folder to `0700` when it is yours, move a damaged, foreign or
symlinked file aside into a new folder `<name>.broken-<YYYYmmdd-HHMMSS-mmm>-<random>/`
beside it, under its own name (the entry itself, never a link's target; an
earlier copy is never overwritten) so the app starts afresh — the thread
history goes with its `-wal` and `-shm` into one such folder after its writer
stopped and its connections closed, and a new history starts at once —, drop vanished folders from the
workspace list, retry the waiting sign-outs. Nothing is repaired without
the click; every repair is logged (paths and modes, never contents). At
launch the app runs the file checks and, when one fails, shows a small
"Something needs attention — Run Diagnostics" notice instead of failing
silently.

### Upgrading from a keychain build

Builds before the credentials file kept the device session in the OS keychain
(service `ai.elitea.desktop`, account `device-session`). The app does not read
or migrate that item, by design: any keychain access is what asked for the
login password on every launch of a re-signed build. After upgrading:

1. **Sign in again.** The new build starts signed out.
2. **Revoke the old device session** (optional, recommended): on the web, open
   **Settings › Devices** (`/settings/devices`) and revoke the older entry for
   this computer (`DELETE /auth/native/devices/{id}`); an admin can do the same
   from **Users › Devices**. Left alone, its refresh token stops working once
   it has been idle for the server's refresh idle TTL
   (`ELITEA_NATIVE_REFRESH_IDLE_TTL`, default 30 days, `720h`), or earlier when
   `ELITEA_NATIVE_SESSION_MAX_LIFETIME` is set.
3. Delete the stale `ai.elitea.desktop` item in Keychain Access if you like.

## Develop

```sh
npm ci                      # the Tauri CLI
npm --prefix ../elitea-web ci   # also the tsc the browser driver's build.rs runs
npm run dev                 # vite dev server + the host
npm run build:debug         # a debug .app bundle
```

Rust checks (`rust-toolchain.toml` pins the toolchain). A build that compiles the browser
driver (every host build on macOS, and `--workspace` anywhere) needs
`apps/elitea-web/node_modules` or `ELITEA_TSC`: the driver's `build.rs` compiles its page
script from `browser-driver-macos/js/driver.ts`.

```sh
cd src-tauri
cargo fmt --check && cargo clippy --locked --all-targets -- -D warnings && cargo test --locked
```

`tauri build` runs `npm run build:desktop` in `apps/elitea-web` first.

### Brand

The product name, identifier, icons, tray image, publisher and copyright come from the
brand manifest (ADR-0052; docs: Development → Brands). `npm run brand` writes
`src-tauri/tauri.brand.json` for the brand `ELITEA_BRAND` selects (unset: brand/elitea),
and `dev`, `build` and `build:debug` pass it with `--config`. `tauri.conf.json` holds
brand/sample's neutral values. For cargo alone, export the overlay first:

```sh
npm run brand && export TAURI_CONFIG="$(cat src-tauri/tauri.brand.json)"
```

The icons are the brand folder's (`brand/<id>/assets/desktop/`, `macos/icon.icns`,
`windows/icon.ico`), and `brand-check` validates their sizes. ELITEA's are the Elitea AI
LE-03 mark (brand guide v3) from the approved LE-03 icon pack, **colored-dark** variant
(the mark on Ink `#0B0B18`), never re-drawn here. In `brand/elitea/assets/`:

| File | Source in the pack (`colored-dark/`) |
|---|---|
| `desktop/32x32.png`, `desktop/128x128.png`, `desktop/128x128@2x.png` (256), `desktop/icon.png` (512) | `macos/…-macos-{32,128,256,512}.png` (squircle masters, alpha) |
| `macos/icon.icns` | `iconutil -c icns` over an `.iconset` of `macos/` 16…1024 (`icon_16x16` 16, `@2x` 32, `icon_32x32` 32, `@2x` 64, `icon_128x128` 128, `@2x` 256, `icon_256x256` 256, `@2x` 512, `icon_512x512` 512, `@2x` 1024) |
| `windows/icon.ico` | `windows/elitea-colored-dark.ico` (256…16) as is |
| `desktop/tray-template.png` | not from the pack: `libs/ts/client-core/src/brand/logo-mark.svg` with every fill set to `#000000`, rendered by Inkscape at 38 px and centred on a transparent 44 px canvas (a macOS template image: black + alpha, no tile) |

## Document sidecar

`read_document` extracts PDF, Office, OpenDocument, RTF, EPUB and e-mail text
with xberg, which the host must not link (it turns on `serde_json/preserve_order`,
ADR-0029 decision 2; `desktop_host_does_not_link_xberg` and the
`cargo tree -e normal,features` step in `ci-desktop.yml` hold the line). The extractor is
`doc-extract-sidecar/`, a binary with a lockfile of its own, run once per
document under the session's sandbox (read-only, no network) by
`elitea-local-tools`' `SidecarExtractor`. The release job builds it and Tauri
bundles it as an `externalBin` (`src-tauri/tauri.sidecar.conf.json`, passed with
`--config` so a plain `cargo build`/`cargo test` of the host needs no binary);
it is signed and notarised with the app. `src/documents.rs` finds it beside the
executable; a build without it reads text files only.

## Release signing and packaging

`.github/workflows/desktop-package.yml` (ADR-0052 W2b) builds the app for every
release and for device management:

- **macOS:** an **Apple silicon** (arm64) app, signed with the
  brand owner's Developer ID and the hardened runtime, notarised and stapled.
  Intel Macs are not supported: the package's distribution names `arm64` as its
  only host architecture, so the installer refuses an Intel Mac. A pull request
  that changes the app runs an unsigned debug dry run of the package; the
  nightly pre-release and every release run the signed release build.
  It ships in a `.pkg` (`scripts/macos-pkg.sh`) that installs into
  `/Applications` with no UI, signed with the Developer ID Installer identity,
  notarised and stapled. The direct download is a styled `.dmg`
  (`scripts/macos-dmg.sh`): one fixed window with the brand's background, the
  app on the left, an Applications alias on the right and an arrow between, the
  volume named `<Brand> <version>` with the brand's icon
  (`scripts/dmg-settings.mjs` reads them from the brand; the layout is
  `scripts/brand/dmg.mjs` `DMG_LAYOUT`). Finder lays the window out by
  AppleScript, retried up to three times; `scripts/ds-store.mjs` then turns every
  window bar off (toolbar, status bar, tab bar, path bar, sidebar), which
  AppleScript cannot all reach, and `scripts/dmg-verify.mjs` reads
  the `.DS_Store` back (background alias, window and its bars, both icon positions) before
  the image is sealed, and again on the finished image. The `.dmg` is codesigned
  with the Developer ID Application identity, notarised and stapled. The
  workflow verifies all three with `codesign`, `spctl -a` (`--type install` for
  the package, `-t open --context context:primary-signature` for the disk
  image), `pkgutil --check-signature` and `stapler validate`. Tauri's own DMG
  bundler is not used: it cannot put the version in the volume name or set the
  icon size, skips the styling when `CI=true`, and does not notarise the image.
- **Windows:** an x64 MSI (Tauri's WiX bundle) and an MSIX (`makeappx`). They are
  unsigned until a Windows signer's secrets are set; then the same job signs and
  verifies them. An unsigned MSIX's `Publisher` carries the unsigned-publisher OID
  (`scripts/windows-package.mjs` `msixPublisher`), so it installs with Developer
  Mode on through `Add-AppxPackage -AllowUnsigned` (a recent Windows 11). A pull request that changes the
  app builds both in full, unsigned.
- **Linux (#3034):** an x86_64 AppImage and a `.deb`, from one `tauri build
  --bundles appimage,deb` (`.github/actions/desktop-linux-package`), on the
  self-hosted pool, whose image has the Tauri build libraries and xvfb. No FUSE
  there: linuxdeploy runs with `APPIMAGE_EXTRACT_AND_RUN=1`. appimagetool needs
  `file(1)`, which the pool image lacks: the action unpacks Ubuntu noble's
  `file` and `libmagic` packages, pinned by SHA-256, when the runner has none. The action then runs
  the AppImage: `--version` must print the stamped version, and the app must
  still be up after 30 s under `xvfb-run`; it checks the AppImage's `.desktop`
  entry and the `.deb`'s `Depends` (WebKitGTK) and `Recommends` (bubblewrap,
  the sandbox). No code signature, and so no `-unsigned` in the names: a
  download is checked against `SHA256SUMS`. Built on Ubuntu 24.04, so the
  AppImage needs glibc 2.39 or later. Not arm64 (the pool is amd64 only). A pull
  request that changes the app builds both in full and keeps them as the
  `desktop-linux` artifact for 7 days.

`scripts/desktop-package.mjs` decides, for each platform, whether the workflow signs:

- **Every secret of the platform is set:** it signs.
- **None is set:** it builds unsigned, with a notice. This keeps forks and pull requests green.
- **Only some are set:** the job fails.

A pull request never signs. Every release (`publish.yml`'s `desktop` job) runs
the workflow with `require_signed_macos: true` and `require_signed_windows: false`:
macOS must be signed and notarised, Windows is signed only once a signer exists.
A half-configured signer fails on either platform.

**Attached to every release** (owner decision 2026-11-22, amending ADR-0052
decision 10). The stable release and the nightly pre-release carry, named
`<Brand>-<version>-<os>-<arch>[-unsigned].<ext>` (`scripts/desktop-package.mjs`
`assetName`):

| Asset | What it is |
| --- | --- |
| `Elitea-<version>-macos-arm64.dmg` | the styled disk image people download: open it, drag the app to Applications. Signed (Developer ID Application), notarised and stapled |
| `Elitea-<version>-macos-arm64.pkg` | the signed, notarised installer package (device management) |
| `Elitea-<version>-windows-x64-unsigned.msi` | the MSI (SmartScreen warns: **More info** › **Run anyway**) |
| `Elitea-<version>-windows-x64-unsigned.msix` | the MSIX (testing only: a recent Windows 11, Developer Mode and `Add-AppxPackage -AllowUnsigned`) |
| `Elitea-<version>-linux-x86_64.AppImage` | the Linux download: `chmod +x`, run (`--appimage-extract-and-run` without FUSE) |
| `Elitea-<version>-linux-x86_64.deb` | the Debian and Ubuntu package (`sudo apt install ./<file>`; recommends `bubblewrap`) |
| `SHA256SUMS` | the SHA-256 of each file above |

`publish.yml`'s `desktop-assets` job attaches them with `gh release upload --clobber`
and adds a **Desktop downloads** section to the release notes. It runs when the
`desktop` job failed too, so a broken Windows build still leaves the signed macOS
packages on the release, and the `desktop` job stays red. A failure never deletes
the release (rollback does not wait on either job).

To get a package without a release, run **Desktop — package for device
management** by hand (workflow_dispatch) with `keep_artifacts`. It is then kept
as a workflow artifact for 7 days; the macOS package must be signed.

The version is stamped at build time, so neither file is bumped by hand:
- Cargo.toml gets the full release version, which `X-Client-Version` sends;
- tauri.conf.json gets the numeric `X.Y.Z`;
- CFBundleVersion is the run number.

**Keep the bundle id and the team stable.** macOS keys the privacy grants
computer use needs (Accessibility, Screen Recording, Input Monitoring;
ADR-0047) to the bundle id `ai.elitea.desktop` (`tauri.conf.json`
`identifier`) and the signing team. Changing either resets them: every
person must grant them again in Settings › Computer use.

Repository secrets (Settings › Secrets and variables › Actions), read by these
fixed names:

| Secret | What it holds | How to get it |
| --- | --- | --- |
| `APPLE_CERTIFICATE` | base64 of a `.p12` holding the **Developer ID Application** and **Developer ID Installer** identities and their private keys | Keychain Access › select both identities › export as `.p12`, then `base64 -i cert.p12 \| pbcopy` |
| `APPLE_CERTIFICATE_PASSWORD` | the password chosen for that `.p12` export | |
| `APPLE_SIGNING_IDENTITY` | the app identity's full name, `Developer ID Application: <Name> (<TEAMID>)` | `security find-identity -v -p codesigning` |
| `APPLE_INSTALLER_SIGNING_IDENTITY` | the package identity's full name, `Developer ID Installer: <Name> (<TEAMID>)` | `security find-identity -v` |
| `APPLE_API_KEY` | the App Store Connect API **Key ID** (10 characters) | App Store Connect › Users and Access › Integrations › Team Keys (role Developer or higher) |
| `APPLE_API_ISSUER` | the **Issuer ID** (UUID) shown above that key list | same page |
| `APPLE_API_PRIVATE_KEY` | base64 of the downloaded `AuthKey_<KEYID>.p8` | `base64 -i AuthKey_<KEYID>.p8 \| pbcopy` (it can be downloaded once) |

Windows (none is set yet, so the packages ship unsigned). Set **one** of the two
sets, in full: the next release signs with no workflow change.
`WINDOWS_PUBLISHER` is the certificate's subject (`CN=…, O=…, C=…`), and the
MSIX `Publisher` must equal it.

| Signer | Secrets |
| --- | --- |
| Azure Artifact Signing (Trusted Signing) | `WINDOWS_PUBLISHER`, `AZURE_CLIENT_ID`, `AZURE_CLIENT_SECRET`, `AZURE_TENANT_ID`, `AZURE_SIGNING_ENDPOINT`, `AZURE_SIGNING_ACCOUNT`, `AZURE_SIGNING_PROFILE` |
| Code-signing certificate | `WINDOWS_PUBLISHER`, `WINDOWS_CERTIFICATE` (base64 `.pfx`), `WINDOWS_CERTIFICATE_PASSWORD` |

`TAURI_SIGNING_PRIVATE_KEY` / `TAURI_SIGNING_PRIVATE_KEY_PASSWORD` sign updater
artifacts; the updater is not enabled, so the job does not read them.

Unsigned local builds work without any of them. Telemetry is off; there is none.

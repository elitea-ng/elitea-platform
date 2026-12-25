# Desktop host IPC

The contract between the bundled elitea-web desktop build and the Tauri
host (ADR-0029). Every command is listed in `build.rs` and allowed in
`capabilities/default.json` for the `main` webview only (by webview
label, so the browser pane's child webviews in the same window get
nothing; see **Browser pane**); no remote origin gets IPC. Nothing here ever returns a refresh token, a toolkit secret or an
MCP OAuth token.

Call commands with `invoke(name, args)`. **Argument keys are snake_case,
exactly as written below** (the local-work commands are declared with
`rename_all = "snake_case"`).

Errors: a failed connection / sign-in command (`host_*`) rejects with one
string, a message written for a person. A failed workspace or turn command
(everything from **Workspaces** on) rejects with an object

```ts
type IpcError = { code: string; message: string };
```

`code` is a stable machine code the UI branches on (`workspace_busy`,
`agent_version_mismatch`, `turn_expired`, `storage`, …; the refusal codes
are listed under `agent_turn_start`), `message` is written for a person.
The web client (`shared/desktop/workspaceIpc.ts`) turns it into a
`WorkspaceIpcError`.

## Connection and sign-in (`src/commands.rs`)

| Command | Arguments | Result |
| --- | --- | --- |
| `host_state` | — | `HostState` |
| `host_connect` | `url` | `DeploymentInfo` |
| `host_sign_in` | — | `HostState` |
| `host_sign_in_cancel` | — | `null` (the waiting `host_sign_in` rejects with "sign-in was cancelled or timed out") |
| `host_access_token` | — | `{token, expiresIn}` or `null` |
| `host_refresh` | — | `"refreshed" \| "ended" \| "unavailable" \| "upgrade_required"` |
| `host_sign_out` | — | `null`, at once: the session is forgotten locally, the revoke is queued (credentials file, `pending-revoke`) and sent in the background; one that does not get through is retried at the next launch |
| `host_wipe` | — | `null` |

The session lives in the credentials file only. A build that used the OS
keychain is not migrated (the host never touches the keychain): after an
upgrade `host_state` reports signed out, and the old device session is revoked
from the web's Settings › Devices or idles out (README, "Upgrading from a
keychain build").

## Network (`src/net.rs`)

The webview's `fetch` (`apps/elitea-web/src/shared/desktop/hostFetch.ts`).
Every request goes out on the host's one pooled HTTP client, the same one the
host's own calls use. It replaces `tauri-plugin-http`, which built a client
(and loaded the TLS roots) for every request.

| Command | Arguments | Result |
| --- | --- | --- |
| `http_fetch` | the request body as the **raw** IPC payload (a `Uint8Array`, sent as is), and the invoke header `x-elitea-fetch`: percent-encoded JSON `{id, method, url, headers: [name, value][]}` (at most 256 KiB) | `{status, statusText, headers: [name, value][], url, hasBody}`, the response head. The body stays with the host under `id` until it has been read to the end, cancelled, or left unread too long (below). |
| `http_read_body` | `{id}` | the next chunk as raw bytes (an `ArrayBuffer`); **zero bytes means the end**, and the id is then forgotten |
| `http_cancel` | `{id}` | `null`. Aborts a pending `http_fetch`, or ends a body or stream; a pending read rejects with `aborted`. An id the host has not seen yet is remembered for 30 s (at most 1024 ids), and an `http_fetch` with it is then refused with `aborted` before anything is sent: IPC calls can overtake each other. |

`id` is chosen by the page, so an abort can name a request before its head
arrives; an id still in flight is refused. The rules:

- only `http`/`https` URLs on an origin the host granted (the stored
  deployment at launch, then each `host_connect`), and no userinfo;
  otherwise `url_not_allowed`, and nothing is sent;
- redirects are never followed: a 3xx is returned as it is;
- the fetch spec's forbidden request headers (`Cookie`, `Host`, `Origin`,
  `Content-Length`, `Sec-*`, `Proxy-*`, …) are dropped; `Origin:
  tauri://localhost` is sent; there is no cookie jar;
- a HEAD request and a null-body status (1xx, 204, 205, 304) have
  `hasBody: false` and nothing to read; the host keeps nothing;
- a request body is at most **160 MiB**: the largest single-request
  upload the web app makes is an artifact (one multipart `POST`, whose
  deployment default is 150 MiB), plus the multipart envelope. The page
  refuses a larger body before buffering it where it can tell the size
  (a `Blob`, `File`, buffer, string or `FormData`), the host before
  sending anything (`body_too_large`). An abort while the page is still
  reading the body ends the call at once, and nothing reaches the host;
- the IPC's postMessage fallback (used only when its custom protocol is
  unavailable, e.g. blocked by a CSP) carries a binary body as one JSON
  number per byte, tens of bytes of memory per byte sent; there a body is
  at most **16 MiB**, else `body_too_large` with a message naming the
  fallback channel;
- at most **256 requests are open** at once, pending, streaming and unread
  alike. When the table is full, the longest-unread response that nobody
  has read for at least 5 s is dropped to make room; with none, the new
  request is refused with `too_many_requests` (nothing is sent). A
  response nobody reads for 60 s is dropped (a stream with a read waiting
  on it is not idle, so SSE is unaffected); a later read answers
  `unknown_request`. A head that does not arrive within **120 s** fails
  the request (`network`) and frees its slot; a body, once streaming, has
  no deadline. The page also cancels a body it can no longer read (its
  `Response` was garbage-collected) and a HEAD or null-body response at
  once;
- a page reload cancels everything the old page had in flight.

Errors reject with `{code, message}`: `aborted` (the page maps it to an
`AbortError`), `url_not_allowed`, `invalid_request`, `body_too_large`,
`too_many_requests`, `unknown_request`, `network` (mapped to a
`TypeError`, as `fetch` throws).

**Copies of an upload** (a 150 MiB body, on the custom-protocol IPC). The
counts are by reading each copy site, not by profiling; the IPC's own
copies inside WebKit and wry are outside this code and not counted.

| | before (frame) | now (raw payload + header) |
| --- | --- | --- |
| page: `Request.arrayBuffer()` | 150 MiB | 150 MiB |
| page: frame (metadata + body concatenated) | +150 MiB | — |
| host: the IPC's buffer (lent to the command for its whole life) | 150 MiB | 150 MiB |
| host: the command's own copy | +150 MiB (`Bytes::copy_from_slice`) | ≤ 320 KiB (64 KiB pieces, 4 queued + 1 in flight) |
| **peak held by this code** | **~600 MiB** | **~300 MiB** |

Tauri 2.12 lends the command the IPC buffer (`tauri::ipc::Request` borrows
it) and has no way to take it, so the host streams from the borrowed buffer
instead of copying it whole; a body up to 256 KiB is copied, as before.

## Workspaces (`src/local_commands.rs`, `src/workspaces.rs`)

```ts
type Workspace = {
  id: string;               // 32 hex characters
  path: string;             // canonical absolute path
  name: string;             // the folder's name
  project_id: string | null; // the project's GUID: the project local turns run in; a turn needs one
  is_git: boolean;          // inside a git work tree (computed when listed)
  kind: "git" | "code" | "documents" | "mixed"; // what the folder mostly holds (computed when listed, see below)
  parent_id?: string;       // a task worktree's workspace: the folder it was made from (#1235)
  thread_uuid?: string;     // a task worktree's workspace: the thread it was made for
};
```

| Command | Arguments | Result |
| --- | --- | --- |
| `workspace_open` | — | `Workspace \| null` — the native folder dialog; `null` when cancelled. Opening a folder that is already a workspace returns that workspace. |
| `workspace_list` | — | `Workspace[]` |
| `workspace_remove` | `{id}` | `null` — forgets the workspace, its host data (remembered approvals, its approval rules, copy checkpoints, its local index), its turns and its thread history; the folder is never touched. Rejects with `workspace_busy` while a turn runs in it, `workspace_has_worktrees` while it has task worktrees (remove them first). A task worktree's workspace is removed with `worktree_remove`. |
| `workspace_bind_project` | `{id, project_id}` | `Workspace` — rejects with `workspace_busy` while a turn (or an undo) runs in it, `workspace_unknown` for an id it does not know. |
| `workspace_agent_settings_get` | `{id}` | `{step_limit: number \| "unlimited" \| null, allow_model_override: boolean \| null, diagnostics: boolean \| null, diagnostics_wait_ms: {rust, typescript, python, go: number \| null}}` — the workspace's agent settings: `diagnostics: false` turns edit diagnostics and the `diagnostics` tool off for the workspace (`null`/`true`: on; servers start only when found on `PATH`, see **Language servers**), and `diagnostics_wait_ms` sets how long an edit waits for a language's diagnostics (`null`: 1.5 s, the first answer after a server's start 4 s for Rust, 3 s for the others); `step_limit` is the model steps per run of its turns, a number or `"unlimited"`, and it wins over the default and the agent's `meta.step_limit` (`null`: the default, 1024, or the agent's value when that is higher; see **Step limit**); `allow_model_override: false` runs every turn on the agent's own model (the composer hides its model chip; `null`/`true`: a model may be chosen per turn, issue 1228). Kept in the workspace's host data (`workspaces/<id>/agent_settings.json`, owner-only), never in the folder; a file that is not private to the user is refused (`storage`). |
| `workspace_agent_settings_set` | `{id, settings: {step_limit: number \| "unlimited" \| null, allow_model_override?: boolean \| null, diagnostics?: boolean \| null, diagnostics_wait_ms?: {rust?, typescript?, python?, go?: number \| null}}}` | the stored settings — they apply from the next turn (turning diagnostics off stops the workspace's language servers then). Rejects `invalid_request` for a step limit outside 1 to 1 000 000 (and not `"unlimited"`) or a diagnostics wait outside 100 to 30 000 ms, `storage` for an id it does not know. |
| `workspace_files` | `{workspace_id, query?: string, limit?: number}` | `{path, kind: "file" \| "dir"}[]` — the "@" picker. Workspace-relative paths (no trailing `/`) matching `query` case-insensitively: the name starting with it, then containing it, then the path containing it, then its characters in order; shallower and shorter first. `.gitignore` is honoured, `.git` and `path_deny` matches are left out, symlinks are neither listed nor followed. At most `limit` (default 50, at most 200); a folder past 20 000 entries answers from its first part. Answers while a turn runs. Rejects `local_work_disabled`, `workspace_unknown`, `workspace_unavailable`. |
| `commands_list` | `{workspace_id}` | `{name, description: string \| null, argument_hint: string \| null, source: "workspace" \| "user", path, ignored: string[]}[]` — the "/" menu's custom commands, by name (see **Custom commands** below): the workspace's `.elitea/commands/` then `.claude/commands/`, then the person's own `<app config dir>/commands/` (created `0700` when missing); the first of a name wins, so a workspace command shadows the person's, even one that cannot be read (too large, not UTF-8, denied, a symlink): that one is not listed, and no other file of its name is offered or run in its place. `path` is workspace-relative, or relative to the person's folder. `ignored` names what the file asks for that the host ignores (front matter keys such as `allowed-tools` and `model`, `! shell lines`, `@ file includes`). Answers while a turn runs. Rejects `local_work_disabled`, `workspace_unknown`, `workspace_unavailable`. |

Workspaces are stored in the app data directory (`workspaces.json`), never
inside the folder.

`kind` is computed with `is_git` by `workspace_list`, `workspace_open` and
`workspace_bind_project`, from names only (no file is opened): `git` inside a
git work tree (nothing more is read); otherwise a breadth-first sample of at
most 400 entries, three levels deep, hidden entries and dependency or build
folders (`node_modules`, `target`, `dist`, `build`, `vendor`, `__pycache__`,
`venv`) left out. A project marker (`Cargo.toml`, `go.mod`, `package.json`,
`pyproject.toml`, `pytest.ini`, `setup.cfg`, `pom.xml`, `build.gradle(.kts)`)
at the top or one level down, or four in five sampled files being source
code, makes it `code`; four in five being documents (Office, PDF, Markdown,
text, CSV) with no marker makes it `documents`; anything else, or an empty
folder, is `mixed`. The app shows a Code or Documents chip from it and offers
the Local documents agent first for `documents` and `mixed`.

## Parallel agents: task worktrees (`src/worktrees.rs`, `src/worktree_commands.rs`, `libs/rust/local-tools/src/{worktree,apply}.rs`, #1235)

A task worktree is a linked git worktree of a workspace's repository that
the host makes in the workspace's own data,
`<app data>/workspaces/<id>/worktrees/<32 hex of the thread>`, on a new
branch `elitea/<first 12 hex of the thread>[-<n>]` (no checkout runs a filter or
hook: files are written by `checkout-index` after the attributes check).
Only a workspace whose folder is its repository's top has them. Each is a
workspace of its own (`Workspace.parent_id`, listed by `workspace_list`):
its own session, checkpoints and turn claim, so turns run in several task
worktrees, and in the folder, at the same time. Its project is the
parent's. The `worktree_*` commands take the PARENT's `workspace_id`;
`agent_turn_start`, `checkpoint_*` and the rest take the worktree's.

The host records each in `worktrees.json` in the parent's data (owner-only,
never through a symlink; a file another user owns or others may read is
refused) and registers it with host git at creation and at launch. Host
git accepts a linked worktree only as that record names it: its `.git`
file a regular file you own holding exactly `gitdir: <top>/.git/worktrees/<name>`,
the admin directory's `commondir` and `gitdir` pointing back, the top
repository passing the full check (`config.worktree` included). A
repository's own linked worktrees are not accepted this way.

**Your own worktrees.** Open a folder that you made with `git worktree
add` to use it as a workspace. Its repository does not need to be open.
Host git accepts the worktree when its folder or its repository is an
open workspace. The same structural checks apply: `.git` points at
`<top>/.git/worktrees/<name>`, and `commondir` and `gitdir` point back.
The repository's `.git` must also pass the full check.

Each worktree has its own session, checkpoints and turn claim. Thus turns
on two branches run at the same time. Two threads in ONE folder do not:
the second is refused with `workspace_busy`. In a task
worktree, agent commands may write the worktree folder only: the shared
objects, refs and the admin directory are read-only, and the parent's
other task worktrees are not readable.

| Command | Arguments | Result |
| --- | --- | --- |
| `worktree_create` | `{workspace_id, thread_uuid, base?: "head" \| "checkpoint:<n>"}` | `WorktreeEntry` — `base` is `HEAD` (default) or the folder as its checkpoint `n` holds it. Idempotent on `thread_uuid` (#3077): a second call for a thread that has its worktree answers that worktree's entry and makes no other; calls are serialised. Rejects `workspace_unknown`, `not_a_git_repository` (no repository, or the folder is not its top), `unsafe_repository`, `worktree_exists` (the branch or directory is in the way), `invalid_request`. |
| `worktree_list` | `{workspace_id}` | `WorktreeEntry[]`, newest first. |
| `worktree_diff` | `{workspace_id, thread_uuid}` | `{diff: string, truncated: boolean}` — the worktree as it is now (uncommitted work included) against `base_sha`; denied paths left out. Rejects `worktree_unknown`, `workspace_busy` while a turn runs in it. |
| `worktree_remove` | `{workspace_id, thread_uuid, force?: boolean}` | `null` — its workspace (session, turns, history, data), folder and admin directory; its branch is kept when commits are on it, or when the worktree cannot be opened to tell (missing, refused). Rejects `worktree_dirty` when it has uncommitted work and `force` is not `true`, `workspace_busy`. |
| `worktree_merge_preflight` | `{workspace_id, thread_uuid}` | `MergePreflight` — what merging the worktree (as it is now) into the folder would do, by `git merge-tree` from `base_sha`; writes nothing. Held 15 minutes. |
| `worktree_merge_apply` | `{preflight_id, mode?: "apply" \| "apply_with_markers"}` | `MergeApplied` — checkpoints the folder first, then writes each path through the confined writer (path rules apply; what they refuse is in `skipped_paths`). The result lands as uncommitted changes; nothing is committed. `mode` (default `apply`) must be one of the preview's `modes`: a `conflicts` preview offers only `apply_with_markers`, which writes the merge with conflict markers in text files (a binary conflict keeps the folder's file and is skipped as `binary_conflict`), the same as `handoff_apply`'s mode of that name. Deletions go first (with the directories they empty), so a directory the task turned into a file, or the reverse, lands; conflict markers read `<<<<<<< your folder` / `>>>>>>> task worktree`. Rejects `preflight_expired`, `merge_conflicts` (`apply` on a `conflicts` preview: nothing is applied, the work stays on the branch), `invalid_request` (any other mode not offered), `path_in_the_way` (an ignored file or directory where the result needs the other kind), each of these and `folder_changed_since_preflight` before anything is written, the preview kept, `folder_changed_since_preflight` (preview again), `workspace_busy`. |
| `worktree_merge_undo` | `{checkpoint_id, confirm_older?: boolean}` | `{restored: string[]}` — restores the checkpoint the merge took (only an id `worktree_merge_apply` returned; once). Rejects `invalid_request` for any other checkpoint, `undo_not_latest` when the folder was checkpointed since (a later turn or merge, whose changes the restore reverts too) and `confirm_older` is not `true`, `workspace_busy`. |

```ts
type WorktreeEntry = {
  workspace_id: string;        // the worktree's own workspace (turns run here)
  thread_uuid: string;
  path: string;
  branch: string;              // "elitea/<first 12 hex of the thread>[-<n>]"
  base_sha: string;
  created_at: number;          // unix seconds
  ahead: number;               // commits on the branch since base_sha
  dirty: number;               // changed paths not committed
  last_turn_at: number | null; // its newest checkpoint (the last turn that wrote)
  missing: boolean;            // the folder is gone (the Doctor prunes it)
};
type MergePreflight = {
  preflight_id: string;
  mode: "fast_forward" | "merge" | "conflicts" | "nothing";
  applied_paths: string[];     // what an apply writes (with markers for `conflicts`)
  conflict_paths: string[];
  skipped_paths: string[];     // never written: denied paths, symlinks, submodules
  modes: ("apply" | "apply_with_markers")[]; // [] for `nothing`, ["apply_with_markers"] for `conflicts`
  branch: string;
};
type MergeApplied = {
  written: string[];
  deleted: string[];
  skipped_paths: string[];
  checkpoint_id: string | null; // for worktree_merge_undo
};
```

A sub-agent may run in a task worktree of its own: `spawn_agent` takes
`isolation: "worktree"` in a turn of a workspace that has task worktrees
(its schema offers `isolation` only there). The host makes the worktree
before the child starts; the child keeps its writing tools there, its
approvals asked in the parent turn, and the worktree stays for the person
to review and merge (Parallel agents panel). The Doctor's `worktrees`
check finds task worktrees whose folder is gone and admin directories the
app made that no record names; `worktrees.prune` (confirmed) removes them.

## Approval rules (`src/rules.rs`, `libs/rust/local-tools/src/execpolicy.rs`)

The person's command rules, layer 3 of the approvals engine
(`libs/rust/local-tools/src/approvals.rs`): ordered **prefix rules** in a
JSON form of the `codex-rs/execpolicy` design. **User rules** live in
`<app config>/rules.json` (every workspace), **workspace rules** in
`<app data>/workspaces/<id>/rules.json`; both owner-only (`0600` in `0700`),
opened without following a symlink, and refused when another user's or
readable/writable by others. Layer 3 reads the workspace's rules, then the
person's; a `forbidden` beats a `prompt` beats an `allow` across both. A
file that is refused or fails validation loads **no** rules (the error says
why; the defaults still apply). A session loads both when it opens and
again at a turn's start when either file changed.

```ts
type RuleFile = {
  version: 1;
  host_executables?: { name: string; paths: string[] }[]; // absolute paths a program name may be given as
  rules: Rule[];
};
type Rule = {
  pattern: (string | string[] | { any: true })[]; // argv prefix; a list = alternatives; {any: true} = any one word ("*" is the literal word)
  decision?: "allow" | "prompt" | "forbidden"; // default "allow"
  justification?: string;           // shown to the person and the model
  match?: (string | string[])[];    // examples that must match (checked at load)
  not_match?: (string | string[])[];// examples that must not match
  sandbox?: "read-only" | "workspace-write" | "full-access"; // widest sandbox an allow covers (default workspace-write)
  network?: boolean;                // whether an allow covers a call asking for the network
  credential?: "gh";                // allow only, the person's own rule: hand the program its stored login (#3006)
  hosts?: string[];                 // allow only: the hosts it may reach through the filtering proxy (#3005); default: the credential's
  conditions?: Conditions;          // allow only: argument conditions that must all hold (#3007)
  origin?: "repository";            // imported from a proposal: its justification is shown to the person, never the model
};
type Conditions = {
  forbid_flags?: string[];          // none of these anywhere in the argv (`-fX`, `--input=x` and clusters count)
  require_flags?: string[];         // each present, bare or `=true` (`--draft`)
  flag_values?: Record<string, string[]>; // every value of the flag is one of these, case-insensitive (`{"-X": ["GET"]}`)
  graphql?: "query";                // `gh api graphql`: every `query=` document holds queries only; a file (`-F query=@f`, `--input`) fails
};
type LoadError = { file: string; rule_index?: number /* 1-based */; example?: string;
                   expected?: "match" | "not_match"; got?: string; message: string };
type ScopeState = { scope: "workspace" | "user"; path: string; file: RuleFile | null; error: LoadError | null;
                    version: string /* the file's digest, "absent" without one */ };
type Proposal = { path: string; count: number; file: RuleFile | null /* as an import copies it */; error: LoadError | null;
                  warnings: string[] /* what an import leaves out or narrows */; digest: string };
type PutOutcome = { saved: boolean; file: RuleFile | null; error: LoadError | null; conflict: boolean };
type RuleMatch = { scope: "workspace" | "user" | "legacy"; index: number; decision: Rule["decision"]; pattern: string;
                   justification?: string; origin?: "repository" };
```

| Command | Arguments | Result |
| --- | --- | --- |
| `rules_get` | `{workspace_id}` | `{scopes: ScopeState[], proposed: Proposal \| null}` — the workspace's then the person's rules, each with the error that keeps it from loading; `proposed` is what the folder's `.elitea/rules.json` proposes (read confined to the folder, `path_deny` honoured), never loaded until imported. Rejects `local_work_disabled`, `workspace_unknown`. |
| `rules_put` | `{workspace_id, scope: "workspace" \| "user", file: RuleFile, version}` | `PutOutcome` — validated before anything is written: an unknown field, an empty pattern or a disagreeing example gives `{saved: false, error}` and the file is left as it was. `version` is the `ScopeState.version` the edit was made from; a file changed since gives `{saved: false, conflict: true}` (the panel reloads and says so). |
| `rules_explain` | `{workspace_id, command}` | `{verdict: "allow" \| "ask" \| "deny", source: "policy" \| "plan_mode" \| "workspace" \| "user" \| "remembered" \| "default" \| "bypass", reason, rule: RuleMatch \| null, justification: string \| null}` — how the layers would decide `command` now, as a confined `workspace-write` call without the network (an open session answers with its own engine). Rejects `invalid_request` for an empty command. |
| `rules_import_proposed` | `{workspace_id, digest}` | `PutOutcome` — copies the folder's proposed rules, exactly as `rules_get` listed them (`digest`: a proposal changed since gives `{saved: false, conflict: true}`), into the workspace's rules file: the person's explicit import. A repository can never grant itself permissions without it, and an import is bounded: `host_executables` pins are never imported (a pin widens what an allow matches), an `allow` is narrowed to `workspace-write` without the network, a rule whose examples need the dropped pins is left out (each listed in `warnings`), and every rule is marked `origin: "repository"`. |

Matching: tokens compare in order as an argv prefix. An `allow` covers only
the first segment of a **simple** command (never a compound one) and never
a call asking for a wider sandbox or the network than it names; a `prompt`
or `forbidden` matches any segment, the inner command of `sh -c`, `env`,
`sudo` included. A program name matches the same bare name; a path matches
a pinned name only when `host_executables` lists it, and an unpinned one
when it is the file the bare name runs (`prompt`/`forbidden` match any path
with that base name). Rules never lift the `local_work` policy ceiling,
plan mode, or the rule that every command is asked on an unconfined
machine. `forbidden` rules are advisory: they see the commands the analysis
can find, not what a script starts; the sandbox is the boundary.

**Grants** (#3005–#3008, macOS). An `allow` rule with `credential` or
`hosts` runs the command it matches with the network on, but only through a
per-command filtering proxy on `127.0.0.1` that admits `CONNECT host:443` to
the listed hosts (the Seatbelt profile allows outbound to that one port, and
no DNS). The proxy connects only to a listed name's public addresses: a
name that resolves to loopback, private, link-local or other non-public
addresses is refused (403) like an unlisted one. With `credential: "gh"` the host itself runs
`gh auth token --hostname github.com` (outside the sandbox, scrubbed
environment, cached 5 minutes in memory) and gives the command `GH_TOKEN`,
an empty read-only `GH_CONFIG_DIR` and the notifier/prompt switches off; the
token is redacted from both output streams. Such a rule answers a network
call without a question only when all of these hold, otherwise the call
falls to the next layer (asked):

- the rule is the person's (the user file, or the workspace file without
  `origin`), and the policy allows the network;
- the call is one plain foreground command (no pipes or lists, no
  `background`, `tty`, `loopback` or `keep_alive`);
- its conditions hold, and the credential profile admits it
  (`gh auth|alias|config|extension …` never);
- the sandbox enforces the list: macOS Seatbelt only. On Linux and Windows
  the rule grants nothing and is an ordinary offline allow;
- the host runs grants (the desktop's sessions and `rules_explain` do; a
  host that does not gets no grant, and the network call is asked);
- every other layer allows the call too: a path rule that asks, or a
  sandbox that would leave the command unconfined, keeps the grant out
  (the call is asked and runs without one).

A load refuses `credential`, `hosts` or `conditions` on a
`prompt`/`forbidden` rule, `network: true` beside a grant, an IP or a port in
`hosts`, more than 32 hosts, an unknown profile, and a `credential` whose
pattern does not start with exactly the profile's program word. An import
drops `credential` and `hosts` (with a warning) and keeps `conditions`; the
rules panel offers no login or hosts on a rule with `origin`. When a hook
still asks about a granted command, the question names the grant ("run a
command with the gh login, network limited to …"). A
granted command's tool result carries `grant` ("the gh login, network
limited to …") and `network: {allowed_hosts, refused_hosts}`. When the
rules change while such a command waits for an answer, it does not run
(`local_tools.conflict`).

"Always allow" (`approval_respond` with `allow_always`) for a command appends
`{pattern: <resolved program + argv prefix>, decision: "allow", justification:
"Allowed from the approval dialog on <date>", match: [<the approved argv>],
sandbox, network}` to the workspace's rules file: never `credential`, `hosts`
or `conditions` (a grant is written by the person, in Settings or the file). Command choices an older
host kept in `choices.json` are moved into it once; file choices stay in
`choices.json`.

Rules migrated from an older host's workspace settings are labelled
`legacy#N` (their own numbering), apart from the workspace file's
`workspace#N`. A rule that allows a command which would run unconfined does
not decide it: the defaults ask, with the reason that it would run
unsandboxed. When the workspace's rules file is refused or broken, "always
allow" is kept in `choices.json` instead (and moved into the file once it
loads again).

A `forbidden` rule refuses the call inline (no question) and the model sees
`{"status": "error", "code": "local_tools.denied", "message": "forbidden by
workspace#3: …", "error": "forbidden_by_rule", "justification": "…",
"rule": "workspace#3"}`, so it can take the alternative the justification
names instead of retrying. A rule imported from a repository leaves the
`justification` out (it is the repository's text, not the person's).

A task worktree's workspace rules are its folder's file (#3015): the
worktree's session loads the root folder's `rules.json`, and "Always allow"
in the worktree appends to it.

Two fields exist for trusted folders (ADR-0061, below): an `allow` rule's
`sandbox` may be `"host"` (it may run the command on the host in a trusted
folder, and covers what a rule with no sandbox covers in the sandbox), and
`requires_trust: true` marks an "Always allow" made in a trusted folder
(`sandbox: "host"`, no `network`): it allows nothing while the folder is not
trusted (`rules_explain` says "needs trust"). Neither is valid with
`credential`, `hosts` or `origin: repository`; an imported proposal drops
both, with a warning.

## Trusted folders (`src/trust.rs`, `src/trust_commands.rs`, ADR-0061)

A trusted folder's commands run on the host (no OS sandbox), with the
person's login-shell environment (captured once per app session; the app's
own variables, proxy credentials and tokens left out) and their output
redacted of known token formats and the host's own tokens. Grants keep their
sandbox. Approvals follow the trusted folder's layers
(`libs/rust/local-tools/src/approvals/trust.rs`): forbidden and ask rules and
the policy first; an allow rule the person wrote (never a repository's)
allows; after the turn read outside content (a remote toolkit, MCP, web,
browser or computer tool, a later agent's turn of a routed message, or a
file outside the folder: **Additional folders**) every
other host command is asked with `source: "taint"`, which neither bypass
mode nor the unattended grant answers (Full auto does, except its hard-deny
list: **Full auto**); otherwise only routine commands that
start no known network program run without a question (a best-effort list: a
build or package script can still reach the network). With "Ask for every
command" on, every host command is asked, rules and remembered choices
included; deny rules still deny. A task worktree has its folder's trust and is never granted its own.

| Command | Args | Returns |
|---------|------|---------|
| `trust_status` | `{workspace_id}` | `TrustStatus`: `{workspace_id, state: "untrusted"\|"trusted"\|"suspended", suspended_by: "policy"\|"tamper"\|null, tampered_file, allowed_by_policy, policy_blocks: ("local_work"\|"shell"\|"network"\|"ceiling"\|"folder_trust")[], inherited_from, grantable, ask_every_command, env_fallback, platform: "macos"\|"linux"\|"windows", sandbox_available, granted_at, last_host_command_at, confirmation_version}`. Rejects `workspace_unknown` |
| `trust_grant` | `{workspace_id, confirmation_version, ask_every_command}` | `TrustStatus`. Rejects `trust_not_allowed` (the policy), `trust_refused` (a task worktree, the filesystem root or home folder, a folder holding the app's data, a link to another open folder), `confirmation_outdated` (not `1`) |
| `trust_revoke` | `{workspace_id}` | `TrustStatus`; the folder's host processes are stopped |
| `trust_list` | `{}` | `TrustStatus & {name, path}` of every trusted or suspended folder |

`trust://event`: `{kind: "changed", workspace_id: string|null}` after a
grant, revoke or suspension (`null`: every folder), `{kind: "tamper", file}`
when a record or the ledger was changed outside the app.

The record is `<app data>/workspaces/<id>/trust.json` (0600): the SHA-256 of
the folder's canonical path, `granted_at`, `confirmation_version`,
`ask_every_command`, `suspended`. Every grant, revoke and suspension appends
to `<app data>/workspaces/trust-ledger.jsonl` (0600), each line chained to
the previous one by its SHA-256 and naming the digest of the record it
wrote; paths appear as digests only. The ledger also records the digest of
the folder's and the person's `rules.json` at the grant and at every write
the app makes. A broken chain, a record the ledger does not name, or, while a
folder is trusted, a rules file whose digest is not the last one recorded
suspends every trusted folder (`suspended_by: "tamper"`, `tampered_file`), and
the damaged ledger is kept beside the new one. A policy that stops allowing
trust suspends it (`suspended_by: "policy"`) when it is next read and when a
session reopens for the new policy. A suspended folder is trusted again only
by a new grant. A folder whose canonical path changed is untrusted. Before
the app writes a rules file it checks it, so an outside edit is never folded
into the app's own write. A policy that is missing or unreadable (none
received yet) suspends nothing on disk: trust is inert until one arrives.

The ledger is tamper-evident, not tamper-proof: its chain is unkeyed, so it
catches an edit to a rules or trust file that leaves the ledger alone (a
script, a stray `>>`, a hand edit), not a process that rewrites the ledger
too. That is the same trust boundary as the folder itself: a host command
runs as the person.

A host command's result carries `execution: "host"` (and `env_fallback:
true` when the login shell could not be read); a background one's start
answer carries `execution: "host"`. The commit report counts them
(`host_commands`, `trusted`; the server stamps `ran_outside_sandbox`). A
failed tool's `tool_result` event carries its `code` (without the
`local_tools.` prefix), so `sandbox_unavailable` can offer trust.

## Additional folders (`src/trust/folders.rs`, `src/trust_commands.rs`, `libs/rust/local-tools/src/read_roots.rs`)

A folder can have up to 16 additional folders outside it that the agent may
read, never write. A task worktree has its folder's list and cannot change
it. The list applies from the next tool call of an open session (the change
comes on `trust://event`). It does the same in sandbox and no-sandbox mode:

- The file tools (`read_file`, `list_tree`, `search_files`, `find_files`,
  `read_document`) take an absolute path, or `~/…`, in an added folder. They
  read through a confined workspace rooted there, with the same `path_deny`
  globs (relative to that folder), `.git` rules and deny list. The result
  carries `additional_folder`. Every write there is refused
  (`outside_workspace`).
- Commands: the sandbox already reads outside the workspace (deny list and
  `path_deny` hidden; `path_deny` now also under each added folder), and
  writes stay confined. A command that the rules allow and that names a path
  outside the workspace in no added folder (an operand; an option's value,
  attached or after `=`; a `name=value` value; an input redirect; `~`,
  `$HOME` and `${HOME}` expanded, links resolved before `..`; system
  directories and the session's temporary and cache directories excepted)
  is asked first, and "always allow" is not offered. The scan reads the
  command line only: a script or another variable can still read
  elsewhere. On Linux, each added folder has its own sandbox walk of 20,000
  directories; one that grew past it is hidden from sandboxed commands.
- Each path has one root's rules: a folder that holds this folder, or one
  inside or around another added folder, is refused when it is added, and
  is `refused` in the list (only the first of overlapping folders is used).
- Any call that reads outside the workspace (an added folder, or a path a
  command names) records an untrusted read for the turn. In a trusted
  folder, the rest of the turn's host commands are then asked with
  `source: "taint"`. Adding a folder never clears that.
- The environment section names the folders as `~/…` (plain names only;
  anything else is `(name withheld)`).

Only the person adds a folder. `additional_folder_pick` opens the native
folder picker on the host (the webview never names the path), checks the
folder, and keeps it under a one-time token for 10 minutes.
`additional_folder_add` adds it only with that token, for the same folder,
after the confirmation dialog. No tool calls either command.

| Command | Args | Returns |
|---------|------|---------|
| `additional_folders_status` | `{workspace_id}` | `AdditionalFolders`: `{workspace_id, folders: {path, added_at, active, inactive_reason: "missing"\|"moved"\|"refused"\|null}[], inherited_from, editable, allowed_by_policy, cleared_by: "tamper"\|null, confirmation_version, max_folders}`. `active` is false for every folder while the policy turns local work off. Rejects `workspace_unknown` |
| `additional_folder_pick` | `{workspace_id}` | `{token, path, confirmation_version}`, or `null` when the person cancelled. Rejects `folders_not_allowed` (the policy turns local work off), `folder_refused` (a task worktree; the filesystem root or the home folder itself; a folder holding the app's data or inside it; the folder itself, a folder inside it or one holding it; a folder inside or around one already added; a credential folder; on Linux, more than 20,000 directories; not a folder), `too_many_folders`. Paths compare without macOS's `/System/Volumes/Data` prefix; `path` is the plain one |
| `additional_folder_add` | `{workspace_id, token, confirmation_version}` | `AdditionalFolders`. Rejects `pick_expired` (unknown, used, another folder's or older than 10 minutes), `confirmation_outdated` (not `1`), `folders_not_allowed`, `folder_refused` (the folder moved since the pick, or is refused now), `too_many_folders` |
| `additional_folder_remove` | `{workspace_id, path}` | `AdditionalFolders`; allowed under every policy. Rejects `folder_refused` (a task worktree) |
| `additional_folders_list` | `{}` | `{workspace_id, name, path, folders, allowed_by_policy}[]` of every root folder with at least one added folder |

The list is `<app data>/workspaces/<id>/additional-folders.json` (0600): the
SHA-256 of the folder's canonical path and, for each added folder, its
canonical path, that path's SHA-256, `added_at` and `confirmation_version`.
Each change appends a `folders` line to the trust ledger, naming the
digest of the file it wrote (paths appear there as digests only). A list the
ledger does not name is tampering, as for `trust.json`: every trusted folder
is suspended and every list is emptied (`cleared_by: "tamper"`); the person
adds the folders again. An added folder whose canonical path or its digest
changed is inactive (`moved`).

## The local agent turn (D0, `src/d0/`)

| Command | Arguments | Result |
| --- | --- | --- |
| `agent_turn_start` | `{workspace_id, project_id, conversation_id, application_id, version_id, prompt, plan_mode, mentions?: string[], skills?: (string \| {source: "project", id: string})[], compact?: boolean, model?: {name: string, reasoning_effort?: "auto" \| "off" \| "low" \| "medium" \| "high"}, command?: {name, arguments?: string}, images?: {source: "clipboard" \| "file", token: string}[], bypass_approvals?: boolean, full_auto?: boolean, unattended?: UnattendedGrant, addressed_to?: string[], participant_id?: string, cloud_agent?: boolean, submit_id?: string, agent_models?: {application_id: string, name: string, reasoning_effort?: "auto" \| "off" \| "low" \| "medium" \| "high"}[]}` (**Unattended turns**, **Several agents in a thread**, **Model per agent**, below; `submit_id`: the message's client id, a UUID kept until the message is sent — a second call with it in the same workspace, while the first runs or after it started, answers the first call's `{turn_id, execution_id}` and starts nothing; a refused start is forgotten so its retry runs, #3077) (`reasoning_effort` `"none"`, from an older client or a kept choice, is read as `"off"`) | `{turn_id, execution_id}` |
| `attachment_add` | `{workspace_id, path}` | `{token, name, mime, bytes, width, height, thumbnail}` — attaches the image file at the **absolute** `path` (a `files_dropped` path, or a picked file) to the workspace's next turn ("Image input", below). Blocking work runs off the async workers. Rejects `path_denied`, `not_found`, `image_too_large`, `invalid_request` (not PNG/JPEG/WebP/GIF, a relative path, a link, not a regular file), `workspace_unknown`, `local_work_disabled`, `not_signed_in`. |
| `attachment_add_bytes` | `{workspace_id, mime, data, name?}` | The same answer for a pasted image: `data` is base64, at most 10 MiB decoded; `mime` is what the clipboard said and is ignored (the type is sniffed from the bytes); `name` defaults to `pasted-image`. Rejects `image_too_large`, `invalid_request`, `workspace_unknown`, `local_work_disabled`. |
| `attachment_remove` | `{workspace_id, token}` | `null`. Forgets an image the person took off the composer (an unknown token is not an error). |
| `agent_prewarm` | `{project_id, application_id, version_id, conversation_id?}` | `{version: boolean, participant: boolean}` — what a turn to that agent version (and conversation) would find cached now. The UI calls it when the composer gets focus with an agent selected: the host reads the version and the conversation's answering participant ahead (only what it has not cached), starts no execution and never reads the memory recall. Rejects `invalid_request`, `local_work_disabled`, `not_signed_in`; a failed read is only not cached. |
| `agent_turn_resume` | `{turn_id}` | `{turn_id, execution_id}` — continues a turn that ran when the app stopped (`StoredTurn.resumable`, **Resume after restart** below): the host starts the turn that continues it, as `agent_turn_start` would, and the new turn's events come under the new `turn_id`. Rejects `resume_unknown` (no resume record of the signed-in account for that turn, or it is past its chain's deadline), `resume_invalid` (the record cannot make a turn), or what `agent_turn_start` rejects. Only the platform's refusal of the continuation (409 `chain_limit_reached` or `chain_ended`, 422 `unattended_grant_refused` or `unattended_grants_off`, 404 `chain_not_found`) deletes the record; any other error (a 401, 429 or 5xx, no network, `workspace_busy`) keeps it for another try. |
| `agent_exchange_stop` | `{turn_id}` (any turn of the exchange) | `null`: the exchange's running turn is cancelled (it commits nothing) and no later agent of the message starts; `floor_stopped` `stopped_by_person` follows once (**Several agents in a thread**, "Watching and stepping in"). A turn in no exchange is cancelled as `agent_turn_cancel` does, with its refusals. |
| `agent_exchange_skip` | `{turn_id, participant_id, hand_id?}` (`hand_id`: skip that queued hand-off, recorded by Main `skipped_by_person`) | `{remaining: string[]}`: the agents still queued, in order; the exchange's current turn sends `exchange` `{remaining}`. Rejects `exchange_unknown` (the turn is in no exchange) and `exchange_not_queued` (the agent is not queued: it runs, ran, or was skipped). |
| `agent_turn_cancel` | `{turn_id}` | `null` when the turn was running (or was already cancelled): it stops and commits nothing. Rejects `turn_not_cancellable` once the agent's run has ended (the turn is being committed, or it ended): nothing was stopped. `turn_unknown` / `turn_expired` for a turn the host does not keep. |
| `agent_turn_status` | `{turn_id}` | `{state: "running" \| "committing" \| "done", done: DonePayload \| null}` — `done` is the `done` event's payload once it was sent, updated when the commit after it settles (`committed`, `commit`). `committing` is the moment between the run's end and `done`. Rejects `turn_unknown` / `turn_expired` for a turn the host does not keep (an app restart forgets every turn). |
| `agent_turn_steer` | `{turn_id, text}` | `{steer_id}` — queues `text` against the running turn: the agent gets it as a user message of the same turn at the next safe point (**Steering**, below). Rejects `turn_not_running` once the turn is cancelled or its run ended (send the text as the next turn), `steer_invalid` (empty, only whitespace, or more than 16 KiB of UTF-8), `steer_queue_full` (10 messages wait already), `steer_turn_full` (the turn has 10 steering messages already, taken and waiting together: the most its commit carries; the UI shows the message and the person sends the text as the next turn), `turn_unknown` / `turn_expired`. |
| `agent_turn_steer_update` | `{turn_id, steer_id, text: string \| null}` | `null` — changes a waiting message (`text`), or removes it (`null`). Rejects `steer_not_pending` (the agent has it already, or it was removed), `turn_not_running`, `steer_invalid`, `turn_unknown` / `turn_expired`. |
| `approval_respond` | `{request_id, decision: "allow_once" \| "allow_always" \| "allow_thread" \| "deny" \| "deny_with_feedback" \| "continue" \| "cancel" \| "accept" \| "decline", feedback?: string}` (`continue` is `allow_once` and `cancel` is `deny`, the MCP sign-in card's answers; `accept` and `decline` answer a `plan_proposed` card, where only `accept` accepts, and on any other card both deny; `deny_with_feedback` denies any card (declines a plan card) and tells the agent why. `feedback`, taken by `decline` and `deny_with_feedback`, is the person's text for the model, kept to 2 KiB of UTF-8 (the UI's box stops there too), control characters other than newlines and tabs dropped; it travels only with a denial, never an approval, and `deny_with_feedback` without any is `deny`) | `null` (rejects `approval_closed` when the question is no longer open, `invalid_request` for another decision) |
| `turn_changes` | `{turn_id}` | `{files: FileChange[], latest: boolean, undone: boolean, not_saved: NotSaved \| null, commands_unlisted: boolean}` |
| `checkpoint_preview` | `{turn_id}` | `{restored: string[], deleted: string[]}` — a dry run of restoring the folder to before the turn |
| `checkpoint_restore` | `{turn_id, path?: string, confirm_older?: boolean}` | `{restored: string[]}` |
| `checkpoint_after` | `{turn_id}` | `{turn_id: string \| null}` — the turn whose checkpoint is the folder as `turn_id` left it: the first later turn of the same workspace (any thread) that changed files and was not undone. `null` when no later turn changed the folder (it is already as that turn left it, the person's own edits aside). A fork from a turn offers "Restore files to this point" with it: `checkpoint_preview` of the answered turn, then `checkpoint_restore` with `confirm_older` (Thread history, "Fork point"). Rejects `turn_unknown` / `turn_expired` for a turn the host does not keep. Changes nothing. |
| `turn_commit_retry` | `{execution_id}` | `null` once the turn's failed commit (`commit_failed`) is saved: sent again with the same execution id and body, in its conversation's order. Rejects `commit_unknown` when the host keeps no failed commit of that execution (it was saved, the app restarted, or the session signed out), or with the commit's refusal, which is also sent as another `commit_failed`. |

**Steering.** While a turn runs, the composer stays open. A message sent
then is a steering message (`agent_turn_steer`): the host queues it
against the turn (each at most 16 KiB) and sends `steer_queued`. One
turn takes at most 10 steering messages, the taken and the waiting ones
together: the commit carries each taken text as one item, and the
server keeps at most 10. The 11th is refused (`steer_turn_full`); no text
is joined into another or cut. The person can change it (`steer_queued` again, with the
next `revision`) or remove it (`steer_dropped` `removed`) while it waits
(`agent_turn_steer_update`). At the next safe point of the run (after
the tool results of a step, before the next model request) the agent
loop takes every waiting message, oldest first: each becomes a user
message of the same turn, the host sends `steer_injected` and appends
the message to the session as a `user` event, so the next turns' history
has it. The thread history records the events like every other event, and
a reloaded thread shows an injected message as a user message at the
point of the turn where `steer_injected` is. When the turn ends first
(answered, failed, cancelled, stopped at a limit), each message that
still waits is sent as `steer_dropped` with reason `turn_ended`, before
`usage_total` and `done`; the UI then sends their texts, joined with a
blank line, as the next turn. The commit of the turn keeps its own prompt
as the user message and carries the injected messages, in order, as
`steering_messages` (`{content}` each, a NUL as a space): the server stores
them after the question, as the session has them.

ACP (`src/acp/`) steers with the same queue. A `session/prompt` that
arrives while a turn of its session runs is not refused: its text goes into
that turn's steering queue, and the agent takes it at the next safe point,
as above. Each `session/prompt` request still gets exactly one response:

- The turn took it (`steer_injected`): the output after it streams as
  `session/update`s of the running turn (no `user_message_chunk` is sent
  for it: the client shows the prompt it sent). Its `PromptResponse` is
  sent when the turn ends, with the turn's `stopReason` (or the turn's
  JSON-RPC error, when the turn failed).
- The turn ended first (`steer_dropped` `turn_ended`, or the turn could not
  take it any more): it runs as the next prompt turn of the session, as if
  it had arrived then, and is answered when that turn ends. Several such
  prompts keep their order: the oldest runs as the turn, the others steer
  it.
- A `session/cancel` while it waits: it is answered `stopReason:
  "cancelled"` (one the turn already took gets the turn's answer, which is
  `cancelled` when the cancel stopped the turn).

A prompt that steers is text blocks only: an image, audio, a resource or a
resource link, or a slash command (`/compact`, a custom command) is refused
with `-32602` invalid params (send it when the turn ends). Beyond the
queue's bounds (10 prompts waiting, 16 KiB of text) the prompt is refused
with the refusal ACP used before for a running session (`data.code`
`busy`), so no prompt is lost without an answer. A prompt past the 10
steering messages that one turn takes (`steer_turn_full`) is not refused:
it runs as the next prompt turn. `session/load` of a
session that runs a turn is still refused with `busy`.

**One round trip before the first token.** The host keeps, for the app's
session only (never on disk; dropped on sign-out, a new sign-in or another
deployment), the last resolved agent version per project, agent and
version, with its `ETag`, and each conversation's answering participant and
UUID per agent version. A cold turn reads the version and the conversation
together. A warm one admits the cached version at once and sends the
local turn's start right away, on the cached participant, with the
version's revalidation (`If-None-Match`; a `304` costs nothing) and the
conversation's re-read (its message count decides the session's seed)
beside it. A changed version is admitted again before the model's first
request; a refused or unreadable one (`403`, `404`, a local refusal) stops
the turn with its code before any model request, and its execution
expires on the server. A participant that changed, or a start the platform
refuses for it (`404`, `422`), is started again on the fresh one, once.
The start itself is never cached: its memory recall is computed fresh at
every turn.

`agent_turn_start` resolves the agent version, checks it, and starts the
local turn on the platform before it resolves; the run then continues in
the background and reports through events. `project_id`, `application_id` and `version_id` are GUIDs (canonical, lower
case, as client contract 2.0 names them; a number, the all-zero GUID or any
other text is refused by the IPC layer's argument check before the command runs, as a
plain argument error and not as `invalid_request`; the same holds for the ids inside `skills` and
`agent_models`, where one bad entry refuses the call, so the UI must drop an old saved entry
before it sends, and for `workspace_bind_project`'s id). `conversation_id` is the chat's GUID (or its
conversation UUID). The conversation must hold the agent
as a participant pinned to `version_id` (`entity_settings.version_id`) or
not pinned to any version; when every entry of the agent is pinned to
another version the start is refused with `agent_version_mismatch`. A refusal rejects the call **and** is sent
as an `error` event plus a `status` `error` event of a fresh `turn_id`.
Refusal codes (the rejection's `code` and the `error` event's): `local_work_disabled`,
`secrets_withheld` ("this agent needs secrets; run it in the cloud"),
`pipeline_unsupported`, `nested_agents_unsupported`,
`platform_mcp_unsupported` (a platform MCP server the platform gave no
`toolkit_ref`: a server older than client contract 1.16),
`unknown_tool_kind`, `toolkit_ref_missing`,
`model_unresolved`, `model_pinned`, `model_unavailable`,
`model_override_disabled`, `agent_not_in_conversation`, `agent_version_mismatch`,
`workspace_unknown`, `workspace_unbound` (no project bound yet),
`workspace_project_mismatch`, `workspace_busy`, `skill_unknown`,
`skill_invalid`, `skill_too_large`, `command_unknown`, `model_no_vision`,
`attachment_unknown`, `too_many_images`, `invalid_request`, `not_signed_in`, and the platform's own codes (`local_turn_conflict`,
`not_found`, …).

**Image input** (#1229). A message can carry up to five images; they go to
the model with the prompt as `image_url` data URIs (`{"type":"image_url",
"image_url":{"url":"data:<mime>;base64,…"}}` after the text part, the cloud
worker's shape). The webview never sends a file's bytes over IPC: a dropped
or picked file is registered by its path (`attachment_add`), a pasted image
once (`attachment_add_bytes`); the host answers a `token`, which
`agent_turn_start.images` names. The host checks, bounds and **holds the image
in memory** (at most 32 images and 64 MiB; the oldest go first; dropped on
sign-out; a token names one workspace and is used up by the turn that
starts with it, a refused start keeps it):

* **Types and limits**, enforced here and not only in the UI: PNG, JPEG,
  WebP and GIF, sniffed from the bytes (never the extension); a source over
  10 MiB is refused (`image_too_large`); an image over 2048 px on its longest
  side or 3.75 MB (what encodes to 5 MB of base64, under the providers' 5 MiB
  image limit) is shrunk (JPEG stays JPEG, any other becomes PNG, a GIF keeps
  its first frame; a PNG that stays over 3.75 MB is sent as JPEG; an image
  with transparent pixels is put on white and sent as PNG, #4087; one
  no quality brings under the limit is refused `image_too_large`); more than
  five in a turn is `too_many_images`; an unknown, sent or other-workspace
  token is `attachment_unknown`.
* **Confined reads.** A path is read through a workspace rooted at its
  parent folder (at the workspace itself when it is inside it, so `path_deny`
  applies) with the session deny list: credentials and the app's own data are
  refused `path_denied` wherever they are. The file is opened `O_NOFOLLOW`
  and must be a regular file.
* **Vision gate.** Images go only to a model the catalogue marks
  `supports_vision: true` (`ConfigurationModelItem`; one the catalogue does not
  describe does not count): the turn is refused `model_no_vision`, never
  sent without them, and the images stay attached so the person can choose
  another model (`model`) and send again. A model the person chose is checked
  before the local turn starts; the agent's own (or the thread's kept) model
  is known under the session, so its refusal comes after the start (the
  execution expires, no model request is made).
* **History and commit.** The commit's `user_message` gains `images:
  [{name, mime, bytes}]` (a server that does not know it ignores it); the
  bytes are not uploaded. `thread_history` turns carry `images: [{name, mime,
  bytes, thumbnail}]`, a JPEG thumbnail of at most 64 KiB as a data URI
  (`threads.sqlite`, schema 5). The session store keeps no image: a later
  turn (and a "Continue?" after the step limit) sees a note for it.
* **`read_file` on an image.** `read_file` on a PNG, JPEG, WebP or GIF
  returns `{kind: "image", path, mime, bytes, width, height}` and the image
  itself to a model that sees images (same bounds), and the same metadata
  with a `hint` ("this model cannot view images") to one that does not. Any
  other binary file answers `{kind: "binary", path, bytes, hint}`. Because
  chat completions' tool messages are text-only, the model request carries
  the image in a following user message named `tool_image`. The cloud
  executor's `read_file` must return the same result (the handoff contract).

A turn is held to the session it started under (the connected origin and
the sign-in; a token refresh keeps it): once the person signs out, signs
in again or connects to another deployment, every further request of the
turn is refused locally with `identity_changed`, so it is never committed
under another identity. `host_sign_out`, `host_wipe`, `host_sign_in` and a
`host_connect` to another deployment also cancel every running turn (it
ends `cancelled` → `done`, `committed: false`) and forget every workspace
session and kept turn: an earlier turn then answers `turn_unknown`.

**Plan mode** (#1225) is the session's permission profile, not a second
agent. `plan_mode: true` starts the turn in the `plan` profile: read-only
local tools, the index tools, the planner (`update_plan`, `start_step`,
`complete_step`, `get_plan_status`, `delete_plan`, offered to every turn)
and `exit_plan_mode {plan}` (Markdown, at most 16 KiB; offered only in
plan mode, and local-only: the cloud executor has no plan mode). No
writes, no `run_command` or `run_tests` (a remembered "always allow" for a
test runner does not apply; `read_output` stays) and no remote toolkits.
`exit_plan_mode` sends `plan_proposed {request_id, call_id, plan}`; it is
answered with
`approval_respond` `accept` or `decline` (with `feedback`), never by a rule
or a remembered choice, and "always" is never offered. On `accept` the
session switches to the `build` profile and the **same run** goes on: adk
2.2 resolves the toolsets again after every tool batch, so the model's next
step is offered every tool (remote toolkits included), and the host sends
`plan_accepted {call_id}` (the UI turns its plan switch off). The system
prompt was written for plan mode, so every later model step of the run
also carries a `## Environment (plan accepted)` system section that
replaces it: the environment gathered again in `build` (the sandbox line,
the write and command guidance, the tools offered now). The tool
answers `{accepted: true, message}`. Unless the model wrote a plan with
steps in this run (`update_plan`), the host copies the accepted Markdown
into the planner, replacing a previous turn's plan (done or not), and
`plan_updated` follows: a `# heading` is the title, each top-level list
item a step (nested items, fenced code and thematic breaks are not). On
`decline` the turn
stays in plan mode and the tool answers `{accepted: false, feedback?,
message}`; the model revises the plan. The turn's `hitl_exchanges` record
it as `kind: "plan_approval"`, `decision: "accept" | "decline"`, `value`
the feedback. The next turn starts in the profile its own `plan_mode` says.

**Bypass mode.** `bypass_approvals: true` starts the turn in the `bypass`
profile: the `build` tools, but a local tool call that a layer would ask
runs without the question. The rules engine answers it `allow` with
`source: "bypass"` and keeps the reason and rule of the layer that asked.
These still apply: the policy ceiling, every deny (a `forbidden` rule
included), a `PreToolUse` hook's ask, a remote toolkit's confirmation, an
MCP server's sign-in and the step limit's "Continue?" (an unattended
grant answers some of them: **Unattended turns**, below). `plan_mode` and
`bypass_approvals` together are refused with `invalid_request`. The
OS sandbox does not change: commands still cannot write `.git` or read
credentials, so a push goes through the `git_push` tool (asked outside
bypass mode; the policy's network switch and `command_deny` still
apply). A sub-agent of the turn in a task worktree runs in bypass mode too. The
session leaves bypass mode when the turn (or the sub-agent) ends.
`rules_explain` explains the rules without the mode. The UI
keeps the choice per folder and asks the person to confirm it once.

**Full auto** (ADR-0061 amendment of 2026-11-26, issue 3079). `full_auto:
true` (with `bypass_approvals` implied) starts the turn in the `full_auto`
profile: everything Bypass answers, and also the trusted folder's taint
gate (`source: "taint"`, the questions asked after the turn read outside
content). It does not answer its hard-deny list
(`libs/rust/local-tools/src/approvals/full_auto.rs`): a recursive delete
whose target is outside the folder, unresolvable (`$`, `~`, a backtick),
on another drive, or relative after a `cd`; a command naming a credential store, a shell profile or
the app's own settings; a keychain program; a command that turns an OS
protection off. These are asked as in Act mode, and declined at once in an
unattended turn. Everything Bypass leaves to the person (a hook's ask,
computer use, a browser purchase, an MCP sign-in) stays so. The commit's
`local_work.full_auto` records `{answered, asks: [{command, reason,
tainted, held}]}` (at most 50 asks, 300 bytes each); the HITL exchanges of
answered asks carry `source: "bypass"`. The start is refused with
`full_auto_forbidden` when the policy's `local_work_full_auto` is false or
the device's managed `local_work_full_auto` is forced false, and with
`invalid_request` together with `plan_mode`. A hand-off or a consult never
runs in Full auto (it starts from another agent's text), and a sub-agent in
a task worktree runs in Bypass; an agent the person addressed in the same
message keeps it. A resumed turn runs in Full auto only when unattended,
otherwise in Bypass. The session leaves the profile when the turn ends. The
UI never keeps the choice: it is the open thread's, confirmed every time;
plan mode ends it, and turning it off returns to Act.

| Command | Args | Returns |
|---------|------|---------|
| `full_auto_status` | `{}` | `{allowed}`: Local work is allowed and neither the policy nor the device's managed value forbids Full auto. The UI hides the mode when `false` |

**Waits** (ADR-0045 decision 3). No question waits forever. A rule's or a
hook's ask that nobody answers in 30 minutes is declined; a remote toolkit
confirmation in 15 minutes (the platform's approval lifetime); "Continue?"
in 10 minutes (the turn stops); a proposed plan in 30 minutes (declined);
an MCP sign-in in its own 10 minutes (the call fails). The card then
closes (`approval_closed`). Each entry of the commit's `hitl_exchanges`
carries `source`: `person` (the person answered), `grant` (an unattended
grant answered), `bypass` (bypass mode allowed a rule's ask) or `timeout`
(the default answered: the wait ran out; `decision` is then `timeout`, a
plan card's `decline`). A commit
carries at most 64 exchanges; past that, the `bypass` ones give way first.

**Unattended turns** (ADR-0045 decisions 1, 3 and 4; #1435, #1436).
`unattended` starts the turn with one grant, which the UI shows to the
person before the start:

```ts
{
  grant_id?: string,              // a UUID; the host makes one when absent
  continue_step_limit: boolean,   // "Continue?" at the step limit
  continue_tool_call_cap: boolean,// the 512 tool-call cap
  hook_asks: boolean,             // a PreToolUse hook's ask
  remote_confirmations: boolean,  // a remote toolkit confirmation
  chain?: { max_continuations?: number, max_spend?: number /* US dollars */, deadline_seconds?: number },
  goal_check?: boolean            // the run brief and goal check; absent = true
}
```

- The grant does not imply bypass mode. The rules' asks follow
  `bypass_approvals` as in a turn without a grant: without it the person
  answers them (or the wait declines them), with it they are allowed
  (`source: "bypass"`). Bypass mode is a separate opt-in; the grant never
  sets it, also not on a continuation (a continuation keeps the root
  turn's `bypass_approvals`). `plan_mode` with `unattended` is
  refused with `invalid_request`, and so is a grant id that is not a UUID,
  a deadline of 0 seconds, or a spend that is not more than 0. The host
  does not check the platform's maximums: the platform checks the grant
  (`422 unattended_grant_refused` with `field` and `reason`), and the error
  message names the limit, for example "The unattended run's deadline is
  higher than the platform allows." A continuation keeps the chain's stored
  limits; the platform ignores the limits it carries again. A refusal with
  the reason `disabled` (an administrator turned grants off) has its own
  code, `unattended_grants_off`, and the UI hides the "Run to completion"
  control on it. With grants off, the platform starts a turn whose grant
  only continues at the caps with no grant (no `unattended` in
  `LocalTurnStarted`): the host then runs it as a turn with no grant.
- The grant answers at once what it names. `hook_asks` allows a hook's
  ask of a call that the rules allow (`source: "grant"`); a rule's own ask
  stays the person's. `remote_confirmations` approves a remote
  confirmation; the retry carries `confirmation.source: "grant"`, and the
  platform records it as the grant's decision. `continue_step_limit`
  continues at the step limit (at most 3 times a turn, as a person's
  answer would), and each continue is an exchange with `source: "grant"`.
- Every other question goes to the person as in a turn without a grant:
  a card shows, and the person's answer is used (`source: "person"`). When
  nobody answers within the question's wait (**Waits**, above), its default
  answers (`source: "timeout"`): a hook's or a rule's ask is declined after
  30 minutes, a remote confirmation after 15 minutes
  (`confirmation_timeout`), "Continue?" stops the turn after 10 minutes, a
  plan is declined after 30 minutes, and an MCP sign-in fails after its
  own wait. In an unattended turn a question without a wait of its own
  gets 30 minutes, so the waits bound every turn of the chain. The policy
  ceiling, every deny, the OS sandbox and the run caps do not change.
- A sub-agent of the turn inherits the grant.
- **The chain.** The first turn is the chain's root. When a turn ends at
  the 512 tool-call cap with `continue_tool_call_cap`, or at the step limit
  after its third continue with `continue_step_limit`, the host waits for
  the commit to land and then starts the next turn in the same thread: the
  same agent, mode and grant, the prompt "Continue from where you stopped.",
  and `unattended.chain_root_execution_id` set to the root's execution id
  (the skills, command, images and "@" files of the first turn are not
  applied again). The finished turn then sends `turn_continued
  {next_turn_id, execution_id, continuation_index, chain_root_execution_id}`
  after its `done`, and the next turn's `status` `running` carries
  `continued_automatically: true`, `continuation_index` and `host_prompt`.
  The platform counts the chain and refuses a continuation past a limit
  (`409 chain_limit_reached`). The `done` of a turn the host continues
  carries `continuing: true`: the UI stays busy until `turn_continued` or
  `chain_ended`. The host waits for the commit of the finished turn (a slow
  commit does not end the chain), then gives the next turn 60 seconds to
  start. When it has not started by then, the host sends `chain_ended`
  `cancelled` itself, and a turn that starts later is cancelled at once (the
  platform's sweep records the chain as `cancelled` too). A start that
  succeeded first continues the chain.
- **The end.** The chain's last turn sends `chain_ended {outcome, limit?, message?}`
  after its `done`: `completed` (the agent answered), `failed` (the turn
  failed, its commit did not land, or the platform refused the next turn),
  `waiting` (it stopped at a cap the grant does not cover: the person can
  click **Continue**), `limit_reached` (a chain limit refused the next turn;
  `limit` names it: `continuations`, `spend` or `deadline`) or `cancelled`
  (the turn was cancelled, or the next turn did not start in time). The commit of a turn the host does not continue carries
  the same outcome as `chain_outcome` (not for `limit_reached`, which the
  platform decides, nor for a cancelled turn, which commits nothing).
- Each unattended turn's first `status` `running` carries `unattended`:
  the grant's switches (with `goal_check`), `grant_id` and, when the
  platform answers them, the chain's effective limits (`chain`). A turn the
  host started carries its `host_prompt` (the text the model got) and
  `continuation_kind`.
- **Link kinds.** Each continuation's local turn start carries
  `unattended.kind`: `step_limit`, `tool_call_cap`, `goal_not_met` or
  `resume` (below); so does its `turn_continued` (`kind`).
- **Resume after restart** (ADR-0045 decision 7, #1438). The host keeps one
  resume record per running turn in `threads.sqlite` (table
  `resume_turns`, one row per workspace): the thread, the workspace, the
  agent, the mode, the grant (with `goal_check`), the chain root, the
  continuation index, the link kind, the run brief, the last goal check,
  the goal check's transcript excerpt of the chain's turns so far (at most
  32 KiB, newest kept) and the last committed execution. It writes the record when the turn starts,
  updates it at each commit that continues the chain, and deletes it when
  the chain ends (or the turn is cancelled, or the next turn does not start
  in time). A record survives only when the app stops while the turn runs.
  About 5 seconds after the next start, for the signed-in account, then
  again while a record of the account waits (30 s, 1 min, 2 min, 4 min,
  then every 5 minutes) and after each sign-in:
  - A record past its chain's deadline (the platform's `chain.deadline_seconds`,
    else the grant's, else 12 hours from the chain's start) is deleted.
  - An unattended record (a grant the platform admitted) continues the chain
    by itself: a turn with link kind `resume`, the next continuation index,
    the same chain root and the text "Continue from where you stopped."
    with the stored brief and last check (the `goal_not_met` text form).
    The chain's goal state gets the stored transcript back, so the goal
    check after the restart reads the turns from before it too.
    A brief still pending is asked for again (at most 20 seconds). The old
    turn sends `turn_continued` with `kind: "resume"` and
    `resumed_after_restart: true`; the new turn's `status` `running` carries
    `continuation_kind: "resume"`. When the platform refuses it (409
    `chain_limit_reached` or `chain_ended`, 422 `unattended_grant_refused`
    with grants turned off too, 404 `chain_not_found`), the record is
    deleted and the old turn sends `chain_ended` (`limit_reached` or
    `failed`). Any other failure (a 401 before the sign-in, a 429 or 5xx,
    no network, the workspace busy) keeps the record for the next try, and
    the turn is offered as below meanwhile (`resume_offered` once).
  - Any other record (an attended turn) starts nothing: the old turn sends
    `resume_offered` (once), and `thread_history` marks the turn
    `resumable`. The UI shows **Continue** under it, which calls
    `agent_turn_resume`.
  An open thread page follows these: a `turn_continued` of kind `resume`
  on one of its recorded turns makes the new turn its live turn, a
  `resume_offered` shows **Continue**, and a turn continued either way
  offers Continue no more.
- **Run brief and goal check** (ADR-0045 decision 11; #1564). With
  `goal_check` (absent = on) the chain's first turn asks the platform for
  the run brief in the background (`POST run_brief`, with the person's
  message): the turn never waits for it. When it answers, the first turn
  sends `run_brief {turn_id, chain_root_execution_id, state: "ready" |
  "failed" | "off" | "none", brief?}` (`brief`: `{goal, done_when: {id,
  text}[], constraints: string[], assumptions: string[], ambiguity: "low" |
  "medium" | "high"}`, only when `ready`). The host keeps the brief for the
  chain. With a ready brief every continuation's text (the step limit's
  continues within a turn, and the chain's `step_limit` and
  `tool_call_cap` turns) is "Continue from where you stopped." followed by
  a `<run_brief>` block: the goal, the conditions not met yet and the last
  check's reason. When a turn would end the chain `completed` and the brief
  has conditions (or is still being written, or failed), its `done`
  carries `continuing: true` and the host, before the commit, waits for the
  brief (at most 20 seconds) and sends the platform the chain's transcript
  excerpt (`POST run_check`: the person's message, each turn's short tool
  call lines and answer, at most 32 KiB, newest kept). It then sends
  `goal_checked {turn_id, outcome: "met" | "not_met" | "blocked" |
  "not_checked", conditions: {id, text, verdict: "met" | "not_met" |
  "impossible", reason}[], met, total, reason?}`, before `turn_continued`
  or `chain_ended`: `met` and `not_checked` (the brief failed or came too
  late, or the check failed) end the chain `completed`, `blocked` ends it
  `failed`, and `not_met` starts the next turn (kind `goal_not_met`) from
  the platform's continuation text; a chain limit then ends it
  `limit_reached` as for any continuation. `chain_ended` then carries
  `goal: {outcome, met, total, reason?}`. A brief that is `off` or `none`,
  or `ready` with no conditions, ends the chain as before (no
  `goal_checked`, no `goal`).

**Sub-agents** (#1226). Every workspace turn, plan mode included, is
offered the runtime's sub-agent tools (`elitea-agent-runtime`
`subagents`, the `elitea_subagents` toolset; a remote tool may not take
their names): `spawn_agent {task, label?, max_steps?}` starts a read-only
child and returns `{agent_id, status: "running"}` at once, `send_input
{agent_id, message}` continues one, `wait_agent {agent_ids?, timeout_seconds?}`
returns `{results: [{agent_id, status, result?, steps, input_tokens,
output_tokens, error?}]}` once all settled or at the timeout (default 300 s,
at most 900; no `agent_ids`: every child still running, else every one the
turn started, so a spawn and a wait can share one round of calls), and `close_agent {agent_id}` stops one. A child has a fresh
context (the task only, under the environment section and the workspace's
AGENTS.md, never the agent's instructions or the conversation), the
read-only local tools and the index tools (no writes, commands, remote
toolkits, `exit_plan_mode` or sub-agent tools), at most 30 model steps
unless the task asks for up to 60, and 60k cumulative input tokens: past
either it stops with `budget_exhausted` and what it had. At most 4 run at
once and 12 start in one turn; a refusal is a tool result the model reads.
A child calls `/llm` with the turn's execution id (the turn's spend, under
the gateway's budget), quiet: its text reaches the UI as `subagent_event`s,
not as the turn's `text_delta`. Its tool calls are in the commit's
`tool_calls`, after the `spawn_agent` call, each carrying
`parent_agent_call_id` (the `spawn_agent` call id), `parent_agent_name`
(the label, else the agent id), `parent_agent_path`
(`[{name, call_id, sibling_ordinal}]`) and `sibling_ordinal`, the shape the
cloud writes for a nested agent's calls; they count toward the 512-call
cap. An approval a child's read needs (a workspace rule that asks) is the
turn's own prompt. The turn's end, its cancel and a cloud handoff stop
every child (`subagent_finished` `cancelled`); none outlives the turn.

`spawn_agent` also takes the runtime's `profile` and `context` brief
(#1614, #1827; `d0/brief.rs`). `subagent_started` adds `profile_digest`
(always), `display_name` and `avatar` (when the profile names them; the
display name is the `label` when none is given), and `brief_digest` and
`brief_refs` (`{message_ids, attachments, memory_entries, facts}`; a
non-empty brief only). `message_ids` are the quoted messages' chat message
uuids (the `question_id` of the turn, the group's uuid), not the short
`m-…` ids the model saw (#1908). It never carries the soul, a quote or a fact. A
brief is checked against what the agent saw. An excerpt must quote a
message of the model's last request, by the id on its `[message m-…]`
line. The person's message carries that line (the id of the turn's
`question_id`), and so does each user-role message of a session seeded
from the server (the group's uuid), with the text after it neutralized
(steering messages are neutralized too). An attachment must be one of the
turn's images, which the message names as `[Attachment att-…: "name"]` in
a second text part. A memory entry is always refused (no `recall` on the
desktop). A refusal is the `spawn_agent` result.

**Nested agents** (#1239). An agent tool of the agent (an `application`
tool whose agent is not a pipeline) is offered as one tool named after it,
`{task}` (at most 8000 characters), and runs in the cloud as a child turn:
`startLocalChildTurn` under the turn's execution id (one idempotency key per
call, so a retry never starts a second child), then `readLocalChildTurn`
until it settles. The child is a hidden conversation of the person's,
under their own grants; its tools and its spend are the cloud's. Its lane
reuses the sub-agent events, `agent_id` `cloud_<n>`: `subagent_started`
(`label` the agent's name), then `subagent_finished` with its answer, at
most 8 KiB, and the token usage the gateway logged for it. A pause of the
child that is an approve/reject question is the turn's `approval_request`
(the remote toolkit card); the answer resumes the child through
`continueChatExecution`, and any other pause, a sign-in or the output limit
ends the call with the child's conversation linked, to finish on the web.
The turn's end or cancel stops the child (`cancelChatExecution`), also
when it lands while the child's start is still in flight: the start runs to
its answer and the child it names is stopped. At most 12 start in one turn;
plan mode does not offer them; a nested pipeline is still refused
(`nested_agents_unsupported`), and so is an agent that is a pipeline
(`pipeline_unsupported`: the webview never sends one here, it offers "Run
in cloud" instead and starts the pipeline as a cloud chat).

**Decline with feedback** (#1225). A call the person denies (a local tool's
approval or a remote toolkit's confirmation) answers the model with a typed
failure: the usual `{status: "error", code, message}` plus `ok: false` and
`error: {code: "declined_by_person", message, feedback?}`, where `feedback`
is what the person wrote (`deny_with_feedback`), in their own words. The
model reads it and adjusts its next step; the turn goes on. The turn's
`hitl_exchanges` record the denial (`decision: "reject"`) with the feedback
as `value`. A rule's or the policy's refusal is not a person's and keeps
its own shape.

**Model per turn** (issue 1228). `model` runs the turn on another chat
model of the project than the agent's (`reasoning_effort` with it, for a
model whose catalogue row says `supports_reasoning`), and keeps it as the
thread's model: a later turn without `model` runs on it too, across
restarts (the session's state, `elitea.model.v1`; a cancelled turn's choice
is dropped with the turn, while a trim of the session's oldest turns and a
re-seed from the server keep it). Choosing the agent's own model without an
effort of its own goes back to the agent's model. The choice drives the
turn's model requests only — the model name and effort `/llm` gets, the
edit tools (`EditProfile` by model name) and the context limits (another
model's from the catalogue; an effort chosen for the agent's own model
keeps the version's frozen ones) — and never changes the agent version on
the server; the agent's `max_tokens` is cut to the chosen model's
`max_output_tokens`. A reasoning effort goes to `/llm` without a
temperature (the gateway refuses the two together); for a chosen model
whose catalogue row says `supports_reasoning: false` the effort is not
sent at all and the agent's temperature is (a catalogue that cannot answer:
as chosen). It is checked before the local turn starts,
against the project's chat models (`GET /configurations/models/{project_id}?section=llm&include_shared=true`,
on the turn's credentials, kept a minute): a model the catalogue does not
list is refused `model_unavailable`; when the catalogue cannot answer the
choice goes to the gateway, which governs every request (a model the
project may not use fails the turn with `model_gateway.forbidden`, shown
and committed as a failed turn). The thread's kept choice is checked the
same way when a turn names no `model`: one the catalogue no longer lists is
dropped (cleared from the session) and the turn runs on the agent's model,
with a `status` `starting` `message` that says so and `running`'s
`model.chosen: false` — the turn is not refused. A refused choice
(`model_pinned`, `model_override_disabled`, `model_unavailable`) says
nothing about the agent version: the version the session keeps stays kept
and is not read again. An agent version whose `llm_settings` has
`pin_model: true` refuses any other model with `model_pinned`, and a
workspace whose settings say `allow_model_override: false` refuses it with
`model_override_disabled` (a kept choice is then not applied: the turn runs
on the agent's model). The model a turn ran on is on its `status`
`running` event (`model`) and in the commit (`assistant_message.model_name`,
client contract 1.17).

**Model per agent** (#3145). `agent_models` is the person's model choice
for each agent of the thread, by its application id (at most 64; each
checked like `model`). A start without `model` runs its agent on that
agent's entry, and the host keeps it in that agent's session as it keeps
`model` (with two or more agents each agent has its own session, so each
keeps its own choice; with one agent it is the thread's). A later local
agent of the message, a routed one or a hand-off's receiver, runs on its
own entry too (`FloorNext.agent_models`); without one it runs on its kept
choice, else its own model. A cloud agent never takes one (it runs its own
version's model). The UI sends the entries chosen since the thread's page
opened with each message, so an agent that only answers through the floor
gets its choice; a choice an agent already ran on is not sent again (its
session keeps it, and the host re-checks it there). Choosing the agent's own
model puts the agent back on it, as with `model`.

**Reasoning** (issue 1228). A model's reasoning streams as `thinking_delta`
events (a `thinking_end` closes each block) and each model step's reasoning
is committed as one `thinking_steps` entry in the runtime's shape (`type:
"ChatGeneration"`, `thinking` cut at 32 KiB, `timestamp_start`,
`timestamp_finish`, `message.response_metadata.model_name`; at most 512
steps and 2 MiB in all, the rest is not committed), so the web app shows it
on the answer (`listMessageTraces`); once a step does not fit the 2 MiB, no
later step is committed (no gaps), and a cut step ends in `…` within its
32 KiB. The thread history keeps at most 1 MiB of a turn's `thinking_delta`
text, a budget of its own beside the turn's 4 MiB of events: past it the
reasoning is not stored (each `thinking_end` still is), and the turn is not
marked `events_truncated` for it. The session keeps it as the step's
`Part::Thinking`; it is sent back to the provider only for a family that
requires it (`openai_compatible: false` in the catalogue: signed blocks on
the Anthropic route, which does not exist yet, issue 1227), never on the
OpenAI-compatible chat route. Reasoning text is stored only in the server
transcript, the thread history and the session (the same owner-only files)
and never logged.

**Several agents in a thread** (ADR-0050 decision 7f, #1806; `src/d0/floor.rs`).
A thread may hold several agent participants. `addressed_to` is the agent
participants a message names ("@Name"), in the text's order (at most 16,
no repeats; client-core `addressedTo`); the UI starts the turn on the first
of them. The host sends it to `startLocalTurn` as it is: only the agents
the message names address it. The composer's agent is the start's
`participant_id`, the sticky target, and never an address (ADR-0050
decision 7c, #1804, #1917): a message that names no agent goes out with no
`addressed_to`. Main routes the message by the conversation's floor and
answers the order (`floor: {question_id, position, targets, agents:
{participant_id, name, executor}[]}`) and the answering agent's `executor`.
Under `lead`, Main routes an unaddressed message to the lead, whichever
agent the composer shows. A turn the host continues by itself (an
unattended chain's next turn, a resumed chain, ADR-0045) is the same
agent's work, not a new message: in a thread of several agents the host
addresses it to the agent it continues (`addressed_to: [participant_id]`),
so a lead thread's chain stays on its agent.

- **The UI starts the message on the routed agent** (#1917). The UI reads
  the thread (its agents and `meta.floor`) and starts a message on the
  agent Main will route it to, with that agent's `participant_id`,
  `application_id`, `version_id` and `cloud_agent`: the first agent the
  message names, else the thread's lead (`meta.floor.policy: lead`), else
  the composer's agent (client-core `firstAnswerer`, #1932). The host
  answers on that participant when it is one of `application_id` on
  `version_id` (or unpinned), not on another participant of the same
  version (#1927). An unpinned agent (no `version_id` in its mapping) runs
  its agent's default version, which the UI reads before the start (#1926).
  The UI keeps the thread's agents and lead for 30 seconds per thread, and
  reads them again after a send that added agents (#1928). Above the
  composer it names a cloud lead, which gets only the message's text, and a
  local agent to address instead (#1929).
  A cloud lead's turn takes none of the composer's sticky modes (plan mode,
  bypass, model choice, "Run to completion" grant). The host refuses, before
  any agent runs, a start Main routed to another agent anyway (the lead
  changed after the UI read the thread): `floor_routed_elsewhere`. The UI
  then reads the thread again and sends the message once more, on the agent
  it now routes to; a retry's own refusal (a reroute, or a grant the
  platform turned off) is handled the same way, at most twice (#1931). Main
  routes the message inside the start's transaction, before it recalls
  memories for the turn (#1888). The host never runs an agent Main did not
  route to. A
  start whose agent runs elsewhere than `cloud_agent` said is refused with
  `agent_executor_changed`.

- **The order.** When the message has a next agent, the turn's `done`
  carries `continuing: true` and `floor_next {participant_id, agent_name,
  position}`. Once the commit lands, the host starts that agent's turn
  itself (`floor_turn {question_id, position}`, user text "The person's
  message above is addressed to you as well. Answer it."), one at a time,
  on the participant Main named (`participant_id`) and, for an unpinned
  one, on its agent's default version (#1926, #1927),
  and the finished turn sends `turn_continued` with `kind: "floor"`,
  `participant_id`, `agent_name` and `executor`. When it does not start
  (a newer message superseded it, `floor_turn_superseded`; Main refused it,
  `floor_turn_refused`; or the commit did not land, `commit_failed`, also
  when the commit job panicked, #1886), the finished turn sends
  `floor_stopped {code, message}` instead. A later agent's `done` names the
  person's message in `message_ids[0]` (the first turn's `question_id`),
  not a question of its own (#1887). A turn's
  `status` `running` carries `floor {position, targets, participant_id,
  agent_name, executor}`. A later agent's turn is never unattended; an
  unattended turn's chain does not follow the floor.
- **Local and cloud agents.** An agent participant runs where its mapping
  says (`entity_settings.executor`). `local` (the default) runs here, with
  the workspace and its `AGENTS.md` and `SOUL.md`. `cloud` (`cloud_agent:
  true` on the first turn) runs in the cloud: the host relays the
  conversation's text (its newest 50 messages, each under its author's
  name, oldest dropped first to stay under 120 KiB) and the turn's prompt as
  a child turn of the agent's own version (`startLocalChildTurn`), never the
  workspace, its files or the thread's tools, and commits the answer (Main
  marks it `executed_by: cloud`; at most 512 KiB of the answer, and one
  cut there ends with a note that says so, #1889). A cloud agent's turn refuses `plan_mode`,
  `unattended`, `compact`, `model`, `command`, `mentions`, `skills` and
  `images` before any request (`cloud_agent_text_only`).
- **Sessions.** With two or more agents in the thread, each agent keeps a
  session of its own (**Agent session memory**: the key adds the agent's
  participant id), seeded from the server with that agent as the reader.
  Take-back reseeds and thread deletes cover every agent's session.
- **Watching and stepping in** (ADR-0061 decision 2c, #3058;
  `src/d0/exchange.rs`). An exchange is one person's message and every agent
  turn that follows from it. The host keeps its queue; the UI never computes
  the order. `status` `running`'s `floor` carries `exchange`, the
  participant ids still queued after this turn (skips removed), the strip's
  "Next". `agent_exchange_stop` cancels the exchange's running turn and
  starts no later agent of the message: the turn that ran last says
  `floor_stopped` with `code: "stopped_by_person"` and `message: "You stopped
  the exchange."`, once (after its `done`; a Stop too late to cancel the run
  is honoured at the commit or the next start). `agent_exchange_skip` drops
  one queued agent: it answers `{remaining}` and sends an `exchange` event
  `{remaining}` on the exchange's current turn, and the host then starts the
  next agent not skipped, at its own position (Main admits any later
  position whose target matches). When every agent left was skipped, the
  turn says `floor_stopped` `skipped_by_person` with "You skipped the
  remaining agents." The queue also holds the hand-offs Main queued (below):
  `status` `running`'s `floor.queue` and the `exchange` event's `queue` list
  every queued item as `{participant_id, hand_id?}`, and their `hands` only
  the queued hand-offs, `{participant_id, hand_id}` (`exchange` and
  `remaining` stay the participant ids). A Stop or a Skip of a queued
  hand-off is also recorded by Main (`skipLocalFloorHands`, `code`
  `stopped_by_person` or `skipped_by_person`). An exchange runs at most 30
  minutes from its first turn: past it no later turn starts, its queued
  hand-offs are skipped, and the turn that ran last says `floor_stopped`
  `{code: "exchange_timed_out", message: "The exchange stopped after 30
  minutes. Send a new message to go on."}`.
- **Hand-offs** (ADR-0061 decision 3d, #3064; `src/d0/hand_floor.rs`). A
  LOCAL agent's turn in a thread with another agent is offered `hand_floor`
  (the cloud worker's tool: the same name, description, schema and argument
  check, `elitea_agent_runtime::hand_floor`), plan mode included; never a
  cloud member's turn (cloud members are leaves) nor an unattended run. A
  checked call goes to `handLocalFloor` with the message's local consult
  pairs (`consults`); Main's answer is the tool's result, and every failure
  is a tool result. A successful call sends `floor_handed` `{from,
  from_name, to: [{participant_id, name, hand_id}], message_excerpt}` (≤ 280
  characters) on the handing turn, whose closing `agent_state` frame (an
  event of its own, sent with its `done`, before the receiver's
  `turn_continued`) is `{state: "waiting", activity: {waiting_on: "agent",
  peer_participant_id, handoff_to}}`. A loop guard's stop sends `floor_stopped` `{code:
  "agent_hops" | "consecutive_turns" | "pair_exchanges", message, guard:
  true}` (Main's stop text) and nothing more starts. After the handing turn's
  commit lands, and after any routed agent still to answer, the host starts
  the queued hand-offs one at a time in Main's order: `done.floor_next`
  carries `hand_id`, and `turn_continued` `{kind: "hand", next_turn_id,
  execution_id, participant_id, agent_name, executor, hand_id,
  from_participant_id}`. The receiver's start sends `floor_turn {question_id,
  hand_id}`; its model reads Main's `hand_off.user_input` verbatim (the host
  never frames it). A handed turn never runs in Bypass or unattended, keeps
  the message's plan mode, and starts behind the taint gate (a host command
  in a trusted folder is asked; Bypass never answers it); its
  `approval_request` names the asking agent (`participant_id`, on every
  turn whose agent is known). A cloud receiver gets the conversation's text
  and the framed message, never the workspace. `status` `running`'s `floor`
  on a handed turn is `{position: 0, hand_id, from_participant_id,
  from_name, participant_id, agent_name, executor, exchange, queue, hands}`,
  beside `continued_automatically: true`, `continuation_kind: "hand"` and
  `host_prompt` (the handing agent's message): the host started it, so
  history never shows its model input as the person's prompt. A handing
  turn that fails, is cancelled, goes to the cloud or is not saved, or a
  hand-off whose start is refused, starts none of the hand-offs still
  queued: Main records them `stopped_by_person` and the turn sends an
  `exchange` event with the emptied queue.
- **Local consults** (ADR-0061 decisions 3e/3f, #3065; `src/d0/consult.rs`).
  In a thread with other agents, a local agent's nested-agent
  (`application`) tool call runs the callee on this computer when the
  desktop may run it (not a pipeline, no withheld secret, no project MCP
  server; checked once per turn), whether it is a thread member (its
  application is a `floor.agents[].application_id`) or another nested agent
  of the caller's version (a member whose executor is `cloud` is always
  consulted in the cloud, never with the folder). The callee runs in the caller's session (its
  folder, sandbox, rules, approvals and checkpoint, on the caller's model,
  quiet), with the caller's local and index tools and the caller's remote
  tools its definition also names (toolkit type and tool name); never
  `hand_floor`, a nested agent, a sub-agent, the browser or the computer.
  The taint gate closes before it runs, and Bypass never carries into it
  (the session runs it in Build). Its answer is the tool result, framed as
  another agent's text (`agent_reply` block under the thread's nonce). A
  callee the desktop may not run is a cloud child turn as before; its
  `subagent_started` carries `executor: "cloud"`. A turn runs at most 3
  consults and a message 8; past them the call is refused as a tool result
  (`consult_limit`). The caller's turn sends `consult_started` `{caller,
  callee, callee_name, question_excerpt, local}` and `consult_finished`
  `{caller, callee, callee_name, reply_excerpt, ok, local}` (excerpts ≤ 280
  characters; `callee` is `null` for a nested agent that is no thread
  member), and its avatar waits on the callee (`waiting_on: "agent"`,
  `peer_participant_id`). A thread member's local consult is recorded in the
  commit's `consults` (`{participant_id, question ≤ 32 KiB, reply ≤ 16
  KiB}`, at most 3) and goes with the next `handLocalFloor` as a `{from, to}`
  pair. A thread of one agent keeps the cloud child turns unchanged.

**Remote tools.** A credentialed toolkit (`remote_toolkit`) and a platform
MCP server (`platform_mcp`, `mcp_elitea_internal_*`, when the resolved
definition gives it a `toolkit_ref`; issue 1231) are the same kind of tool to
the model: each selected tool is one tool named `<toolkit>_<tool>`, and a
toolkit or server with every tool selected (`all_tools`) is one tool
`<toolkit>_call` that takes `tool_name` and `arguments`. Every call goes to
`executeRemoteToolkitTool` (a platform server's tools go to `executePlatformMcpTool`, which has no toolkit id) with
its own `Idempotency-Key`, reused on each of its retries; the desktop never
connects to an MCP server itself and holds no credential of one.

**MCP sign-in.** A remote tool whose MCP server needs the person's sign-in
answers 409 `mcp_authorization_required`. The host then asks
`approval_request {kind: "mcp_authorization", call_id, tool, toolkit, title:
"<toolkit> needs your sign-in", detail, server_url, authorize_path?, reason:
"", can_remember: false}`: `server_url` is the server's address (http(s),
without credentials, query or fragment), `authorize_path` the web app page
that signs in to that toolkit (`/app/<project>/mcps/all/<toolkit>` for an MCP
toolkit, `/app/<project>/toolkits/all/<toolkit>` otherwise; absent for a
platform server), which the UI opens in the system browser. Nothing else of
the 409 (the server's OAuth metadata, its `WWW-Authenticate`, the call's
arguments) reaches an event, a log line, the model or the commit, and no
token ever reaches the desktop: the browser signs in against the platform.
Answer `continue` (or `allow_once`) once signed in: the host sends the same
tool call again as a new call (a new `Idempotency-Key`, with the
`authorization_retry.mcp_authorization_reference` the 409 named, when it named
one). `cancel` (or `deny`), no answer within 10 minutes, or a second
`mcp_authorization_required` end that tool call only, as a failed tool step
the model reads (`authorization_cancelled`, `authorization_timeout`,
`authorization_required`); the turn goes on. The UI shows the question as a
card in the transcript and drops it when the call's `tool_result` arrives.
The commit's `hitl_exchanges` hold it as kind `mcp_authorization`. At the
10-minute wait the host closes the question itself: `approval_closed
{request_id, reason: "timeout"}`, an exchange with `decision: "timeout"`, and
a late `continue` answers `approval_closed`. Whether the page is the MCP
page is the platform's word: the 409's `authorization_required.toolkit_type`
(`mcp` or `mcp_*`) when it names this toolkit, else the definition's `type`.

A platform MCP server's definition entry (client contract 1.16) names its
tools (`tools: [{name, description}]`): its one generic `<toolkit>_call` tool
lists them in its description (names, and descriptions up to 6 KiB in all)
and as the `tool_name` enum; when the guardrails blocked some, the platform
lists the remaining ones in `selected_tools` and each becomes its own tool
with its own description.

The edit tools follow the agent's model (#1214): a model named `gpt-5*`,
`*codex*`, `o3*` or `o4*` is offered `write_file` and `apply_patch`
described as the Codex `*** Begin Patch` envelope; every other model
`write_file`, `edit_file`, `multi_edit` and `apply_patch` (described as a
unified diff first). The agent's `version_details.meta.edit_format`
(`"auto"`, `"str_replace"`, `"patch"`) overrides the model. Tool names never
change, and `apply_patch` accepts both formats whatever its description.

`compact: true` (the composer's `/compact`) compacts the session's context
at the turn's first model call, whatever its size (**Context window**,
below).

`mentions` are the workspace-relative paths the person referenced with "@"
(a folder may end with `/`; at most 50). Each must resolve inside the
workspace, exist as a file or folder (not a symlink), not match
`path_deny` and hold no line break or other control character in its name,
else the start is refused with `invalid_request` before any request. The checked paths are added to the user message, deduplicated, as

```text
<prompt>

Files the user referenced:
- src/main.rs
- docs/
```

and that message is what the turn starts, runs and commits with. File
contents are never inlined: the agent reads them with its own tools.

**Skills.** `skills` are skills the person picked in the composer's "/"
menu, by name (the UI sends the skill its message starts with as
`/<name>`; the prompt itself is sent as typed). Only the agent version's
own skills can be picked, as with the web chat's `~skill`: each name is
matched, ignoring case and surrounding blanks, against the `skills` of the
resolved version (or equals a skill's frozen `id`), so the skill is read
server-side, under the person's own permissions, with the definition.
At most 5 names, each non-blank, at most 256 bytes and without control
characters, else `invalid_request` before any request. A name the version
has no skill with instructions for is refused with `skill_unknown`, and
more than 64 KiB of picked skill text together with `skill_too_large`
(refused, not cut). Whether or not a skill is picked, **every** skill of
the version goes through the runtime's own instruction admission
(`instruction_authority::check_skills`: each snapshot's `id`, `scope` and
`revision` present and within bounds, `revision` the SHA-256 of the
instructions, no two skills under one name, the catalogue's bounds; then
`InstructionPlan::admit` with the project context): a skill it refuses
fails the start with `skill_invalid`, naming the skill. All of these after
the definition is read and before the turn is started on the platform
(the runtime loads every attached skill, so such a turn could not run).
The picked skills go in the turn's host context message (**Prompt
layout**, below), after the environment's volatile part and before the
memory recall, as one `## Skill for this turn` section with one
`<invoked_skill nonce="…" name="…">` block per skill, ending with
`## End of skill instructions`; the name is escaped as an attribute value
and the text is framed as AGENTS.md text is (below). Every attached skill
also stays in the runtime's catalogue, for `load_skill`, as before.

**Project skills.** A `skills` entry `{source: "project", id}` is one of
the bound project's own skills (the menu's "Project skills": `listSkills`,
less the names the version carries), by its id (a GUID; a number or any other text is
refused with `invalid_request`). The host never takes its text
from the UI: after the version is read and before the turn is started, it
reads the skill itself under the person's token (all picked ids at once,
an id picked twice read once)
(`GET /api/v2/elitea_core/skill/prompt_lib/{project_id}/{id}`, `getSkill`:
the `base` version's `name` and `instructions`); one the person cannot read
(`403`, `404`) or without instructions is refused with `skill_unknown`.
It is admitted with the runtime's own bounds
(`instruction_authority::check_skills`, as a `project:<project_id>`
snapshot whose revision is the digest of what was read), else
`skill_invalid`, and applied exactly like a picked version skill (one more
`<invoked_skill>` block, after the version's picks; one with a picked
version skill's name is not applied twice). It counts toward the same
limits: at most 5 picks of both kinds together (`invalid_request`, before
any request; the message says how many to remove) and 64 KiB of skill text
together, the thread's pinned skills included (`skill_too_large`, refused,
not cut). A skill that is only pinned to the thread does not count toward
the 5 picks (#4090). It is **not** added to the runtime's `load_skill`
catalogue: that stays the version's. The cloud web chat's `~` menu still
offers only the version's skills.

**Custom commands.** `command` is a custom command the person picked in
the "/" menu (`commands_list`): `name` as listed (`name`, or `folder:name`
for a file in a sub-folder; lowercase letters, digits, `-` and `_`, else
`invalid_request`) and the `arguments` they typed after it (at most
16 KiB, no control character but newlines and tabs). The host never takes
the template from the UI: at the start, before any request, it reads the
command again the way `commands_list` does (so an edit since the menu was
listed applies; a command gone, symlinked or denied by now is refused with
`command_unknown`, never replaced by a same-named one further down; only
the files that could be that name are read) and expands it: `$ARGUMENTS` becomes all of the
arguments, `$1`…`$9` their shell-split words (empty when absent), in one
pass, and nothing else is expanded. The turn's `prompt` is then the
literal `/<name> <arguments>`, whatever the UI sent: the thread history,
the local turn's start (`user_input`) and its commit keep that, with the
"@" list under it. Only the model's message is the expansion:

```text
## Command /<name> (from the workspace, .claude/commands/<name>.md)
<preamble: the template ranks like AGENTS.md; the agent's instructions, the
environment and a picked skill outrank it; it grants no tools, model,
commands or approvals; where the block ends>

<command_template nonce="N" path=".claude/commands/<name>.md">
<the expanded template, framed as AGENTS.md text is>
</command_template nonce="N">

Arguments: <the arguments as typed>
```

followed by the "@" list. Reads are confined like AGENTS.md's: a
workspace file goes through the confined workspace (`O_NOFOLLOW`, a
symlinked file or folder is not read, `path_deny` and the session's deny
list are honoured, and a folder's names are read from the folder opened
without following any symlink); the person's folder, its sub-folders and its files are
opened without following a symlink and must be the person's own and
writable by no one else. At most 200 commands, 16 KiB per file, UTF-8.
Front matter (a `---` block at the top, flat `key: value` lines): only
`description` (at most 200 characters; else the template's first line)
and `argument-hint` are read. Every other key (Claude Code's
`allowed-tools`, `model`, …), `!` shell lines and `@file` includes are
ignored on purpose and stay plain text: a repository can never grant
tools, pick the model, run a command or change the approvals through a
command file. Command names and files are local: the server conversation
(and so the cloud handoff, and a session re-seeded from it) holds only the
literal `/<name> <arguments>`, not the expansion; the local session that
ran the turn keeps the expansion.

**Precedence.** The system instructions are in the order of their
authority, and each framed section's preamble says so: the agent's own
instructions first; then the picked skill, which they outrank and which
outranks AGENTS.md; then AGENTS.md, which both outrank (a nested
AGENTS.md is more specific than the root one); then the memory splice.

**AGENTS.md.** At every turn start (plan mode included) the host reads the
workspace's root `AGENTS.md` (name matched case-insensitively; an exact
`AGENTS.md` wins over another spelling in the same folder) and, for each
mention, the `AGENTS.md` of every folder between it and the root, nearest
first, deduplicated. Reads go through the confined workspace: a symlinked
file or folder is not read and a `path_deny` match is refused. All files
together are capped at 32 KiB; a cut file ends with a truncation note and
files past the cap are skipped. In a folder that is not a git work tree,
when the root has no `AGENTS.md`, the root's `README.md`, else `README.txt`,
else `NOTES.md` is read in its place (same matching, confinement and cap); a
nested folder's README never is, and neither is a git repository's.
They end the system instructions, after
the agent's own instructions and the environment section (which outrank
them, as does any picked skill, as the section's preamble says), as one
`## Project instructions` section with one
`<agents_md nonce="…" path="…">` block per file. The path is escaped as an
attribute value (`&`, `"`, `<`, `>` and control characters as entities).
Edits apply from the next turn.

**Respect project instructions** (issue 3130; named "Respect AGENTS.md"
before the fallback, the stored setting and the command are unchanged).
Whether a thread applies the project
instructions (the AGENTS.md files or the root's fallback, and the root `SOUL.md`) is the thread's
own setting, kept by the host in `threads.sqlite` (`thread_settings`,
schema 7), on unless the person turned it off (`thread_respect_agents_md_set`).
The host reads it at every turn start, beside the files (a read that fails
refuses the turn, `not_signed_in` or `storage`: never a silent fallback to
on): off, the turn's
system instructions, its sub-agents' and its local consults' carry none of
the section, so a change made while a turn runs applies from the next turn.
Hand-offs and later agents of a message are turns of their own and read it
too. Either way the `running` status names the files found
(`project_instructions`) with `project_instructions_applied`, and the commit's
`local_work.project_instructions` records `{applied, files}` (contract 1.70).
A local consult's callee gets the section after its own instructions when the
thread respects it. A choice made before a thread exists is held by the
shell and set by the send that creates the thread, before its first
`agent_turn_start`.

**Nonce framing** (AGENTS.md and skills alike, `src/d0/framing.rs`). Every
thread has a random 128-bit nonce `N` (32 hex digits), drawn when its
session is created in `sessions.sqlite` and again whenever the session is
re-seeded from the server (a fork is a new conversation, so a new session);
a turn without the store draws a fresh one. It is kept only in host data,
never logged, never written into the workspace and sent nowhere but inside
the prompt to `/llm`; one nonce per thread keeps the system prompt
byte-identical across turns (#1227). A block opens
with `<tag nonce="N" …>` and ends only at `</tag nonce="N">`; each section's
preamble says so, and that everything before that closing tag — including
text that looks like a closing tag, a heading or the end of the section —
is the block's content. The text is left byte for byte as written
(Markdown headings, `Vec<u8>`, `#include`, shell comments and tags of its
own included), except for the one sequence that could end the block: the
exact closing tag with this thread's nonce (ASCII case ignored), which the
text cannot know in advance; should it occur, its `</` becomes `<\/`.

**Prompt layout** (#1227, `src/d0/turn.rs`, `src/d0/model.rs`). The system
message is the thread's stable prefix: the agent's instructions, the
stable part of the environment section (OS, sandbox, network, mode, tools),
then the AGENTS.md section, plus what the runtime adds (the skill
catalogue). Tools are sorted by name. Everything that changes every turn
goes in one host-authored message (`{"role": "user", "name":
"host_context"}`) placed right before the person's message of the turn, at
every step of it: `## Environment (this turn)` (the date and the git line),
the picked skills, then the memory recall, last, by the cloud's splice (its
text and count are what a web turn receives; only its place moved). The
message is not stored in the session: the next turn has its own, and no
recall is reused. Sub-agents keep their own one-shot prompt. On a model the
catalogue marks `openai_compatible: false` (Anthropic) the body carries
`cache_control: {type: "ephemeral"}` on the system message (as one text
part), on the last tool and on the request's last message; the gateway's
Bifrost core forwards them to Anthropic and reports cache writes as
`prompt_tokens_details.cache_write_tokens`. With the one-hour cache
(**Context compaction settings**: `idle: "cache_1h"`, or a custom time of 5
minutes or more) every breakpoint is `{type: "ephemeral", ttl: "1h"}`. A step
compaction's summary call sends none; an idle compaction's repeats the last
request's and moves the last one to its own new message.

```ts
type FileChange = {
  path: string;   // workspace-relative
  status: "added" | "modified" | "deleted" | "renamed";
  added: number;  // lines
  removed: number;
  diff: string;   // unified diff; empty for a binary file
  binary?: true;        // no line diff: binary, or too large to keep
  size_before?: number; // bytes before the turn (absent: it did not exist)
  size_after?: number;  // bytes now (absent: deleted)
  command?: string;     // the command that changed it first; absent: a file tool did
};

type NotSaved = {
  too_large: string[];       // over the checkpoint's per-file limit (at most 50 named)
  too_large_count: number;
  placeholders: string[];    // cloud placeholders, never opened (at most 50 named)
  placeholder_count: number;
};
```

`turn_changes` covers files the turn's file tools (`write_file`,
`edit_file`, `multi_edit`, `apply_patch`) changed, against what they held before the turn
first changed them, and files a command created, changed or deleted, found
by comparing the folder before and after the command (`command` names it; a
file a file tool changed first is listed once, as the tool's). A binary or
large file has no diff: `binary` with its sizes before and after.
`checkpoint_restore` undoes both kinds with the rest of the turn.
`not_saved` names what the turn's checkpoint left out (files over the size
limit, cloud placeholders): a change to one of those cannot be undone.
`commands_unlisted` is `true` when a command ran while the folder was too
large to scan, so its changes may be missing from the list.

**Undo is for the newest turn.** `turn_changes`' `latest` is `true` for the
newest turn of its workspace that changed files and was not undone; `undone`
for a turn whose changes were undone (by its own undo, or by restoring the
folder to before an earlier turn). A turn's checkpoint is the whole folder
before its first change, so:

- **The newest turn** (`latest`): `checkpoint_restore` without `path` undoes
  it (the UI's "Undo turn"); with `path` it reverts that one file.
- **An older turn**: `checkpoint_restore` without `path` is refused with
  `undo_not_latest` — putting the folder back to that checkpoint also
  reverts every later turn and the person's own edits since. The UI offers
  "Restore folder to before this turn" instead: it asks the host for
  `checkpoint_preview` (what would be written back and deleted now, later
  turns' files and the person's edits included; nothing is changed), lists
  it in its confirmation, and only then calls `checkpoint_restore` with
  `confirm_older: true`. That turn and every later turn of the workspace are
  then `undone`.
- **One file of an older turn** (`path`): reverted only while the file still
  holds exactly what that turn left in it (a hash taken when the turn
  ended); a later turn's change or the person's edit refuses it with
  `file_changed_since`.

Restores and `turn_changes` go through the workspace's **current** session
(after a policy change, the rebuilt one, under the policy of now:
`local_work_disabled` refuses a restore). Checkpoints belong to the
workspace, not the session, so the current session reaches an older turn's
checkpoint — unless the folder's checkpoint store is another kind now (it
became, or stopped being, a git work tree): `session_replaced`.

A restore answers the files written back or deleted, and `[]` for a turn
that changed nothing. It rejects (`workspace_busy`) while a turn runs in
the workspace, `already_undone` for an undone turn, and `no_checkpoint` for
a turn that changed files without a checkpoint (a folder too large to
checkpoint: the turn ran, but cannot be undone here).

The host keeps the last 20 turns of each workspace for `turn_changes`,
`checkpoint_preview` and `checkpoint_restore`; an older turn rejects with `turn_expired`, an id it
never ran with `turn_unknown`.

## Background processes (`src/d0/processes.rs`, `libs/rust/local-tools/src/process.rs`, #1223)

The agent can start a command in the background (`run_command` with
`background: true`, or `tty: true` for an interactive program on a
pseudo-terminal), read its output later (`process_output`, from a byte
offset; `screen: true` gives a terminal process's rendered screen), type
into it (`process_write`), wait for it (`process_wait`), stop it
(`process_kill`) and list them (`process_list`). These tools and the
extended `run_command` schema are **local-only**: the cloud executor has no
persistent processes, so its tool list keeps the plain `run_command`.

| Command | Arguments | Result |
| --- | --- | --- |
| `process_list` | `{workspace_id}` | `ProcessInfo[]` — the workspace session's processes, running and ended (an ended one stays listed until the session ends), oldest first; `[]` when the workspace has no session yet |
| `process_read` | `{workspace_id, process_id, since?: number}` | `{data: string, offset: number, next_offset: number, dropped_bytes: number, screen?: string}` — the output from byte `since`, or without it the latest 256 KiB the buffer holds (a pane opened late catches up with it), at most 256 KiB; `offset` is the byte offset of `data`'s first byte (offsets count the process's raw bytes; `data` is that text cut at a whole character, any invalid UTF-8 replaced). `dropped_bytes` is what the buffer no longer holds between `since` and `data`; `screen` (terminal processes) is the rendered screen, rows joined by `\n`. Rejects `process_unknown`, `workspace_unknown` |
| `process_write` | `{workspace_id, process_id, data: string}` | `null` — the person's keystrokes into the pane (a terminal process's input, or a piped process's stdin), at most 64 KiB, sent as typed (never classified: the person typed it). The write runs off the main thread and waits at most 5 s for the process to take it. Rejects `process_unknown`, `process_ended`, `process_not_reading` (it did not take the input in time, or an earlier write is still pending), `invalid_request` |
| `process_resize` | `{workspace_id, process_id, rows: number, cols: number}` | `null` — a terminal process's size (1 to 1000 each; it starts at 40 × 120); a piped process ignores it. Rejects `process_unknown`, `invalid_request` |
| `process_kill` | `{workspace_id, process_id}` | `null` — stops the process's whole process group (`SIGTERM`, then `SIGKILL` after 2 s); an ended one is not an error. Rejects `process_unknown` |
| `process_pin` | `{workspace_id, process_id, pinned: boolean}` | `null` — a pinned process outlives the end of its turn (until the session ends, below); unpinning one whose turn has ended and that the agent did not keep stops it. Rejects `process_unknown` |

```ts
type ProcessInfo = {
  process_id: string;          // "p_" + 8 hex digits
  call_id: string;             // the run_command call that started it
  command: string;
  cwd: string;                 // workspace-relative ("." for the root)
  tty: boolean;                // on a pseudo-terminal
  sandbox: "read-only" | "workspace-write" | "full-access";
  network: boolean;
  loopback: boolean;
  keep_alive: "turn" | "session"; // "session": the person approved keeping it past its turn
  pinned: boolean;
  status: "running" | "exited" | "killed" | "timed_out";
  exit_code?: number;          // exited
  signal?: string;             // killed: "SIGTERM", "SIGKILL", …
  started_at: number;          // Unix milliseconds
  ended_at?: number;
  bytes: number;               // output so far: the next byte's offset
};
```

**Lifecycle.** At most 8 live processes per workspace session (a ninth
`run_command` is refused with `local_tools.too_many_processes`); each runs
at most 4 hours (then `timed_out`). Every process is stopped (its process
group: `SIGTERM`, then `SIGKILL` after 2 s) when the turn that started it
ends, unless it is pinned or the agent asked to keep it
(`keep_alive: "session"`, approved by the person once per process); every
one, pinned and kept ones included, when the session ends: the workspace is
removed, its policy changes (the session is reopened), the person signs out
or connects elsewhere, a thread of the workspace is handed off to the cloud
(before the send starts), and when the app quits (the quit waits at most
2 s for them).

**Output.** A piped process's stdout and stderr share one pipe, as a
terminal shows them (`stream: "stdout"`); a terminal process's output is
the terminal's (`stream: "pty"`, escape codes included; the model reads the
rendered screen or the stream without them). Each process keeps 1 MiB: the
first 64 KiB and the latest bytes after it, with offsets that only grow; a
read from an offset the buffer dropped reports `dropped_bytes`. The buffer
lives in memory only (never uploaded except as the bounded tool results in
the commit) and goes with the session.

**Sandbox.** Every process starts through the same sandbox as
`run_command` (the session's deny list, the scrubbed environment;
`TERM=xterm-256color` instead of `dumb` for a terminal process) in its own
process group, and keeps the sandbox it started with: a later approval
never widens a running process, and a process started `read-only` stays
read-only whatever is typed into it. What the model types
(`process_write`) is classified like a command line, line by line: a
destructive line is asked. `loopback: true` (with the network off) lets a
command listen on and connect to `127.0.0.1` / `::1` only: Seatbelt allows
exactly those addresses; bubblewrap keeps its private network namespace,
whose own loopback reaches only the processes of that one command (a server
and a client must run in the same command there); Landlock alone cannot
scope addresses, so a loopback command there gets TCP and is asked every
time. A loopback call is asked; "always allow" remembers it for that
program and argv prefix in this workspace only.

Events go on `process://event` (`{workspace_id, seq, kind, payload}`,
`seq` per workspace from 0):

| `kind` | `payload` |
| --- | --- |
| `process_started` | `ProcessInfo` |
| `process_output` | `{process_id, stream: "stdout" \| "pty", data: string, offset: number}` — at most 20 per second per process, at most 16 KiB of output each; `offset` is the byte offset of `data`'s first byte. A process writing faster than that skips ahead: the next `offset` is past the end of the previous `data` (`process_read` fills the gap) |
| `process_updated` | `ProcessInfo` — pinned or unpinned |
| `process_exited` | `ProcessInfo` — ended (`status` final), after its last `process_output` |

While the turn that started a process runs, its turn's `agent://event`
stream also carries `process_started` `{process_id, call_id, command, tty,
sandbox, loopback}`, `tool_output_delta` `{call_id, process_id, stream,
data, offset}` (the same throttle) and `process_exited` `{process_id,
call_id, status, exit_code?}`, for the `run_command` card.

## Local MCP servers (`src/mcp.rs`, `src/mcp_commands.rs`, `libs/rust/local-tools/src/mcp/`, #1230)

The person's own stdio MCP servers on this device (ADR-0029 decision 4), for
local turns only: gated by the policy's `local_work_local_mcp` (with
`allowed`; absent means off). Off, no server starts, no MCP tool is offered
and every MCP call is denied; turning it off reopens the session, which stops
the running servers. These tools are **local-only**: the cloud executor never
runs a stdio server (its contract test `local_mcp_tools_are_local_only`
names the exclusion), and sub-agents are never offered them.

**Settings.** Two files in host data, never in the workspace folder:
`<app config dir>/mcp.json` (every workspace) and
`<app data>/workspaces/<id>/mcp.json` (one workspace; a server of the same
name replaces the user one there). Each is a `0600` file in a `0700` folder,
read without following a symlink, and refused (no server runs from it, the
turn says so in a `status` message) when another user owns it, others can
read it or it does not validate. The Doctor's `mcp.config` check covers the
user file (`mcp.tighten`, `mcp.move_aside`).

```ts
type McpFile = {
  version: 1;
  servers: Record<string, ServerConfig>; // name: [A-Za-z0-9_-]{1,32}, at most 32
  answered_proposals?: string[];         // workspace file: the proposals answered (file SHA-256s)
};
type ServerConfig = {                    // unknown keys are refused
  command: string;               // absolute path to an executable regular file outside the workspace
  args?: string[];               // at most 64, each at most 4 KiB
  env?: Record<string, string>;  // keys ^[A-Z_][A-Z0-9_]*$, at most 64, values at most 4 KiB
  cwd?: "workspace" | "none";    // the workspace root (default), or a private temporary folder
  network?: boolean;             // default false; capped by the policy's network
  enabled?: boolean;             // default true
  allowed_tools?: string[] | null; // null: every tool the server lists
  read_only_tools?: string[];    // the person marks them read-only
  trust_read_only_hints?: boolean; // also trust the server's readOnlyHint
  source?: string;               // "user", or "proposal:<sha256>" for an accepted proposal
};
type ServerStatus = {
  name: string;
  scope: "user" | "workspace";
  state: "idle" | "starting" | "ready" | "failed" | "stopped";
  tools: string[];               // the server's own tool names, when ready
  error?: string;
  stderr_tail: string;           // the last 8 KiB of a 64 KiB stderr ring (never logged or uploaded)
  enforcement?: "full" | "partial" | "none" | "container";
  network: boolean;
  sandbox?: "read-only" | "workspace-write" | "full-access";
};
type ProposedServer = {
  name: string;
  command: string;               // as the file writes it
  args: string[];
  env_keys: string[];
  env_preview: Record<string, string>; // each value masked: two characters and its length
  problem?: string;              // why it cannot be accepted as written
};
type Proposal = { file: string; file_sha256: string; servers: ProposedServer[] };
```

| Command | Arguments | Result |
| --- | --- | --- |
| `mcp_list` | `{workspace_id?}` | `{allowed: boolean, user?: {path, servers, error?}, workspace?: {path, servers, error?}, status: ServerStatus[], proposals: Proposal[]}` — both files (`error`: why one is not used), the workspace session's servers (`[]` before its first turn) and the folder's unanswered proposals (only while `allowed`). Rejects `workspace_unknown` |
| `mcp_save` | `{scope: "user" \| "workspace", name, server: ServerConfig, workspace_id?}` | `null` — adds or replaces `name` (`source` becomes `"user"`); open sessions take it now (a changed server stops; it starts again with the next turn). `scope: "workspace"` needs `workspace_id`. Rejects `invalid_request`, `mcp_settings_refused`, `workspace_unknown` |
| `mcp_remove` | `{scope, name, workspace_id?}` | `boolean` — whether it was there; a running server of that name stops. Rejects as `mcp_save` |
| `mcp_restart` | `{workspace_id, name}` | `ServerStatus` — stops the server in the workspace's session and starts it again through the turn's path (sandbox, approval rules; a start that would ask is refused outside a turn, nobody is there to answer the card). Rejects `mcp_not_started` (the session has not run a turn), `mcp_server_unknown`, `local_mcp_disabled` |
| `mcp_status` | `{workspace_id?}` | `(ServerStatus & {workspace_id})[]` — that workspace's session's servers, or every open session's |
| `mcp_proposal_answer` | `{workspace_id, file_sha256, accept: string[]}` | `{accepted: string[]}` — copies the named servers (none: declined) of the proposal whose file hashes to `file_sha256` into the workspace's file, with `source: "proposal:<sha256>"`, the command found on the app's `PATH` when the file names a bare program, the network off; the proposal is not shown again. Nothing starts until the next turn. Rejects `conflict` (the file changed since it was shown), `invalid_request` (a server that cannot be accepted, or whose name the workspace already has), `local_mcp_disabled` |

**Proposals.** When a workspace is opened (`workspace_open`), the host reads
`.mcp.json`, `.cursor/mcp.json` and `.vscode/mcp.json` through the
workspace's confined reads (no symlink followed, `path_deny` honoured) and,
while the policy allows local MCP servers, sends each file it has not seen
answered on `mcp://event` as `{kind: "mcp_proposal", workspace_id, file,
file_sha256, servers: ProposedServer[]}`; `mcp_list` returns the same
proposals at any time. Only stdio servers are proposed (`url` and other
`type`s are left out); a relative command is never accepted. A later
change to the file is a new proposal; it never updates an accepted entry.

**In a turn.** The first turn that may offer MCP tools starts every
enabled server that has not started, one after the other (each at most
10 s for `initialize` and `tools/list`). A start goes through the same
sandbox as `run_command` (the session's deny list; `read-only` when every
tool is marked read-only, else `workspace-write` capped by the policy), in
its own process group, with only the scrubbed passthrough environment
(`PATH`, `HOME`, `LANG`, …, `TMPDIR` its own private folder) plus the
`env` its entry names, never the app's own. A start is an approval
(`tool: "mcp_start"`): allowed when confined without the network; asked
when it gets the network (once per workspace session for the same settings) or
the machine cannot confine it (asked every time); an approval rule on its
command line decides first. A server that fails is said in the turn's
`status` message (`phase: "running"`) and its tools are left out; the
turn goes on. Servers keep running for the app session and stop (their
process group: `SIGTERM`, then `SIGKILL`) when their entry changes or goes,
when the session ends (the workspace is removed, its policy changes,
sign-out, a handoff) and when the app quits.

Their tools are named `mcp__<server>__<tool>` (sanitised to
`[A-Za-z0-9_-]`, at most 64; a collision gets `_2`, …; a remote toolkit's
tool never takes an `mcp__` name), sorted by server and tool so the tool
list stays the same across a thread's turns. A tool's description and
every result's text reach the model framed under the thread's nonce
(`<mcp_tool_description …>`, `<mcp_result …>`), descriptions cut at 2 KiB
and results at the command output budget. A call is an approval
(`tool: "mcp_call"`): a tool marked read-only runs without asking (and in
plan mode, where the others are not offered); any other is asked on first
use, and "always allow" remembers that server's tool in this workspace.
The `approval_request` card carries `mcp: {server, tool?, read_only}`
(and, for a start, `network` and `unconfined`). The commit's `local_work`
report lists each call among its `commands` as `mcp <server> <tool>` with
`mcp: {server, tool, read_only}`, never its arguments.

## Hooks (`src/hooks.rs`, `src/hooks_commands.rs`, `libs/rust/local-tools/src/hooks/`, #1237)

The person's own commands around a local turn: `PreToolUse` and
`PostToolUse` around each local tool call (the `local` toolset's tools and
the local MCP servers' `mcp__<server>__<tool>` tools; not the memory,
index or remote tools, which are the runtime's, the `web` and `host_intel`
toolkits included), `UserPromptSubmit` before
the person's message goes to the model, `Stop` when a turn that ran ends
(not a cancelled turn, nor one a `UserPromptSubmit` hook refused). **Local-only**: the cloud
executor runs none, and the handoff note says so when the workspace has
any. They run only while the policy has local work and the shell on.

**Settings.** Two files in host data, never in the workspace folder:
`<app config dir>/hooks.json` (every workspace) and
`<app data>/workspaces/<id>/hooks.json` (one workspace; a hook of the same
`id` replaces the user one there, unless it was accepted from a
repository proposal: those never replace a user hook). The same file rules as `mcp.json`
(`0600` in `0700`, no symlink, owner only, schema-checked; a refused file
adds no hook and the turn says so in a `status` message). Every turn takes
both files as they are at its start.

```ts
type HooksFile = { version: 1; hooks: Hook[]; answered_proposals?: string[] };
type Hook = {                     // unknown keys are refused; at most 32 per file
  id: string;                     // [A-Za-z0-9_-]{1,64}, unique in the file
  event: "PreToolUse" | "PostToolUse" | "Stop" | "UserPromptSubmit";
  match?: { tools?: string[]; paths?: string[] }; // tool events only; tools: local names, "mcp__<server>__<tool>", "mcp__<server>__*", or "*"/none for every tool (MCP too); paths: globs over workspace-relative paths, matched against the typed path and where an in-workspace symlink leads
  command: string[];              // argv: a bare program (found on PATH) or an absolute path, outside the workspace; no shell unless ["sh","-c",…]; an item exactly "{path}" / "{tool}" is replaced by the matching paths / the tool name
  timeout_ms?: number;            // 1..30000, default 10000; one call's hooks share 30 s
  sandbox?: "read-only" | "workspace-write"; // default read-only; capped by the policy's max_sandbox_mode
  network?: boolean;              // default false; on only when the policy allows the network too
  fail_closed?: boolean;          // a failure or timeout refuses (PreToolUse, UserPromptSubmit)
  enabled?: boolean;              // default true
  source?: string;                // "user", or "proposal:<sha256>" for a trusted proposal
};
type HookRun = {
  id: string; event: Hook["event"];
  result: "ok" | "deny" | "ask" | "modified" | "annotated" | "failed" | "timed_out";
  duration_ms: number; at_ms: number;
  message?: string;               // for the person: why it failed, or what it wrote
};
type ProposedHook = Hook & { problem?: string };
type HooksProposal = { file: string; file_sha256: string; hooks: ProposedHook[] };
```

| Command | Arguments | Result |
| --- | --- | --- |
| `hooks_list` | `{workspace_id?}` | `{allowed: boolean, user?: {path, hooks: Hook[], error?}, workspace?: {path, hooks: Hook[], error?}, last_runs: HookRun[], proposals: HooksProposal[]}` — both files, each hook's last run in the workspace's session (`[]` before its first turn) and the folder's unanswered proposals. Rejects `workspace_unknown` |
| `hooks_save` | `{scope: "user" \| "workspace", hooks: Hook[], workspace_id?}` | `null` — replaces the file's hooks (its answered proposals kept; a file that does not parse is replaced whole, which repairs it); the next turn runs them. Rejects `invalid_request` (naming the hook), `hooks_settings_refused`, `workspace_unknown` |
| `hooks_set_enabled` | `{scope, id, enabled, workspace_id?}` | `boolean` — whether the hook was there. Rejects as `hooks_save` |
| `hooks_proposal_answer` | `{workspace_id, file_sha256, accept: string[]}` | `{accepted: string[]}` — copies the named hooks (none: declined) of the proposal whose file hashes to `file_sha256` into the workspace's file with `source: "proposal:<sha256>"`; the proposal is not shown again until the file changes. Rejects `conflict` (the file changed since it was shown), `invalid_request` (a hook that cannot be accepted, or whose id the workspace's file or the person's own file already has: a proposal never replaces a user hook, and its card's `problem` says so) |

**Proposals.** When a workspace is opened the host reads
`.elitea/hooks.json` (this format) and the `hooks` of
`.claude/settings.json` through the confined reads, and sends each file it
has not seen answered on `hooks://event` as `{kind: "hooks_proposal",
workspace_id, file, file_sha256, hooks: ProposedHook[]}`. Nothing runs from
a proposal. A Claude hook becomes `["/bin/sh", "-c", command]` in the
read-only sandbox, its matcher mapped to the local tools (`Bash` →
`run_command`, `run_tests`; `Edit` → `edit_file`, `multi_edit`,
`apply_patch`; `MultiEdit` → `multi_edit`, `apply_patch`; `Write` →
`write_file`; …).

**Running.** Each hook is its own process group under the same sandbox as
`run_command` (the session's deny list and `path_deny`), in the workspace
root, with an environment built from nothing (`PATH` without relative
entries, `HOME`, `USER`, the locale, the toolchain homes `CARGO_HOME`,
`RUSTUP_HOME`, `GOPATH`, `GOROOT`, its own `TMPDIR`, `ELITEA_HOOK_ID`,
`ELITEA_HOOK_EVENT`). A machine whose sandbox cannot hide the deny list
runs no hook (a hook is never asked about). Stdin is one JSON line:
`{event, session_id, conversation_uuid, tool?, input?, cwd: ".",
workspace_name, output?, prompt?}` (`output` cut at 64 KiB; never an
absolute workspace path). Exit 0 with optional stdout `{decision:
"allow"|"deny"|"ask", reason?, modified_input?, annotation?}` (text that is
not JSON is an annotation); exit 2 denies with stderr as the reason; any
other exit, a timeout or a start failure is a failure, which proceeds
unless `fail_closed`. Stdout is kept up to 64 KiB, stderr 16 KiB.

**What a verdict does.** `PreToolUse` runs after the policy ceiling and
plan mode: `deny` refuses the call (`{status: "error", code:
"local_tools.denied", error: "hook_denied", hook, reason}`); `ask` makes
the approval request carry `hook_ask: {hook, reason}` with `source:
"hook"`, so a call the rules allow is asked (never "always"); `allow`
changes nothing; `modified_input` is checked against the tool's schema and
then decided by every rule like the model's own input. A tool result
records the runs (`hooks: [{id, result, duration_ms}]`) and what a hook
changed in the input (`hook_modified_input: {changed: {key: value |
{bytes, sha256}}, removed?: string[]}`, a value over 1 KiB by its size and
digest). `PostToolUse` annotations are added to the result
(`hook_annotations`). When a `PostToolUse` hook that can write (its
sandbox `workspace-write`) changed a file the edit just wrote (a
formatter), the read guard records the new content, so the next edit is
not refused as stale, and the result lists it (`hook_changed_files`) and
marks its `diagnostics` as of the text before the hook (`before_hooks:
true`). `UserPromptSubmit` annotations are added to
the turn's context; its `deny` ends the turn with the `error` event
`hook_denied`. `Stop` text, and any failure outside a tool call, are
`status` events with `note: "hook_stop"` / `"hook_failed"`, for the person.
Everything a hook writes that reaches the model is framed as untrusted
text (`<hook_output nonce="…" hook="id">`).

## Memory tools (`src/d0/memory.rs`, `libs/rust/agent-runtime/src/memory_tools.rs`, #1233)

No command or event of its own. Every workspace turn is offered the
runtime's `search_memory`; with `local_work.memory_write` (off when
absent) also `save_memory` and `delete_memory`, outside plan mode (a
plan-mode turn gets them once its plan is accepted). They work on the
person's memories in the turn's project over the public memory routes
(`listMemories?q=`, `createMemory`, `deleteMemory`), with the turn's
pinned credentials; recall stays what `start` answered. A call is an
approval with `tool` `search_memory`, `save_memory` or `delete_memory`:
search and save run without asking, a delete is always asked (never
remembered; the card's `detail` is `memory <id>: <its text>`, cut to
1 KiB; an id the person has no memory with is answered `not_found`
without asking). The commit's
`local_work` report gains `memories_saved` and `memories_deleted` (the
ids, in call order) when the turn saved or deleted one; the platform
stores them on the answer's `local_work` and counts them in the commit's
audit entry (contract 1.20, #1415).

## Thread history (`src/history.rs`)

| Command | Arguments | Result |
| --- | --- | --- |
| `thread_history` | `{workspace_id, conversation_id}` | `{turns: StoredTurn[]}` — the turns of that thread the host recorded for the signed-in account, oldest first. `[]` when it has none (the thread ran on the web or another machine, or before this version) or runs without a store. `conversation_id` is the id the turns started with or the conversation's UUID. Rejects `invalid_request`, `not_signed_in`, `storage`, or the platform's code when the user lookup fails. |
| `thread_history_delete` | `{workspace_id, conversation_id}` | `{deleted: number}` — forgets that thread's stored turns (the signed-in account's only) and the agent's session of that conversation (below). The conversation on the server is untouched. |
| `thread_history_fork` | `{workspace_id, source_conversation_id, target_conversation_id, target_conversation_uuid, up_to_turn_id?, message_ids?}` | `{copied: number}` — the local half of a fork. The UI first forks the conversation on the server (`forkConversation`), then copies the source thread's stored turns into the new conversation, in the same workspace: the turns oldest first up to and including `up_to_turn_id` (all of them when absent), never a turn still running, each with a new `turn_id` and all its events. `message_ids` is the fork answer's `forked_messages` (source message UUID → the copy's UUID): every id of a copied `done` event's `message_ids` it names is rewritten, so the new thread's turns name the new conversation's messages and can be fork points in turn. One SQLite transaction: all of the turns or none. The source thread is unchanged; the signed-in account's rows only. The new thread's agent session is not copied: its first turn seeds it from the server conversation. `0` without a store. Rejects `invalid_request` (a malformed id, `target_conversation_uuid` not a UUID), `turn_unknown` (`up_to_turn_id` is not a turn of the thread here), `turn_running`, `thread_not_empty` (the target has turns already: nothing copied), `not_signed_in`, `storage`. Files in the folder are not changed. |
| `thread_skills_list` | `{workspace_id, conversation_id}` | `[{project_id, skill_id, available}] (ids are GUIDs)` — the project skills pinned to that local thread (ADR-0050 amendment 1, A1.5), oldest first; `available` is `false` when the person can no longer read the skill (deleted, or access lost: a `403` or `404`), so the UI can offer to unpin it; the signed-in account's only. A pin is the skill's id, kept by the host in `threads.sqlite` (`thread_skill_pins`, schema 6); never its text. `[]` without a store. |
| `thread_skill_pin` | `{workspace_id, conversation_id, project_id, skill_id}` | `null` — pin a project skill to the thread. Every turn there then applies it like a skill the message picked (`ProjectSkillPick`). A thread holds at most five pins, a message picks at most five more, and all of their text together is at most 64 KiB. A picked skill stands before a pin of its name; the host reads the text at each turn under the person's token, and a pinned skill the person can no longer read is skipped. A skill pinned already changes nothing. Pins whose skill is gone are dropped first and never count toward the bound. Rejects `skill_unknown` (the person cannot read it), `thread_skills_full` (five readable ones are pinned), `invalid_request`, `not_signed_in`, `storage`. The host pins project skills only and never reads Marketplace listings: for a listing the UI first runs the fork-only `attach_public_skill` and pins the project's copy. |
| `thread_skill_unpin` | `{workspace_id, conversation_id, skill_id}` | `boolean` — whether the skill was pinned. |
| `thread_instructions_status` | `{workspace_id, conversation_id?}` | `{files: string[], respect: boolean}` — the project instruction files at the workspace folder's root (`AGENTS.md`, then `SOUL.md`; a turn also applies the nested `AGENTS.md` of the paths it references, which its `running` status names) and whether the thread respects them (**Respect project instructions**, above). Without `conversation_id` (a thread not created yet) `respect` is `true`. Only reads: it answers while a turn runs. Rejects `invalid_request`, `local_work_disabled`, `workspace_unknown`, `workspace_unavailable` (the folder cannot be opened), `not_signed_in`, `storage`, `internal`. |
| `thread_respect_agents_md_set` | `{workspace_id, conversation_id, respect}` | `null` — keep the thread's choice under every spelling the thread is known by; the thread's next turn follows it, a running turn keeps what it started with. A fork keeps the source's choice; deleting the thread forgets it. Rejects `invalid_request`, `workspace_unknown`, `not_signed_in`, `storage` (no store, or the write failed), `internal`. |

**Foreign skill text.** A project skill written in another project, whose current text this project has not trusted (`GET skill_trust`, ADR-0051 amendment 1, A1.6), is applied to the turn as quoted data: its text sits in the runtime's `<untrusted source="skill:NAME">` envelope inside its skill block, and the skills section says so. A skill of the project's own, or one it trusts, is applied as written. A trust read that fails is read as untrusted.

**Fork point.** A stored turn is one exchange: the prompt and its answer,
whose server message UUIDs its `done` event lists (`message_ids`: question,
answer). "Fork from here" on a turn forks the server conversation at the
turn's answer and copies the turns up to that turn (`up_to_turn_id`). A
thread the host has no record of (it ran on the web or another machine)
forks on the server only, and copies nothing here.

The files in the folder are not changed by a fork. When the fork point is
a turn the host still keeps, the new thread offers "Restore files to this
point": `checkpoint_after` names the later turn whose checkpoint is the
folder as the fork point left it, and the UI shows its `checkpoint_preview`
and restores only after the person confirms (`checkpoint_restore` with
`confirm_older`). Checkpoints belong to the workspace, so the fork shares
them and none is copied.

**Rewind** ("Rewind to here", issue 1234) is the same fork with
`mode: "rewind"`: the server stores a summary of the abandoned turns
after the fork point on the new conversation (`forked_from.branch_summary`,
the shared `context_summary` v1 record, built by the server from those
turns' text) and the copy's fork point (`forked_from.cut_message_uuid`).
The source is not changed; the UI opens the rewound thread in its place and
lists the source under it as the earlier attempt. The new thread's session
is seeded from the server (`src/seed.rs`): after the fork point's turn it
gets one host note, "This conversation was rewound to this point …",
followed by the summary as JSON data. A session rebuilt later (deleted, or
on another device) gets the same note, and never the abandoned turns.

```ts
type StoredTurn = {
  turn_id: string;
  conversation_id: string;          // as the turn was started (the UI's id)
  conversation_uuid: string | null;
  prompt: string;                   // as typed; the "@" list is `mentions`
  mentions: string[];
  images: { name: string; mime: string; bytes: number; thumbnail: string | null }[]; // attached images: thumbnails only
  started_at: number;               // Unix ms
  finished_at: number | null;       // when `done` was recorded
  events: AgentEvent[];             // the turn's `agent://event` stream (below)
  changes: FileChange[] | null;     // what it changed, as it ended
  events_truncated: boolean;        // the turn outgrew the per-turn cap
  state: "done" | "running" | "interrupted"; // interrupted: never ended (the app quit)
  live: boolean;                    // turn_changes / checkpoint_restore still answer for it
  resumable: boolean;               // interrupted, with a resume record: `agent_turn_resume` continues it
  origin: "local" | "cloud";        // cloud: imported when the thread came back (ADR-0034)
};
```

The host records every event of a started turn as it emits it, so the
history survives a webview reload or crash; replaying a turn is folding its
`events` exactly as the live stream (consecutive `text_delta` events, and
consecutive `thinking_delta` events, are stored as appended chunks of their
kind, each numbered by the last delta it holds; folding
concatenates them as it does live deltas). Recording never blocks the
stream: events go to a writer thread that commits them in batches (on every
non-text event, every 500 ms or 64 KiB, before a read, at a turn's end and
at exit), so a crash loses at most the last batch. A turn's end never waits
for the writer either (what the turn still holds is handed over at once, in
order), and `thread_history` / `thread_history_delete` wait for it off the
host's async workers. A thread is one thread whichever spelling of the
conversation (its id or its UUID) its turns started with: reads, deletes and
the bounds below all count them together. A refused start is not
recorded. Bounds: a string in one event is cut at 16 KiB, a turn's events
at 4 MiB (past it only `status`, `error` and `done` are kept and
`events_truncated` is set), its `thinking_delta` text at 1 MiB apart (past
it dropped, the turn not marked), a stored diff at 64 KiB (1 MiB per turn), and a
thread keeps its newest 200 turns within 32 MiB.

The store is `threads.sqlite` in the app data directory (owner-only, like
the credentials file; SQLite WAL, versioned with `PRAGMA user_version`).
Rows are keyed by the deployment origin, the signed-in user's id
(`GET /api/v2/social/author`, looked up once per sign-in), the workspace
and the conversation: another account or deployment never reads them.

**Ids are GUIDs (ADR-0068, contract 2.0).** The ids of projects, agents, agent
versions, toolkits, skills and chats are GUID text on every command and event
above, in the API paths and bodies the host sends, in the toolkit and
sub-agent names it builds, and in the files it keeps. An old number is never
read, never sent and never matched: an old value that is saved is dropped, and
nothing crashes. The ids of users, messages, message groups, participants and
trace steps stay numbers. A platform server (a toolkit reference with no
toolkit id) is called on `.../remote_toolkit_call/prompt_lib/{project}/platform_mcp`,
and the "no project" and "no toolkit" of a saved value are `null`.

**What the first start of this version clears.** `threads.sqlite` (schema 8)
and `sessions.sqlite` (schema 3) of an older version held old numbers, and are
emptied in one step when they open: the stored turns and their events, the
resume and take-back records, the skills pinned to a thread, a thread's own
settings, and the agent sessions with their seed boundaries. The threads are on
the server, and a thread's next turn seeds its session again. In
`workspaces.json` only each folder's `project_id` is cleared (bind the project
again). A handoff record (`handoff/threads/<uuid>.json`) with a numeric project
is dropped when it is read. Everything that holds no moved id is kept: the
folders and their names and settings, the sign-in, the local agents, the
compaction settings, the rules, hooks and MCP files, trust choices and the local
index.

**Sign-out keeps the history** (it is keyed by user, so the next sign-in of
the same account sees it again, and another account does not);
`workspace_remove` deletes the workspace's rows for every account.

## Agent session memory (`src/sessions.rs`, `src/seed.rs`)

Every turn of a Local work thread sees the earlier ones: the model is sent
the thread's user and assistant messages, tool calls and tool results, in
order. The host keeps them as one adk **session** per conversation in
`sessions.sqlite` in the app data directory (the runtime's `StateStore`;
owner-only like `threads.sqlite`: `0700` directory, `0600` file created before
SQLite opens it, no symlink followed, a symlinked, foreign or group/world
accessible file refused, WAL). Nothing in this section is an agent-facing
command except `session_info`.

| Command | Arguments | Result |
| --- | --- | --- |
| `session_info` | `{conversation_uuid}` | `{turns, bytes, seeded_from_server} \| null` — the signed-in account's session of that conversation: how many turns it holds, its size in bytes, and whether it agrees with the server conversation. `null` without one (or without a store). Rejects `invalid_request`, `not_signed_in`, `storage`. For the Doctor and the context meter. |

* **The server conversation is canonical; the session is a cache.** Keyed by
  `sha256(deployment origin, user id, conversation UUID)`, never by workspace
  or chat id: another account or deployment never reads another's session.
  Rows are adk `Event` JSON (plain `serde_json`) tagged with the turn's
  execution id and `executed_by` (`desktop` | `cloud_executor`).
* **Seeding.** A session that is missing, empty, marked for re-seeding, or
  whose `server_cursor` (the conversation's message-group count when it last
  agreed) differs from the conversation detail every turn already reads, is
  rebuilt from the server before the turn: `GET conversation?messages_limit=200`
  (a conversation with no messages costs no request), the answers' tool steps
  from `message_traces` / `message_trace` (the newest 128), folded into events
  (`seed.rs`). Answers whose meta says `executed_by: cloud_executor` keep that
  tag. A take-back (`handoff_apply`, or a re-sent release) marks the thread's
  session for re-seeding so the next local turn folds the cloud's turns in.
* **Bounds.** A tool response is stored cut at 64 KiB (`…[truncated N bytes;
  re-run or re-read]`); a session holds 32 MiB, past which the oldest whole
  turns go (never half a call/response pair) and it re-seeds next time.
* **A cancelled turn leaves nothing in the session; a turn the server refused
  to save marks it for re-seeding.** A different `path_deny` drops the stored
  tool responses' bodies and re-seeds without them.
* **Lifecycle.** Deleted with the thread (`thread_history_delete`), with the
  workspace (`workspace_remove`) and on a wipe (`host_wipe`); kept on a plain
  sign-out. If the file is refused the turn still runs, seeded from the server
  each time, and a warning is logged. The Doctor check `sessions` reports an
  untrusted, loose, damaged or newer-schema file; `sessions.tighten` and
  `sessions.move_aside` (moved aside, never deleted) repair it.

## Client error reporting (`src/telemetry.rs`, ADR-0058 E9.4a, E9.4b)

The level the web reporter reports at, and the latest webview error. A Rust
panic writes a local crash dump; the next start sends unsent dumps once when
the level is not `off` (README, "Crash reports").

| Command | Arguments | Result |
| --- | --- | --- |
| `telemetry_level` | — | `{level, locked, ceiling}`: `level` is `"off"`, `"errors"` or `"errors_and_performance"`, from the desktop policy's `client_telemetry`, the managed `telemetry_level` and the person's choice (`forbidden` or no policy is `off`); `locked` is `"forbidden"`, `"required"`, `"managed"` (Settings › Privacy hides the control and shows that reason) or `null`; `ceiling` is the highest level the policy allows (`"off"` under `forbidden`), the levels the control offers. |
| `telemetry_set_level` | `{level}` | the new `{level, locked, ceiling}` after saving the person's choice (`off`, `errors`, `errors_and_performance`), which the policy may cap. Rejects another string, and any change while `locked` is set. |
| `telemetry_webview_error` | `{report}` | `null`. Keeps the report, scrubbed, as the latest webview error. Sends nothing on its own: the web reporter already sent it; "Send report" may. |
| `telemetry_dump_preview` | `{hold?}` | `{forbidden, no_policy, report, destination}`. Builds the report "Send report" offers, once: the newest unsent crash dump, scrubbed, as indented JSON, and answers `report: {id, source, text}` (`source` `"crash"`; `text` exactly the bytes a send posts), or `null` when there is none. The webview's own errors are not offered: the web reporter sends them. With `hold` (default `true`) the report is held under `id` (a few previews are held at once, so a later one does not take the dialog's); `hold: false` holds nothing and answers `id: 0` (a button asking whether there is anything to offer). `forbidden: true` under the `forbidden` policy and `no_policy: true` before a policy is stored, both with no report. `destination` is the deployment's origin. |
| `telemetry_send_dump` | `{id}` | `null` after posting the held report `id` once to `POST /api/v2/telemetry/client`, as previewed (never rebuilt), with the device session, at any level, and marking its dump sent (renamed `.sent.json`, or removed when the rename fails); every other preview of that dump is dropped. A send that does not go through keeps the report held, so the same id can be tried again; a second send while one is under way is refused. Rejects under `forbidden` or before a policy is stored, for an id that is not held (or was sent already), with no session, and when the server does not accept it. |

## Context compaction settings (`src/compaction_settings.rs`, `src/d0/idle.rs`)

Compaction exists to save money as much as room. A provider's prompt cache bills a
repeated prefix at 0.1× the input price; once it expires (five minutes after the
last request by default) the next message pays for the whole thread again,
uncached. So a long thread left idle is compacted **while its cache is still
warm**: the summary reads the thread at the cached price, and the next message
starts from a short summary instead of a cold, full-price history. The settings
are app-wide (every workspace and thread), kept as `compaction-settings.json` in
the app data directory; a file that no longer parses or validates reads as the
defaults (logged).

| Command | Arguments | Result |
| --- | --- | --- |
| `compaction_settings_get` | — | `CompactionSettings` (the defaults until one is saved) |
| `compaction_settings_set` | `{settings: CompactionSettings}` | the saved `CompactionSettings`, also sent as `compaction-settings-changed`. Every scheduled idle compaction is cancelled (the next turn schedules under the new settings). Rejects with **a string** for a person when a value breaks a rule below, an unknown field is sent, or the file could not be written. |
| `compaction_idle_hold` | `{workspace_id, conversation_id, hold}` | `null`. `hold: true` while the thread's composer holds unsent text, `false` once it is empty or sent: a held thread is not compacted while idle. `conversation_id` is the id or UUID, in the same form the thread's `agent_turn_start` uses. Rejects `IpcError` `invalid_request` (a malformed `conversation_id`). |

```ts
type CompactionSettings = {
  auto: boolean;                     // default true
  threshold_percent: number | null;  // 40-99; null: the default trigger
  idle: "cache_5m" | "cache_1h" | "custom" | "off"; // default "cache_5m"
  idle_minutes: number | null;       // 1-600, required for "custom", null otherwise
};
```

* **`auto: false`** turns off every compaction that happens on its own: the step
  compaction's threshold (**Context window**) and the idle one. `/compact`
  (`compact: true`) still compacts, and a model refusal for a too-long request
  still compacts and retries the step once (else the turn could only fail).
* **`threshold_percent`** starts the step compaction at that share of the usable
  input (the window minus the output reservation) when that is earlier than the
  default trigger (window minus the reserve); it never moves it later. An agent
  version whose `context_settings` turn compaction off still runs without it.
* **`idle`** sets both how long the prompt cache is asked to live and when an idle
  thread is compacted, counted from the **start** of the thread's last model
  request (a cache entry's life starts when it is written):

  | `idle` | Cache asked for | Idle compaction |
  | --- | --- | --- |
  | `cache_5m` | five minutes (`{type: "ephemeral"}`) | after 4 minutes |
  | `cache_1h` | one hour (`{type: "ephemeral", ttl: "1h"}`) | after 55 minutes |
  | `custom`, 1-4 min | five minutes | after `idle_minutes` |
  | `custom`, 5-55 min | one hour | after `idle_minutes` |
  | `custom`, 56-600 min | five minutes (nothing would read an hour's cache, so its 2× writes are not paid) | never: the delay is at or past the cache's end, so the summary would pay full price (the UI warns "later than the cache lasts") |
  | `off` | five minutes | never |

  A one-hour cache write costs 2× the input price instead of 1.25× (a read is
  0.1× either way): worth it when the person comes back within the hour. OpenAI
  and Azure OpenAI cache on their own and take no TTL; only Anthropic
  breakpoints carry it (**Prompt layout**).

**Idle compaction.** After a local turn on a durable session settles, a check is
scheduled at its last model request's start plus the delay above (none when `auto`
is off or the table says never). When it fires the thread is compacted only if:

1. no turn runs or waits in the workspace, and no turn started on the thread since
   (a new turn cancels the check);
2. the conversation's own tokens (the last request's `message_tokens`, the context
   meter's) are at least **60,000** — below that, the next message's cache miss
   costs less than a summary;
3. the model is a **paid provider with a prompt cache**: a native Anthropic model
   (the catalogue's `openai_compatible: false`, which gets breakpoints), or a model
   whose catalogue row prices `cached_input_cost_per_1m_tokens` below
   `input_cost_per_1m_tokens` (both above zero: OpenAI, Azure OpenAI). A local or
   self-hosted model (vLLM, Ollama), a model the catalogue does not describe, and
   Claude on the OpenAI-compatible route (no breakpoints, nothing cached) never
   qualify;
4. the wall clock is still inside the cache's life (five minutes or an hour from
   the last request's start): a Mac that slept past it finds the cache gone and
   skips;
5. the last request was answered without a tool call;
6. the thread is not held (`compaction_idle_hold`). A check that fires while held
   runs as soon as the hold is released, under the same rules.

The check is cancelled by a new turn on the thread, `compaction_settings_set`,
`thread_history_delete`, `workspace_remove`, a sign-out and the app's exit.

The **summary request** is the thread's last model request, byte for byte — same
model, system message, tool declarations (`tool_choice` unchanged, since changing
it would drop the cached messages), history and cache breakpoints — followed by
the model's answer to it as an assistant message and one user message asking for
the `context_summary` v1 record of "the conversation above" without calling any
tool (`context_summary::continuation_prompt`, with the agent's
`summary_instructions`); only the output limit changes (`max_completion_tokens`,
the summary's 8,192 tokens). On Anthropic the new user message carries the request's last
breakpoint, so at most four remain. The provider reads everything up to that
answer from its cache. An answer that calls a tool is refused; one that ignores
the template is asked for once more (the same body plus that answer and the
template reminder), then kept as plain text, as a step compaction does. The call
streams nothing, is spent on the summary lane under the last turn's execution id,
and goes through the same `/llm` route as the turn.

The summary is stored as a step compaction's is: it stands for everything before
the cut the step compaction would choose (about the newest 20k tokens stay
verbatim), as an adk `EventCompaction` marker appended to the thread's session on
its last committed turn, so the next turn's history starts from it. Then
`workspace-context-compacted` is sent (**Events**). Any failure (the session is
busy or changed, the model call fails or calls a tool) is logged and leaves the
thread as it was: the next message's step compaction still protects it.

## Local index (`src/index.rs`, `libs/rust/local-index`)

A workspace's code index (ADR-0029 decision 7): the Inventory knowledge
graph of the folder, parsed on this machine and kept in the app data
directory (`workspaces/<id>/index/index.sqlite`, owner-only), never in the
folder. It is turned on per workspace, and only while the policy allows
both local work and the index (`local_work.allowed && local_work.local_index`);
otherwise `index_status` answers `off` with `policy_off: true` (and
`on_disk`, whether an index is on this computer), every other command but
`index_disable` and `index_remove` rejects with `local_index_disabled`, and
turns are offered no index tools. Nothing is
sent anywhere: there are no embeddings yet.

```ts
type IndexStatus = {
  state: "off" | "building" | "ready" | "stale" | "stale_policy" | "error";
  files: number;          // files of the last build
  documents: number;      // of those, PDF/Office/e-mail/e-book files, read as text by the sandboxed extractor
  documents_unavailable: string | null; // why PDF and Office files are left out (no extractor, or no sandbox that hides the deny list)
  entities: number;
  relations: number;
  vectors: number;        // 0 until embeddings exist
  chunks: number;         // search chunks of the last build
  last_run: string | null; // when the last build was committed (UTC, ISO 8601)
  changed_files: number;  // files turns changed since the last build
  error: string | null;   // why the last refresh failed
  policy_off: boolean;    // the policy turns the index off (state "off")
  on_disk: boolean;       // an index exists on this computer
  watching: boolean;      // the folder is watched (below): outside changes refresh it
};
```

`off`: not turned on (or turned off). `building`: a refresh runs or waits
its turn (the previous build, if any, still answers). `ready`: built,
nothing known to have changed. `stale`: built, but turns changed files
since (an incremental refresh starts on its own about 3 s after the turn
that changed them, once changes stop), or the folder has not been checked
since the app started (it is when the index opens: below).
`stale_policy`: the build on disk was made under another file access
policy (`local_work.path_deny` changed): it is never loaded or answered
from, turns are offered no index tools, and the index is rebuilt from
nothing when it next opens; the fingerprint of the policy a build was made
under is committed with it. `error`: the last refresh failed; the previous
build, if any, still answers. A cancelled refresh goes back to the state
(and, after a failure, the error) it started from and is recorded as
cancelled, not as an error, so `last_run` stays the last completed build's.
A cancel stops the parse between files, so it ends promptly and frees the
next folder's refresh.

**The policy is live.** `index_status`, every command that opens or
refreshes, a turn, and the refresh after a turn's changes read the policy
first. Turned off by it, an open index is closed. Made under another
`path_deny`, it is closed (the tools a turn holds answer `index.closed`)
and reopened under the new one, `stale_policy` until its rebuild commits.
No refresh runs with an older policy's folder view.

**Opened lazily.** `index_status` never opens an index or starts a refresh:
until the index is open it answers from a small read of its file (`stale`
or `stale_policy` with the last build's counts, or `off`). An index opens,
and checks the folder for what changed while it was closed, on
`index_open` (the folder's session page), on a turn in the folder, or on
`index_enable` / `index_refresh`. Refreshes run one at a time across every
folder; a waiting one reports `queued`.

**Watched.** While an index is open and turned on, its folder is watched
for changes made outside the app (an editor, `git pull`, a build): once the
folder has been quiet for 3 s, and at most every 30 s, an incremental
refresh runs under the policy then, as after a turn (no event is sent for
the watch itself; the refresh reports as any other). A change only counts
where a build would look: not under `.git`, not denied (`path_deny`, the
host's deny list), not ignored by a `.gitignore` (or `.git/info/exclude`);
a changed `.gitignore` always counts. When the system drops events (an
inotify overflow, FSEvents asking for a rescan) the refresh that follows
stat-walks the whole folder (never a rebuild). Turning the index off,
removing or closing it, a policy change and sign-out stop the watch
(sign-out keeps the index); opening the index again, or signing in while
it is still open, restarts it. `watching` says whether it runs. The watch
never reads a file.

| Command | Arguments | Result |
| --- | --- | --- |
| `index_status` | `{workspace_id}` | `IndexStatus` — never opens an index that is not open (above); `policy_off` instead of rejecting. |
| `index_open` | `{workspace_id}` | `IndexStatus` — opens the index (if on) and starts checking the folder; `off` when not turned on. |
| `index_enable` | `{workspace_id}` | `IndexStatus` — turns the index on and starts building it (incrementally, over what an earlier build kept). |
| `index_disable` | `{workspace_id}` | `IndexStatus` (`off`) — stops a running refresh and stops offering the index; the build is kept for when it is turned on again. Allowed whatever the policy. |
| `index_refresh` | `{workspace_id, full?: boolean}` | `IndexStatus` — starts a refresh: only files whose size or mtime changed are read again; `full` rebuilds from nothing. Rejects `index_off` (not turned on), `index_busy` (`full` while one runs). |
| `index_cancel` | `{workspace_id}` | `boolean` — stops the running (or waiting) refresh at its next checkpoint, between files of the parse too (nothing it did is kept); `false` when none runs. Never rejects, and never waits behind an index being opened. |
| `index_remove` | `{workspace_id, confirm: true}` | `null` — deletes the index (it can be built again). Rejects `confirmation_required` without `confirm: true`. Allowed whatever the policy. |

Every command is async. Each folder's index has its own slot: turning it
off and removing it (`index_remove`, `workspace_remove`, the Doctor's
`index.move_aside` and `index.rebuild`) hold that slot from closing the
index to deleting its files, so no status read or turn reopens it in
between, and a turn that still holds the closed index's tools is answered
`index.closed` ("The workspace index was removed or turned off"). A
removal also drops the folder's entry from the host. A turn's change signal
and `index_cancel` never take that slot, so neither waits behind an index
being opened.

Every command also rejects `workspace_unknown`; an index that cannot be
opened rejects `index_refused` (its directory is a symlink, another user's
or inside the folder), `index_newer_schema` (written by a newer app) or
`index_storage`. Progress arrives as `index://event` (below).

The index is kept across sign-out and `host_wipe`: it holds the code
structure of the person's own folder and no account data. `index_remove`
or `workspace_remove` deletes it.

A turn in a workspace whose index is on and built is offered its tools
(toolset `workspace_index`, reported `remote: false`): `search_workspace`
and `repo_map` (local only, below), then `search_knowledge_graph`,
`get_entity_details`, `get_related_entities`, `query_graph`,
`list_entity_types`, `impact_analysis` and `get_entity_content`, with the
cloud Inventory tools' names and arguments. They only read, so they run
without approval and in plan mode too. An answer from a build that may be
out of date starts with a one-line `Note:`. A toolkit tool never takes one
of these names (it gets a `_2` suffix), whether or not the index is on.

`repo_map {focus_paths? (≤ 20), focus_symbols? (≤ 20), max_tokens = 2048
(256–8192)}` (#1240) answers a text map: the files most relevant to the
focus, most relevant first, each path followed by its top symbols as
`  <line>: <first source line>` (the line read through the confined read;
the stored signature when the file cannot be read). Files are ranked by
personalized PageRank over a file graph built from the code graph's
`calls` / `references` / `extends` / `implements` / `uses` edges, weighted
as Aider's repo map weighs them (`libs/rust/inventory-core/src/repo_map.rs`),
toward the focus paths and the files that define or reference a focus
symbol; the map is the longest ranked prefix within `max_tokens` (a token per
four bytes). Same build and focus, same map. A `path_deny` or deny-list file
never appears, even when a focus names it. The map is not injected into a
turn's prompt: the model calls the tool. The cloud executor has no index,
so neither local-only tool is offered there.

`search_workspace {query, top_k = 10 (≤ 50), path_glob?, kind = code | docs
| any, mode = auto | lexical | semantic}` answers a JSON list of
`{path, line_start, line_end, snippet, score, matched_by[], entity_ref?}`:
the build's search chunks (every line of every text file, cut by the
cloud index's chunkers, with the lines those leave out as chunks of their
own; lock files, minified bundles and data files over 256 KB are not
chunked) ranked by BM25 over their text and an identifier column
(`camelCase` / `snake_case` split, path parts), fused by weighted
reciprocal rank (k = 60) with the code graph's name matches and their
one-hop neighbours (`matched_by`: `lexical`, `graph`, `neighbour`).
`entity_ref` is the entity a hit holds, as `get_entity_details` takes it.
The chunks are committed in the same transaction as the build, so they
always describe the documents it holds (a build reads, chunks and parses
the folder in bounded batches — each parsed language together, other files
512 at a time — staging the chunks in a temporary table on the writer's
connection that no reader sees, and moves them in at commit); an index built before chunks
existed reads every file once on its next refresh to cut them (nothing is
parsed again).

### Index embeddings (`src/embeddings.rs`, `libs/rust/local-embed`)

A local index needs no embedding model: the text index and the code graph
answer on their own. Vectors are an option per workspace, **off by
default**, in one of two ways the policy may allow (both also need
`allowed && local_index`):

* `local:<model id>` — `local_work.index_local_embeddings` (server default
  true; absent = false). A model of the pinned catalogue run on this
  computer by candle (Metal on Apple silicon); nothing leaves the device.
* `remote:<dim>:<model>` — `local_work.index_remote_embeddings` (default
  false). The deployment's `/llm/v1/embeddings` with the native token and
  `X-Project-Id` = the folder's bound project. Background embedding sends
  no `X-Elitea-Execution-Id`; a `search_workspace` call inside a turn
  sends that turn's id for its query.

| Command | Arguments | Result |
| --- | --- | --- |
| `index_embeddings_get` | `{workspace_id}` | `string` — the setting (`off` when unset), from the open index or a small read of its file |
| `index_embeddings_set` | `{workspace_id, embeddings}` | `string` — the stored value. `remote:<model>` is probed with one short embedding in the bound project and stored as `remote:<dim>:<model>`. Rejects `index_off`, `local_index_disabled`, `embeddings_unknown`, `embeddings_not_allowed` (the policy does not allow that way now), `workspace_unbound`, `embeddings_probe_failed`. `off` is always accepted. |
| `index_embeddings_status` | `{workspace_id}` | `EmbedStatus \| null` — `null` when the folder does not embed or its index is not open |
| `index_embeddings_rebuild` | `{workspace_id, full?}` | `null` — embed now whatever the power state (until done); `full` deletes the folder's vectors first. Rejects `embeddings_off`, `index_off` |
| `index_estimate` | `{workspace_id, embeddings?}` | `IndexEstimate` — what embedding would take, before the person agrees: the distinct chunk texts without a vector and their ESTIMATED tokens (a token per four characters, rounded up), the caps and today's use, and for the deployment the bound project's budget (`GET /api/v2/elitea_core/project_budget/prompt_lib/{project}/budget`). The model's price is not here: it comes with `index_remote_models`, which the UI has already read, and the UI costs the tokens at it. `embeddings` names the choice considered (`remote:<model>` need not be probed yet; `local:<id>`); without it, the stored one. Vectors already stored count only when the choice is the stored one. Rejects `embeddings_off` (nothing chosen), `index_off`, `local_index_disabled` |
| `index_embeddings_caps_set` | `{workspace_id, run_tokens, day_tokens}` | `{run, day}` — the workspace's caps (estimated tokens per run and per UTC day; defaults 2 000 000 and 200 000; each 1 to 10 000 000 000). They hold the deployment's embeddings only. Wakes the embedder, so a run a cap stopped looks again at once. Rejects `embed_caps_invalid`, `index_off`, `local_index_disabled` |
| `index_models` | `{}` | `{models: ModelInfo[], local_allowed, remote_allowed, cache_bytes, mirror: string \| null}` — `mirror`: the host downloads come from when the policy names one |
| `index_remote_models` | `{workspace_id}` | `{name, display_name: string \| null, price_per_1m: number \| null, currency: string \| null}[]` — the bound project's embedding models (price per 1M input tokens in `currency`, both or neither: when the catalogue prices the model and the caller may see amounts) (its own and shared: `GET /api/v2/configurations/models/{project_id}?section=embedding&include_shared=true`, client contract 1.9), for the picker. Rejects `embeddings_not_allowed`, `workspace_unbound`, `models_unavailable` (the UI then takes a typed name) |
| `index_model_download` | `{model_id, confirm: true}` | `ModelInfo` — starts (or resumes) the download in the background; progress on `index://event`. Rejects `confirmation_required` (no `confirm`: the person must have seen the size), `model_unknown`, `embeddings_not_allowed`, `model_busy` |
| `index_model_cancel` | `{model_id}` | `boolean` — whether a download ran; what was fetched is kept for a resume |
| `index_model_import` | `{model_id, folder?}` | `ModelInfo \| null` — copies the model's files from `folder`, or (without it) from the folder the person picks in the native dialog (`null`: cancelled); no network; each file is checked against its pinned SHA-256 |
| `index_model_remove` | `{model_id}` | `ModelInfo` — deletes the model's files; `model_busy` while it downloads |

Models are downloaded only when the person asks (`confirm`), from Hugging
Face's CDN at a pinned revision (or, when `local_work.index_model_mirror_url`
names one, from that `https` mirror laid out the same way:
`<mirror>/<repo>/resolve/<revision>/<file>`), each file resumable (`.part` + `Range`)
and verified against the SHA-256 compiled into the app before it is ever
loaded. They live once per computer under `<app data>/models/<sha256>/`
(owner-only), shared by every workspace.

```ts
type ModelInfo = {
  id: string; display_name: string; summary: string; license: string;
  download_bytes: number; ram_mb: number; dimension: number;
  downloading: boolean;
} & ({ state: "missing" } | { state: "partial"; have: number; total: number } | { state: "ready" });

type EmbedStatus = {
  choice: string;
  state: "waiting" | "running" | "paused" | "done" | "error" | "capped" | "budget_exhausted";
  done: number; total: number;               // distinct chunk texts
  held: "turn" | "on_battery" | "low_power" | null;
  error: string | null; forced: boolean;
  eta_seconds: number | null;                // left at the pace so far, while running
  tokens: number;                            // estimated tokens this run has embedded
  cap: "run" | "day" | null;                 // which cap stopped it, when "capped"
};

type IndexEstimate = {
  origin: "local" | "remote"; model: string;
  texts: number; tokens: number;             // to embed; tokens are an estimate
  caps: { run: number; day: number }; day_used: number;
  days_needed: number | null;                // remote: tokens over the day cap, at least 1
  project_budget: {                          // remote, when the platform answered
    unlimited: boolean;
    remaining: number | null;                // null when unlimited or amounts are not shown to this caller
    currency: string | null;                 // the amounts' currency, present exactly when they are
    percent_used: number | null; warning_active: boolean;
  } | null;
};
```

**Cost control (remote embeddings).** A run is held to the workspace's
caps: it stops cleanly between texts at the per-run cap (`capped`, `cap:
"run"`) or the per-day cap (`capped`, `cap: "day"`; counted per UTC day, and
"Embed now" does not get around it, raise the cap instead). What it embedded
is kept and the next run continues with the chunks still without a vector:
after a day cap on its own once the UTC day is over; after a run cap only when
the person asks ("Embed now", or changing the caps), never on a build or a
wake. A text larger than the smaller cap is never sent (no run could hold it)
and does not hold back the texts after it; it counts in `total` but not in
`done`. A
`429` is retried inside the call with exponential backoff (1 s doubling, up
to a minute a wait, six retries; a query embedding retries once, within
2 s), waiting the gateway's `Retry-After` (seconds) when it names one, and
the wait ends at once when a turn starts or the app stops. Past the bound
the run ends in `error` and tries again after the `Retry-After` (a build does
not cut that short; "Embed now" or choosing the embedder does). A `402` is
`budget_exhausted`: the run stops and nothing more is sent, not by the
clock, a build or the ten-minute sweep, until the person asks again ("Embed
now" or choosing the embedder anew). Every run is a row in the index's
`runs` table (`toolkit_id` `embeddings`) with the estimated tokens it used
in `runs.tokens`; an on-device model is recorded too but never counts against
the caps.

A pass is resumable: vectors are stored batch by batch, keyed by chunk
text, so a pass the app quit in the middle of embeds only what is still
missing. About 20 s after start-up the app reopens every turned-on index
whose chosen model has fewer vectors than distinct chunk texts, and the
pass resumes. The files a turn changed and the files a message
`@`-references are embedded first (the latest 200 per workspace).

`index://event` carries two more payloads beside a build's (which has no
`kind`):

```ts
{ kind: "model"; model: string; phase: "downloading" | "ready" | "cancelled" | "failed";
  done: number; total: number; error: string | null }
{ kind: "embeddings"; workspace_id: string; status: EmbedStatus }
```

One background thread embeds every open, turned-on index whose setting
names an embedder: after each build, in batches of 32 distinct chunk texts,
at the lowest thread priority (CPU work on half the cores), pausing between
batches while any turn runs, and only on mains power outside Low Power
Mode. One model is in memory at a time, dropped after two idle minutes.
Vectors (int8, `[scale][dim]`, keyed by the chunk text's hash: unchanged
chunks keep theirs across refreshes) are stamped `origin:model:dim`; only
queries embedded the same way are compared with them. With vectors,
`search_workspace` adds a `semantic` list to the fusion (text 0.3, vectors
0.7; `mode: semantic` uses the vectors alone). **The policy is read on
every pass**: a way it no longer allows makes no vectors, its vectors are
deleted, and searches lose their dense side, as a `path_deny` change drops
what it covers. Turning embeddings `off` deletes them too.

## Cloud handoff (`src/handoff.rs`, ADR-0034)

Send a Local work thread to the cloud executor and take it back. The
folder work is `elitea-local-tools`' `handoff` module (every git call
through its hardened git); the bytes move through `elitea-workspace-store`
on the app's one HTTP client with the native token. Rejections are
`HandoffError = { code, message, details }` (`details` is `null` unless
noted). `conversation_uuid` is the server conversation's UUID.

| Command | Arguments | Result |
| --- | --- | --- |
| `handoff_preview` | `{workspace_id, conversation_uuid, leave_on_laptop?: string[]}` | `Preview` — what a send would transfer under the effective policy and the folder's settings; sends nothing |
| `handoff_send` | `{workspace_id, conversation_uuid, leave_on_laptop?: string[], confirm_includes?: boolean, take_back_when_done?: boolean, title?: string}` | `{handoff_id, state, epoch, files, excluded, included, env_vars, stopped_turn, continued, continue_refused, take_back_when_done}` — progress on `handoff://event`. While the thread's own turn runs here the send stops it at its next step first (**Send while running**); `take_back_when_done` defaults to whether it did; `title` (the thread's name) is only for the take-back notice. `stopped_turn: boolean`; `continued: {execution_id, message_id} \| null` (the cloud went on with the stopped turn); `continue_refused: string \| null` (the turn was not continued in the cloud, because the server refused the continue or the turn ran in plan mode: what to tell the person; the thread is in the cloud, waiting) |
| `handoff_cancel` | `{conversation_uuid}` | `{cancelled: boolean}` — stops a running send; after begin the host cancels the handoff on the server (`DELETE workspace_handoff`), so the thread is `LOCAL` again; the send rejects `handoff_cancelled` |
| `handoff_status` | `{conversation_uuid, project_id?}` | `HandoffStatus`: the server's state (contract §2.9, `rest_pending` and `delete_after` included) plus `executor: "local" \| "cloud" \| "returning"`, `read_only: boolean`, `sent_from_here: boolean`, `rest_turns: number` (the cloud turns after a take-back up to turn k that can still be taken back; 0 when none or the grace is over); the server's `take_back_when_done` and `last_cloud_run: {outcome, execution_id, finished_at} \| null` (`WorkspaceHandoffState`, ADR-0045 decision 8), `take_back_when_done` from this desktop's record when the server has none |
| `handoff_status_many` | `{conversation_uuids: string[]}` | `{statuses: Record<uuid, HandoffStatus>}` — for the sidebar: a thread this desktop never sent is `LOCAL` with no request; the rest from the host's records, refreshed at most once per project per call and cached 15 s |
| `handoff_reclaim` | `{conversation_uuid, rest?: boolean}` | `{state: "RECLAIMING", epoch, cloud_sha}`, or `{state: "CLOUD_RUNNING", reclaim_pending: true, …}` while a cloud turn runs; with `rest`, the remaining turns after a take-back up to turn k (`rest_unknown` when this desktop keeps none, the server's `handoff_erased` once the grace is over: the record goes) |
| `handoff_preflight` | `{conversation_uuid, up_to_turn?: number}` | `ApplyOutcome & {preflight_id, cloud_turns, up_to_turn, from_turn, modes: TakeBackMode[], files: ChangedFile[], diffs_truncated: boolean}` — `up_to_turn` (1-based, default the latest) takes back the cloud turns up to that one; `invalid_request` (`turn_out_of_range`) for a turn the chain does not have. After a `rest` reclaim it takes back the remaining turns `from_turn+1..up_to_turn` (no `up_to_turn` then: `invalid_request`) |
| `handoff_apply` | `{preflight_id, mode: TakeBackMode, up_to_turn?: number}` | `{applied, outcome: "applied" \| "applied_with_markers" \| "worktree" \| "discarded", report: ApplyOutcome, checkpoint_id, worktree_path, branch, imported_turns, turns_not_taken, rest_branch: string \| null, released, release_refused: string \| null, copied: string[]}` — `up_to_turn`, when given, must be the preflight's (`invalid_request` otherwise; the preview is kept) |
| `handoff_undo` | `{checkpoint_id}` | `{restored: string[]}` — restores the folder to before a take-back |
| `handoff_erase` | `{conversation_uuid, project_id?}` | the server's answer; the local folder is kept |
| `handoff_run_finished` | `{conversation_uuid, origin?: string, outcome?: string}` | `null` at once — the page saw a fresh `run_finished` notification; for `origin: "cloud"` and a thread this desktop takes back when done, the host looks at it in the background (**Take back when done**). Never rejects |
| `handoff_settings_get` | `{workspace_id}` | `{settings: FolderHandoffSettings, policy: HandoffPolicy, env_offered: EnvVar[], env_notice: string \| null}` |
| `handoff_settings_set` | `{workspace_id, settings: FolderHandoffSettings}` | as `handoff_settings_get`; `invalid_request` for a bad pattern, an include that escapes the folder, or an env name that is not a variable name |

```ts
type TakeBackMode = "apply" | "apply_with_markers" | "worktree" | "discard";
// The shared apply engine's outcome (#1187 client contract).
type ApplyOutcome = {
  outcome: "fast_path" | "clean_merge" | "conflicts" | "error";
  applied: boolean;              // false for a preflight
  changed_paths: {path: string; change: "added" | "modified" | "deleted" | "renamed"; from: string | null}[];
  conflict_paths: string[];
  skipped_paths: {path: string; reason: "excluded" | "path_deny" | "too_large" | "binary_conflict" | "not_a_file" | "outside_folder"}[];
  base: string;                  // H'_1, the twin of the sent snapshot
  result_tree: string | null;    // null for conflicts
};
```

```ts
type ExcludeReason = "platform" | "project" | "user" | "eliteaignore" | "path_deny" | "leave_on_laptop" | "not_a_file";
type Finding = { path: string; line: number; rule: string }; // never the matched text
type Preview = {
  files: number; bytes: number; unpacked_bytes: number;
  // includable: the policy allows including it and it is not path_deny, left on the laptop or not a file
  excluded: { path: string; reason: ExcludeReason; tracked: boolean; includable: boolean }[];
  included: { path: string; reason: ExcludeReason }[];  // sent because the folder's settings include them
  findings: Finding[];          // outside included files: they block the send
  include_findings: Finding[];  // in included files: warnings; the send needs confirm_includes
  has_upstream: boolean;
  project_workspace_bytes_left: number | null; // from the policy route; null when the server has none
  caps: { violations: { cap: string; limit: number; actual: number; path: string | null }[];
          largest: { path: string; bytes: number }[] };
  shadow: boolean; // the folder is not a repository: a shadow git directory in the app data is used
  running_turn: boolean; // the thread's own turn runs here: a send stops it at its next step (the preview skips the claim then)
  policy: HandoffPolicy;
  // null when the policy has no env harvest
  // notice: the login shell could not be read (failed, timed out); nothing is offered then
  env: { offered: EnvVar[]; selected: string[]; missing: string[]; vars: number; bytes: number; over_limit: boolean;
         notice: string | null } | null;
};
type HandoffPolicy = {
  source: "server" | "defaults"; // "defaults": the server has no policy route (404, an older server); the ADR's defaults are shown
  exclusions: { platform: string[]; project: string[]; user: string[]; path_deny: string[] };
  allow_user_include: boolean;
  env_harvest: boolean;
  env_limits: { max_vars: number; max_bytes: number };
  limits: { max_segment_bytes: number; max_file_bytes: number; max_files: number; max_unpacked_bytes: number;
            project_workspace_bytes_left: number | null };
};
type EnvVar = { name: string; length: number }; // the value is never sent to the UI
type FolderHandoffSettings = { exclude_patterns: string[]; include: string[]; env_names: string[] };
type ChangedFile = { path: string; status: "added" | "modified" | "deleted"; added: number; removed: number; diff: string };
type HandoffEvent = { conversation_uuid: string;
  phase: "stopping" | "snapshot" | "scan" | "bundle" | "begin" | "upload" | "publish" | "complete" | "cancelled" | "error";
  done: number; total: number; message: string | null };
```

- **Effective policy before begin.** Preview, send and the settings read
  `GET workspace_handoff_policy/prompt_lib/{project}` (contract §6.1): the
  caps, the quota left, the exclusions, `allow_user_include`, `path_deny`
  and the env policy. A 404 (an older server) falls back to the ADR's
  defaults (`policy.source: "defaults"`); any other failure rejects. The
  server's `exclusions` are one merged list; patterns of the ADR's default
  list are shown as platform, the rest as project, unless the server sends
  `exclusions_platform` / `exclusions_project`. `enabled: false` rejects
  `cloud_handoff_disabled`. The begin answer's `limits` stay authoritative.
- **Folder settings.** Per workspace, in the app data
  (`handoff/settings/<workspace id>.json`, owner-only), never in the folder:
  the person's exclusion patterns (matched at any depth; a leading `/`
  anchors at the top), explicit includes (an exact path, or a pattern
  anchored at the top) and the selected env variable NAMES (values are read
  again at send and never stored, logged, emitted or recorded).
- **Explicit include.** Only when `allow_user_include`; `path_deny` is never
  includable. Included files are scanned: their findings
  (`include_findings`) do not block, but `handoff_send` rejects
  `include_confirm_required` (`details.findings`) unless
  `confirm_includes: true`, which the UI passes only after the person
  confirmed for this send. The begin call sends `included_excluded`; the
  handoff commit carries one `Elitea-Included: ./<path>` trailer per file.
- **Env harvest.** Only when `env_harvest`. The source is the person's
  login-shell environment, read once per preview, settings read or send the
  way editors read it (`$SHELL -l -i -c` printing `env -0` between markers,
  from the home directory, no stdin, 10 s timeout; `/bin/zsh` on macOS or
  `/bin/bash` when `$SHELL` is unset) and merged over the desktop process's
  environment. A shell that fails or times out offers nothing and sets
  `notice`; it is not an error. Local `run_command` is unchanged. The names
  are filtered by `env_deny` (patterns, `*` wildcard) and, when set,
  `env_allow`; nothing is preselected. At most `env_limits.max_vars`
  variables and `max_bytes` (names plus values); over that the send rejects
  `env_too_large`. The values go only into the begin call's `env`.
- **Policy.** Preview and send need the device policy's `local_work.allowed`
  and `local_work.cloud_handoff` (`cloud_handoff_disabled`). The server
  checks the platform ceiling and the project setting at begin.
- **Cancel.** A failure after begin (the begin answer's caps, an upload or
  publish failure, `handoff_cancel`) cancels the handoff on the server
  (`DELETE workspace_handoff`, accepted in `HANDING_OFF`, contract §6.3), so
  the thread is `LOCAL` again at once.
- **Send.** The snapshot is the checkpoint set (tracked plus untracked,
  not ignored) built in a temporary index: the folder's index, `HEAD`,
  stash and working tree are not changed. The mandatory exclusions,
  `path_deny`, `.eliteaignore` and `leave_on_laptop` apply to tracked files
  too. History mode `none`: an orphan base, an orphan upstream (the remote
  URL without credentials), the snapshot. A secret finding rejects with
  `secret_found` (`details.findings`), before any request; there is no
  override: leave the file on the laptop or edit it. A cap rejects with
  `handoff_too_large` (`details` = `caps`), checked against the defaults
  before begin and against the begin response's `limits` before upload.
  When the project's remaining cloud storage (`project_workspace_bytes_left`)
  is the ONLY cap over, the code is the server's `workspace_quota_exceeded`
  instead, with the same `caps` plus `details.bytes_left` and
  `details.bytes_needed`; any other cap, alone or with the quota, stays
  `handoff_too_large`. A publish that meets a busy thread (`409
  thread_busy`) is sent again unchanged by the store client for up to 30 s
  (it is never a conflict); after that the error code is `thread_busy`.
  The workspace is held (`workspace_busy`) while a send runs. Server codes
  pass through (`local_turn_in_progress`, `handoff_in_progress`,
  `thread_executor_is_cloud`, `workspace_quota_exceeded`,
  `history_mode_not_allowed`, …). A folder inside a repository but not its
  top level is refused (`handoff_unsupported`), so is a sha256 repository
  (`unsupported_object_format`).
- **Read-only.** While a thread is not `LOCAL`, `agent_turn_start` with its
  UUID rejects `thread_executor_is_cloud` and `handoff_status` answers
  `read_only: true`; the UI shows the transcript read-only.
- **Take back.** `handoff_reclaim`, then `handoff_preflight` once the state
  is `RECLAIMING` (else `handoff_not_reclaimed`). The preflight verifies the
  segment (`integrity_failed` for a tampered one), merges the sent tree, the
  folder and the cloud's tree at turn `up_to_turn` with the shared apply
  engine (the one `worktree_merge_*` uses), and writes nothing to the folder
  or any ref. Tree-based, so a `HEAD` that moved since the send is the same
  algorithm. `fast_path`: the folder is as at send; `clean_merge`: both
  sides changed other lines or files. Both offer `apply`: the result lands
  as uncommitted changes (`HEAD` and the index untouched), the cloud commits
  up to `up_to_turn` are kept on `elitea/cloud/<first 8 of the UUID>`, and a
  checkpoint is taken first (`checkpoint_id`, for `handoff_undo`).
  `conflicts`: `apply_with_markers` (conflicted text files get conflict
  markers; a binary conflict keeps the folder's file and is listed as
  `binary_conflict`), `worktree` (the cloud's tree beside the folder,
  `<folder>-elitea-cloud-<short>`) and `discard` (`modes`); the worktree
  gets the folder's excluded files (`.env`, keys; `copied`) and opens as a
  workspace (host git trusts a linked worktree of an open workspace).
  `files` are the per-file diffs of what the take-back writes (with markers
  for `conflicts`; 256 KiB of diff text at most, text files only;
  `diffs_truncated`). `handoff_apply` refuses with
  `folder_changed_since_preflight` when the folder moved after the
  preflight (an excluded file the cloud created that now exists locally
  counts: it is never overwritten), `invalid_request` for a mode not in
  `modes` (`merge_conflicts: …` for `apply` on conflicts), and
  `path_in_the_way` when something the snapshot does not hold (an ignored
  directory) is where the result puts a file, or a file where it needs a
  directory; each before anything is written or checkpointed, and each
  keeps the preview (apply it again, or in another mode). Deletions go
  first and the directories they empty are removed, so a directory the
  cloud turned into a file (or the reverse) lands. Excluded paths (the
  send's `excluded[]` included), denied paths, symlinks and submodule
  entries are never deleted or overwritten (`skipped_paths`, each with its
  reason); a path `path_deny` blocks since the send is left out of the
  base and the cloud's tree too, so the cloud's change to it is a
  `path_deny` skip, never a conflict. A file the cloud created that the
  exclusions match is written only where no local file exists. Conflict
  markers name the sides: `<<<<<<< your folder` and `>>>>>>> cloud`
  (`task worktree` for `worktree_merge_apply`).
- **Up to turn k.** A turn is a change: a cloud turn that changed files
  (one commit; `cloud_turns` counts them, and the dialog says "change").
  With `up_to_turn` k below `cloud_turns`, the take-back applies change k's
  tree and imports the conversation up to the answer that made change k;
  every later answer, with a commit or without, is not local history
  (`turns_not_taken`), and the agent's session leaves those message groups
  out of every later seed (`sessions.sqlite` `seed_skips`), so the agent
  never sees them. The release
  ends the cloud copy (the server takes no second take-back from `LOCAL`),
  so their work is kept as commits on the local branch `rest_branch`
  (`elitea/cloud/<short>-after-turn-<k>`), and the dialog warns that their
  conversation goes with the cloud copy when its grace ends.
- **The remaining turns.** An `apply` (or `apply_with_markers`) up to turn
  k releases with `turns_not_taken`, so the server keeps the cloud copy's
  remaining turns until its grace ends (`rest_pending`); the record stays,
  `LOCAL` (not read-only), and `handoff_status` answers `rest_turns`. "Take
  back the remaining turns" is `handoff_reclaim` with `rest: true`, then
  `handoff_preflight` (it answers `from_turn: k`) and `handoff_apply` as
  usual: the merge is `(tree(C_k), the folder, tree(C_N))`, so only what
  turns k+1..N changed lands, on top of the person's edits since; their
  commits are replayed onto the first take-back's `C'_k` and kept on
  `elitea/cloud/<short>-turns-<k+1>-<N>`; only their answers are imported,
  and the seed boundary the first take-back kept is lifted. The segments
  are fetched as the store's chain (a `COMPACT`, then `PUSH` segments,
  every prerequisite proved before a pack is read). After a `worktree` or
  `discard` up to turn k nothing is kept. A release the server refuses for
  good drops the record and lifts the seed boundary too: no turns are kept
  for later. A rest take-back left unreleased for an hour goes back to
  `LOCAL` on the server with the rest still pending (a new epoch);
  `handoff_status` follows it, and the late release is refused.
- **Release and history.** The release's outcome is the server's:
  `applied` for `apply` and `apply_with_markers` (the folder took the
  cloud's changes), `worktree`, `discarded`. `handoff_apply` releases the thread and imports
  its cloud turns (up to the chosen turn) into the thread history (`StoredTurn.origin: "cloud"`,
  changed files from the cloud commits' diffs). A release the server did
  not acknowledge (`released: false`) is kept and sent again by the next
  `handoff_status`; until then the thread stays read-only. A release the
  server refuses for good (`release_refused`: `handoff_erased` when the
  cloud copy was erased meanwhile, `stale_epoch`, `handoff_not_found`,
  `invalid_handoff` or `invalid_request` for a body it will never take) is
  not kept: the thread follows the server's state (`LOCAL` after an erase,
  so `released` is `true` and the cloud turns are still imported). The
  release carries the epoch the preflight read, so a take-back asked while
  a cloud turn ran (202 `reclaim_pending`, `RECLAIMING` one epoch later)
  releases with the later epoch.
- **Send while running** (ADR-0045 decision 8, U5). A send of a thread
  whose own turn runs here does not cancel it. First the send's own checks
  run on a snapshot read without the claim (secret scan, includes to
  confirm, env limits, the policy's caps): a send they refuse never stops
  the turn. Then the host emits the phase
  `stopping`, asks the turn to stop at its next step boundary (the adk
  steering safe point: the step's tool results are in history, the next
  model request is not sent), waits for the turn to commit (`done` with
  `handed_off: true`, the `status` note `handoff_stopped`; an empty answer
  reads "The agent stopped here to continue in the cloud."), then claims
  the workspace (retried for up to 10 s while the commit lets it go) and
  sends. Request, claim and withdraw are one atomic state: a cancel while
  it waits withdraws the stop only if the run has not claimed it. Once a
  stop is requested, any end that would start a local continuation (the
  step limit, the tool-call cap a grant continues, a goal check that would
  go on) ends as handed off instead; an end that ends the chain
  (`completed`, `failed`) settles as usual and the send goes without
  `continue`. A stopped turn starts no local continuation and writes no
  `chain_outcome`; its resume record stays until the send settles. A send
  that lands forgets it. A send that fails or is cancelled after the stop
  resumes the run here at once (`turn_continued` with `kind: "resume"`,
  `resumed_after_send: true`; the error message says so). If the
  continuation is refused the chain ends (`chain_ended`); any other failure
  keeps the record for the resume loop and offers **Continue**. Both come
  with a native notice. `complete` carries
  `continue: {prompt, mode, grant}` — the prompt is the run brief's
  continuation prompt, else "Continue where you left off."; `mode` is
  `build`, `plan` or `bypass`; `grant` (unattended turns only) is the
  turn's `{grant_id, continue_step_limit, goal_check, chain?,
  chain_root_execution_id}` — and `take_back_when_done`. A plan-mode turn
  is never sent with `continue` (a cloud turn has no plan mode): the
  thread waits in the cloud, and `continue_refused` says why. A refusal of
  the continue alone is answered by completing again without `continue`,
  and the send succeeds with `continue_refused` set. The refusals are
  422 `unattended_grant_refused`, 422 `continue_refused` (`reason`
  `mode`), 409 `chain_limit_reached`, 409 `chain_ended`, 503
  `handoff_unavailable` and `invalid_handoff`. A complete without
  `continue` after a stopped unattended turn carries
  `stopped_chain_root_execution_id`, so Main ends that chain `waiting`. A turn
  waiting on a person's answer (an approval, "Continue?" at the step
  limit) reaches the boundary only once that is answered or times out.
- **Take back when done** (ADR-0045 decision 8, U5). A send with
  `take_back_when_done` writes a record before `complete` (`threads.sqlite`
  table `take_back_threads`, schema 5: thread, owner, workspace, project,
  title, when, the last notice's key, `phase`); it survives a restart and is
  dropped by a take-back's acknowledged release, an erase, or a thread
  found `LOCAL`. The host looks at its recorded threads when a cloud
  `run_finished` arrives (`handoff_run_finished`), at startup, at sign-in
  and every 5 minutes (catch-up, from `handoff_status`'s `last_cloud_run`;
  an older server without it follows the notification's outcome). A
  completed run whose thread is not `CLOUD_RUNNING` or `HANDING_OFF` is
  taken back: reclaim, preflight, then by the preflight's outcome —
  `fast_path` and `clean_merge` apply to the folder, `conflicts` open as a
  worktree, `error` is not taken back (the person is told; the record
  stays). An apply refused for any reason but `workspace_busy` falls back
  to a worktree. `reclaim_pending` and `workspace_busy` wait for the next
  look, silently. The record's `phase` (`reclaim_pending`, `reclaimed`)
  remembers a take-back that began: a later look that finds the thread
  `RECLAIMING` (which has no `last_cloud_run`) goes on from the preflight. Each result is a native notice, shown even while the
  window is focused: "Took back {title}", "Opened {title} as a worktree"
  (with why), "Could not take back {title}"; a run that `failed`, is
  `waiting`, hit its `limit_reached` or was `cancelled` is noticed once per
  run and not taken back.
- **Records.** What take-back needs is kept in the app data
  (`handoff/threads/<uuid>.json`, owner-only); a shadow repository in
  `handoff/shadow/`. Nothing is written into the folder but the take-back's
  own files.
- **Store URLs.** The upload grant's `put.headers` are all sent (on S3 and
  RustFS they bind `x-amz-checksum-sha256`, so the store refuses a PUT
  without it or with other bytes). Main answers its streaming facade and
  the multipart completion as origin-relative paths (`/api/v2/…`); they
  are resolved against the deployment and carry the bearer. A presigned URL
  on another host never does.

### Cloud handoff: live run

`src/handoff_live_tests.rs` runs this host against a real elitea-main
(ignored by default). It covers policy → preview → send of a repository
with staged, unstaged, untracked, ignored, excluded (`.env`, a project
pattern) and explicitly included files and a harvested env variable; the
state and the web's take-back request (its notification row); a cloud turn;
take-back (reclaim, preflight with diffs, apply, release, import into the
thread history, undo); take-back while a cloud turn runs; cancel during
`HANDING_OFF`; erase in `CLOUD_IDLE`; an erase that beats the release; a
stale epoch; and the quota. It needs:

- elitea-main with a database (migrations applied) and an S3-compatible
  store whose bucket reports default encryption (or the operator
  attestation for a store that cannot report it); the platform
  `cloud_executor` section enabled with `env_harvest` and
  `allow_user_include`, the native client policy's `local_work_allowed` and
  `local_work_cloud_handoff`, and a project `cloud_executor` setting with
  `{"enabled": true, "env_harvest": true, "exclusions_add": ["secrets/**"]}`;
- a native access token (`elnat_…`) of a project member with
  `models.chat.messages.create`, and optionally a second member's;
- `ELITEA_HANDOFF_LIVE_SIM`: the cloud-turn simulator, a program that plays
  the cloud executor until the worker serves workspace turns. Its source is
  `services/elitea-main/cmd/handoff-live-cloudturn/main.go`: it drives Main's
  `workspacehandoff` and `workspacestore` services, which are `internal`
  packages, so it has to sit inside the elitea-main module (as the other
  `cmd/` tools do). It is behind the `handoff_live` build tag, so
  `go build ./...`, vet, lint and CI never compile it. Build it from a tree
  that has the handoff server (PR #1294, or main once it merged):

  ```sh
  cd services/elitea-main && go build -tags handoff_live -o /tmp/cloudturn-sim ./cmd/handoff-live-cloudturn
  ```

  (Without the server packages the tagged build fails on the imports; that
  is why the tag exists on this branch.) `-project P -conversation UUID
  -bundle FILE -commit SHA [-hold FILE]` writes a question and an answer,
  starts the cloud turn on the answer, uploads and publishes
  `refs/elitea/cloud` as `cloud_executor` and ends the turn (after FILE
  exists, with `-hold`), printing `{state, epoch, cloud_sha, seq,
  execution_id, answer_uuid, answer_meta}`; `-sql QUERY` prints rows as a
  JSON array of arrays of strings. It runs with Main's `DATABASE_URL` and
  S3 storage environment (`STORAGE_BACKEND=s3`, `STORAGE_CONTAINER`,
  `S3_*`).

```sh
ELITEA_HANDOFF_LIVE_URL=http://127.0.0.1:39880 ELITEA_HANDOFF_LIVE_PROJECT=<project guid> \
ELITEA_HANDOFF_LIVE_TOKEN=elnat_… ELITEA_HANDOFF_LIVE_OTHER_TOKEN=elnat_… \
ELITEA_HANDOFF_LIVE_SIM=/path/to/cloudturn-sim \
cargo test --lib handoff::tests::live -- --ignored --test-threads=1
```

The quota case narrows the project setting to `max_project_workspace_gb: 0`
for one send and restores it.

CI runs all of this: the `handoff-journey` job of `ci-web-e2e.yml` brings up
the full standalone stack and runs `deploy/scripts/handoff-live.sh run`
(overlay `deploy/docker-compose.handoff-live.yml`: an encrypted RustFS bucket
and no presigned URLs; the script seeds the policy sections, the project
setting and a native device session, builds the simulator and runs the tests).
The send → cloud turn → web reads → take back journey also asserts what the
web's "Files changed" reads: the simulator takes `-changes FILE` (a JSON array
of `{scope, path, from_path, status, additions, deletions, diff}`, the worker's
`WorkspaceRecordChanges` payload) and records it as the first cloud turn, and
the test reads the banner state, `workspace_handoff_changes`,
`workspace_handoff_diff` and the conversation as the browser does. The job runs
on a change to the handoff code (`reaches-handoff` in
`scripts/ci/e2e-lane-filter.sh`), on main's nightly run and on dispatch.

## App and native shell (`src/platform.rs`, `src/local_commands.rs`)

| Command | Arguments | Result |
| --- | --- | --- |
| `app_platform` | — | `AppPlatform` (below). Never rejects. |
| `context_menu_show` | `{request_id: string, items: Item[]}`; `Item` is `{id, label, enabled?}`, `{separator: true}` or a submenu `{label, enabled?, children: {id, label, enabled?}[]}` (one level) | `null`, once the menu is closed — pops the OS's native context menu at the cursor (`src/context_menu.rs`). The outcome arrives on `app://context-menu` as `{request_id, id}`: `id` is the id the page gave the item, or `null` when the menu was dismissed (sent by the host ~150 ms after the menu closed with no choice). The page ignores events whose `request_id` is not its own. `request_id`: ≤ 64 chars of `[A-Za-z0-9_-]`. At most 60 choosable items across the menu and its submenu; a non-separator needs a unique `id` (≤ 64 chars) and a `label` (≤ 120); rejects with the reason for anything else. |
| `activity_cloud_run` | `{conversation_uuid: string, running: boolean, waiting?: boolean, workspace_id?: string, workspace_name?: string}` | `null` — the page tells the host a cloud turn of this window is streaming (`running`) and/or waits on the person (`waiting`: an approval or continue prompt); both `false` ends it (completion and errors both send that). The menu-bar item shows it like a local turn (`◐ m:ss`, a "Running in cloud" entry); a waiting thread counts in `⚠ n`, adds an "Approve in cloud" entry and is counted on the Dock badge with the local approvals. A click sends `focus_turn`. The chat stream to a cloud thread runs in the page (the web chat transport), so the host cannot see it itself. |
| `platform_notice_show` | `{title: string, body: string, notification_id?: string, event_type?: string, origin?: string}` | `null` — the page saw a new platform notification (the bell's SSE stream) and asks the host to show it as a native notification (`src/notices.rs`). The optional fields name the notification: the host shows one notice per `notification_id` (≤ 64 characters; the last 512 are remembered; a longer or absent id is not remembered), and none for an `event_type` of `run_finished` (ADR-0045 decision 5) whose `origin` is not `cloud` — a chain that ran on this computer was already noticed when its last turn ended. Neither is an error. Checked before anything else: a `title` over 120 characters or a `body` over 1000 (counted in characters, not bytes) rejects with the reason. Then both are sanitized — control characters (newlines and tabs included) and bidi embeddings/overrides/isolates (U+202A–U+202E, U+2066–U+2069) removed, whitespace runs collapsed to one space, trimmed — and a title empty after that rejects (`"a notice needs a title"`); the body is shown cut to 120 characters ending in `…`. Resolves `null` without showing anything while the main window is focused and visible (the same check as the host's own notifications) or when the OS refused notifications (asked once, on the first notification). A click only activates the app (no click callback on desktop). |
| `platform_notice_badge` | `{unread: number}` (u32) | `null` — the number of unread platform notifications (send it whenever it changes, `0` once read or on sign-out). The Dock badge shows open approvals + waiting cloud threads (`activity_cloud_run`) + this, capped at 999 per source; the badge is only redrawn when the number changed. Never rejects (a non-integer or negative `unread` fails argument parsing). |
| `reveal_path` | `{workspace_id, path}` | `null` — shows the file or folder in Finder / the file manager. |
| `open_path` | `{workspace_id, path}` | `null` — opens it with its default app. |
| `doctor_run` | `{scope?: "local"}` | `Check[]` — the Doctor's checks (README, "Diagnostics"); `"local"` checks this computer's files only (no network: what the launch notice uses). Never rejects. |
| `doctor_fix` | `{fix_id, confirm?: boolean}` | `{message}` — applies the repair a check named in `fix_id`, then the UI runs the checks again. A check with `fix_confirm` names what its repair deletes: the UI shows it and passes `confirm: true` only once the person confirmed; without it that repair is refused and nothing is deleted. Rejects with the reason when the repair fails or `fix_id` is unknown. |
| `app_ready` | — | `AppCommand[]` — the page now listens to `app://command` (call it once the listener is live); the commands the host sent before that, oldest first. Never rejects. |

```ts
type Check = {
  id: string;            // credentials, dir.config, dir.data, dir.logs, history, sessions, workspaces,
                         // index.<workspace id> (one per workspace with a local index),
                         // deployment, session, local_work, pending_revokes
  title: string;
  status: "ok" | "warn" | "fail";
  message: string;       // for a person; never a secret
  fix_id?: string;       // credentials.tighten | credentials.move_aside | dir.tighten.{config,data,logs}
                         // | history.tighten | history.move_aside | sessions.tighten
                         // | sessions.move_aside | workspaces.drop_missing
                         // | workspaces.move_aside | revokes.retry
                         // | index.tighten:<workspace id> | index.move_aside:<workspace id>
                         // | index.rebuild:<workspace id> | index.refresh:<workspace id>
  fix_label?: string;
  fix_confirm?: string;  // what the repair deletes; ask before passing `confirm: true`
};
```

The repairs go through the app's own paths. `workspaces.drop_missing`
removes each folder that is **gone** (its parent folder is there, it is not,
and it is not on a `/Volumes/<drive>` that is not connected) exactly as
`workspace_remove` does — refused while a turn runs in it (named in the
message, left in the list), its remembered approvals, undo checkpoints, kept
turns and thread history deleted — and only with `confirm`. A folder the OS
will not let the app read (macOS privacy protection, permissions) is reported
with how to allow it (System Settings › Privacy & Security › Files and
Folders, or Full Disk Access) and one on a drive that is not connected as
unavailable; neither is ever offered for removal. `credentials.move_aside`
moves the file aside, then signs out on this computer as `host_sign_out`
does (cached token and unsaved session forgotten, every turn cancelled and
forgotten, the webview's data cleared and `signed_out` sent on
`app://command`); the moved file is not trusted, so it is never read and its
session is not revoked on the server (the message says so).

A workspace's local index (its directory, `index.sqlite`, `-wal` and `-shm`:
owner-only, not a symlink; `PRAGMA quick_check`; schema version) is checked
when the workspace has one: `index.tighten` restricts it to you,
`index.move_aside` closes it and moves its directory aside (it is off until
turned on again), `index.rebuild` (only with `confirm`) closes it, deletes it
and turns it on again so it is built from nothing. One turned on whose last
build is more than 24 h old while its folder is not watched is a warning,
and `index.refresh` refreshes it (as `index_refresh`). One written by a newer app
asks for an update and has no repair. The workspace id after the `:` must
name a workspace in the list.

```ts
type AppPlatform = {
  os: "macos" | "linux" | "windows";
  titlebar_overlay: boolean;      // the web content runs under the title bar (macOS): draw a
                                  // `data-tauri-drag-region` and leave room for the window controls
  traffic_light_inset_px: number; // room to leave on the left of the top bar (90 on macOS, else 0)
  vibrancy: boolean;              // the window is transparent over the system sidebar material
                                  // (macOS): a sidebar painted transparent shows it
};
```

`path` of `reveal_path` / `open_path` is **workspace-relative** (`""` or `.`
is the workspace folder itself; a trailing `/` is ignored). The host
resolves it through the same confined view as the agent's tools: an
absolute path, a `..` escape, a symlink (or an in-workspace symlink on the
way that leads out) and a `path_deny` match are refused with
`invalid_request`; a missing path with `not_found`. Also
`local_work_disabled`, `workspace_unknown`, `workspace_unavailable`.
`open_path` refuses with `open_refused` anything the OS would run rather
than show (an app bundle, a script — `.command`, `.sh`, `.py`, … —, an
installer, a file with an execute bit): offer `reveal_path` instead. An OS
failure rejects with `os_refused`. The webview's drag region works through
`core:window:allow-start-dragging` and `core:window:allow-internal-toggle-maximize`
(double-click to zoom); `core:window:allow-set-theme` lets the UI make the
native window follow its light/dark mode; `core:window:allow-set-focus`
lets it bring an inspector tab's own window (`panel-<tab>`) to the front.
Those are the only window permissions granted.

An inspector tab opens in a window of its own through
`window.open("about:blank#elitea-panel=<tab>")` (`<tab>`: lowercase letters
and dashes). The host creates the native window `panel-<tab>` for it (one per
tab: asking again raises it), titled after its document, its size and
position remembered by the window-state plugin. The window shows the empty
same-origin document the page fills itself; it may not navigate, and no
capability names its label, so it has no IPC of its own. Every other
`window.open` is refused. `log:allow-log` (`plugin:log|log`) lets the UI append
scrubbed diagnostics to the host log file (README, "Logs").

### `app://command`

Menu items, shortcuts and OS actions that the UI must carry out arrive as
one event, `app://command`, emitted to the `main` window:

```ts
type AppCommand = { id: string; args?: object };
```

| `id` | `args` | Sent when |
| --- | --- | --- |
| `new_thread` | — | File ▸ New Thread (⌘N / Ctrl+N) |
| `settings` | — | Elitea ▸ Settings… (⌘, ; File ▸ Settings… on Linux/Windows) |
| `command_palette` | — | View ▸ Command Palette… (⌘K) |
| `toggle_sidebar` | — | View ▸ Toggle Sidebar (⌘\\) |
| `toggle_changes` | — | View ▸ Toggle Inspector (⌘⌥\\) |
| `back` | — | View ▸ Back (⌘[) |
| `forward` | — | View ▸ Forward (⌘]) |
| `send_to_cloud` | — | Thread ▸ Send to Cloud… (⇧⌘U): open the Send to cloud sheet of the thread on screen. |
| `open_in_chat` | — | Thread ▸ Open in Chat: open the thread on screen in the web chat. |
| `toggle_plan` | — | Thread ▸ Plan Mode (⇧⌘P): switch the composer between Act and Plan. |
| `choose_agent` | — | Thread ▸ Choose Agent… (⌘L): open the composer's agent picker. |
| `toggle_browser` | — | Thread ▸ Browser (⇧⌘B): open or close the thread's browser pane. A menu accelerator, so it works while the page has focus. |
| `index_settings` | — | Folder ▸ Index Settings…: open the folder's index settings (inspector, Index). |
| `handoff_settings` | — | Folder ▸ Handoff Settings…: open the folder's cloud handoff settings. |
| `workspace_opened` | `{workspace_id: string}` | A folder became (or already was) a workspace through File ▸ Open Folder… (⌘O), a drop on the window, or a drop on the dock icon / "Open With" in Finder. One event per folder; the workspace is already in `workspace_list`, so the UI selects it. |
| `workspace_open_failed` | `{message: string}` | One of those folders could not be opened (the first failure; a message for a person). |
| `files_dropped` | `{paths: string[]}` | Files (not folders) were dropped on the window: their **absolute** paths, in drop order. The host does nothing else with them; the UI attaches the images among them to the composer with `attachment_add`, and a path inside a workspace can be made relative against `Workspace.path` (e.g. for `mentions`). |
| `run_diagnostics` | — | Help ▸ Run Diagnostics…: open the Doctor. Sent live, never queued (the connect screen listens without `app_ready`). |
| `signed_out` | — | The session ended on this computer outside a sign-out the page asked for (the Doctor moved the stored sign-in aside): drop what the page shows of it (the desktop shell reloads to the connect screen). Sent live, never queued. |
| `focus_turn` | `{workspace_id: string, turn_id: string}` | A running or waiting turn was chosen in the menu-bar item's menu (see below): show its folder. (A notification click still only activates the app: the notification plugin has no click callback on desktop.) |

**Activity contract.** Two places fold the agent, index and handoff streams
into "what is running now": the host (`src/activity.rs`: the menu-bar item and
the Dock) and the web feed (`widgets/desktop-shell/model/activityFeed.store.ts`:
the activity island). They follow ONE set of rules, so they cannot drift; change
both together:

- A turn is running from its first `status` with phase `resolving`, `starting`,
  `running` or `committing`, and from an `approval_request`.
- A turn ends at `done`, at an `error` event, or at a `status` with phase `done`,
  `cancelled` or `error` — a turn refused at the start sends `error` and
  `status` `error` and never `done`. (The web feed keeps a turn listed after
  that only while its commit is pending or failed.)
- An approval waits from `approval_request` until `approval_respond` answers it,
  an `approval_closed` names its `request_id` (the host closed it at its wait),
  or its turn ends. No other event closes it: a `tool_result` or a `text_delta`
  says nothing about which approval it was.
- Index progress: `Parsing <m> files` in an `index://event` message sets the
  total and resets the count; `Processed <n> files` sets the count; leaving the
  `building` state clears it. (Web: `foldProgress`, `features/workspace-index/
  model/progress.ts`; host: `ActivityState::observe_index`.)
- A cloud turn streaming into the window runs from `activity_cloud_run(running: true)` until both `running` and `waiting` are false (completion and errors both end it); it waits on the person while `waiting` is true, which counts like an approval; web: `cloudRuns` in the feed.
- A send to the cloud runs until its `handoff://event` phase is `complete`,
  `cancelled` or `error`; its bar is `done` of `total` (indeterminate when
  `total` is 0).

**Menu-bar item and Dock** (`src/activity.rs`, host-side; the page does nothing for
them). The host folds the same `agent://event`, `index://event` and
`handoff://event` streams the window gets: the menu-bar item's title is
`⚠ n` while n approvals wait, else `◐ m:ss` (the longest-running turn), else
only the icon; its menu lists the waiting approvals (tool and folder, never a
command or a path) and the running turns, then Show / Quit, and choosing a
turn shows the window and sends `focus_turn`. While a turn runs its menu
also says "Keeping the computer awake" (and so does its tooltip). The Dock's
progress bar follows a send to the cloud (`done`/`total`), else the index
builds (files read of files to read; indeterminate until that is known), and
is removed when they end.

**Keep awake, close and quit** (`src/keep_awake.rs`, `src/window.rs`,
ADR-0045 decision 7). While one or more local turns run (a chain holds it
between its turns too), the host holds one OS power assertion against
**idle** sleep only: `IOPMAssertion` `PreventUserIdleSystemSleep` on macOS,
`SetThreadExecutionState(ES_CONTINUOUS | ES_SYSTEM_REQUIRED)` on Windows,
logind `Inhibit("idle", …, "block")` on Linux. The last turn's end (or
panic, or cancel) releases it. The display may still sleep, and the person
can still put the computer to sleep. A worker thread of the host makes and
ends the assertion; a turn's start and end only change the count, so a slow
OS call (D-Bus on Linux) never holds up a turn, the window's close or the
quit. Closing the window while a turn runs hides it on macOS (always, in
fact) and on Windows (the tray shows it again), and minimizes it on Linux
(many Linux desktops show no tray icon); with no turn running it closes on
Windows and Linux. Quit (the menu, the tray, ⌘Q / Ctrl+Q) while a turn runs
asks first, in a native dialog ("Quit Elitea?", **Quit** / **Keep
running**); a restart for an update (`RESTART_EXIT_CODE`) does not ask. At
exit the history writer (the thread history and the resume records) is
flushed before and again after the wait for the turns' commits.

**Open Folder… is host-side**: the menu item runs the native folder picker
in the host (the same picker and `WorkspaceStore::add` as `workspace_open`)
and then sends `workspace_opened`; there is no `open_folder` command id for
the UI to handle. Cancelling the picker sends nothing. Menu-forwarded ids
also bring the window forward first. Nothing is lost before the page
listens: until it calls `app_ready`, commands wait in the host (the newest
64), and `app_ready` returns them — a folder dropped on the dock icon while
the app starts is selected once the UI is up. A page (re)load holds commands
again until the new page calls `app_ready`. In the desktop build the
UI should not also bind these shortcuts in the page: the menu accelerator
fires the command, and a page keydown handler for the same keys could run
the action twice.

Standard actions are the OS's own and never reach the UI: Edit's
undo/redo/cut/copy/paste/select all, Hide, Minimize, Zoom, Full
Screen, Quit (the host's own item: it asks first while a turn runs), Close Window (on macOS it hides the window; the dock icon shows
it again), the zoom items (Actual Size ⌘0, Zoom In ⌘=, Zoom Out ⌘-, the
host sets the webview zoom), Reload ⌘R (debug builds only) and Help ▸
Elitea Help (opens `<deployment>/docs/` in the browser when connected).

Notifications and the dock badge are the host's own, from the
`agent://event` stream (README, "Native features"); the UI does nothing
for them, except for platform notifications, which only the page sees: it
reports them with `platform_notice_show` and `platform_notice_badge`
(above), and the host still decides whether to show them.

## Language servers (`src/d0/lsp.rs`, `libs/rust/local-tools/src/lsp/`, #1236)

Edits (`write_file`, `edit_file`, `multi_edit`, `apply_patch`) in a local
turn report the errors they introduced, from language servers found on the
person's `PATH` (rust-analyzer, typescript-language-server,
pyright-langserver, gopls; never downloaded) for the languages whose marker
is at the workspace root (`Cargo.toml`, `package.json`/`tsconfig.json`/
`jsconfig.json`, `pyproject.toml`/`setup.py`/`setup.cfg`, `go.mod`). The
tool result gains an additive `diagnostics` field, `{status: "ok" |
"timeout" | "unavailable", new_errors: {path, line, col, severity, code?,
message}[], total_errors_in_file: number, truncated?: true, message?:
string}` (at most 20 entries in 4 KiB; a missing server is reported once,
as `unavailable` with its `message`), and the turn is offered the
local-only `diagnostics` tool (read-only, allowed by default). The edit
never fails because of diagnostics.

A server starts on the first edit of one of its files, under the OS sandbox
with the workspace **read-only**, the network (loopback too) **off**, the
session's deny list and `path_deny` hidden, in its own process group with
the scrubbed command environment; it writes only its cache under the
session's temporary directory. It never starts where that sandbox is
`partial` or `none`, nor while the policy turns commands off (`shell`). It
stops after 10 minutes unused, when the workspace's session ends (policy
change, sign-out, quit) and when diagnostics are turned off; at most two
run per workspace. Settings: `diagnostics` and `diagnostics_wait_ms` in
`workspace_agent_settings_*` (host data, never the folder).

A language found unavailable (its server missing) is tried again by a
turn that starts at least a minute later, or at once when the settings
change; a `PATH` lookup that found nothing is done again at each turn.

| Command | Arguments | Result |
| --- | --- | --- |
| `lsp_status` | `{workspace_id}` | `{seq: number, statuses: {language, state, message?}[]}` — the servers of the workspace's session now (`[]` before its first turn), reflecting every `lsp://event` with a smaller `seq`: the chip seeds itself from it when it mounts. Rejects `workspace_unknown` |

`lsp://event`, one per change of a server's state:

```ts
type LspEvent = {
  workspace_id: string;
  seq: number; // grows across the app's lifetime (every workspace, every session): an event with a smaller seq than the chip shows is older
  kind: "lsp_status";
  payload: {
    language: "rust" | "typescript" | "python" | "go";
    state: "starting" | "ready" | "unavailable" | "crashed" | "stopped";
    message?: string; // why it is unavailable or stopped
  };
};
```

## Browser pane (`src/browser_pane.rs`, ADR-0048 decisions 1–2, #1588)

One page per Local work thread, shown in the thread's inspector tab
Browser (⇧⌘B). The page is a native **child webview** of the main window
(`Window::add_child`, tauri `unstable`), labelled `browser-<thread_id>`,
that the host lays over the rectangle the UI reports. It is in no
capability file, so the page has **no IPC** (the capability names the
`main` webview by label, not the window); every control is the bundled
UI's, outside the page rectangle. At most four pages live at once (the
least recently used is closed, `closed` event); the site data stays.

**Navigation guard** (top level, frames, redirects and new windows):
`https:` always; `http:` only with the client policy key
`local_work_browser_http` (ADR-0048 decision 8, #1590); `about:blank`/
`about:srcdoc`; `blob:` judged by its origin. Refused: every other scheme
(`file:`, `tauri:`, `asset:`, `javascript:`, `data:`, …), user info in the
URL, `localhost`/`*.localhost`/`*.local`/`*.internal`/`*.home.arpa` and IP
literals the egress guard classes as private (unless
`local_work_browser_private_network`) or forbidden
(`libs/rust/egress-guard`), and a host that `local_work_browser_deny_domains`
names or a non-empty `local_work_browser_allow_domains` does not (`refused`
reason `domain`). With `local_work_browser` (or local work) off,
`browser_open` rejects `browser_disabled`. The agent's browser tools are
offered only with `local_work_browser_agent` too; each call is decided by the
rules engine (`elitea-local-tools` approvals, `BrowserRead`,
`BrowserNavigate`, `BrowserAct`), on the page the pane shows NOW (the
driver's current address, not the agent's last snapshot; a ref act on
another site than that snapshot's is `stale_ref`). A submit or an upload is
an `approval_request` with `can_remember_thread` and `site` (answered
`allow_thread`: allowed for that host AND that effect for the rest of the
thread); a download (a link with a `download` attribute, or "download" or
"export" in its name) is asked every time and never remembered. A buy, pay,
delete, send or sign control is asked every time. `browser_press` is decided
against the focused element the driver reads first (Enter or Space on "Place
order" is a buy); when the focus cannot be read, Enter and Space (modified or
not) are asked every time. Plan mode denies navigating and acting. While an
agent turn drives the pane, a download starts only when the call that caused
it was approved as a download; any other is refused (the tool result says
so, and the same control is asked as a download next time). The person's own
downloads outside a turn are unchanged. An unattended grant's
`browser_submits` answers a submit or upload on its hosts (exchange kind
`browser_submit`, with `host`); bypass mode answers no browser submit,
upload or download in an unattended turn. A page that commits at an address
the guard refuses (a redirect path the navigation delegate missed) is sent
to `about:blank` with a `refused` event. A new window
(`target=_blank`, `window.open`) is not opened: the page navigates there,
the opener kept in history.

**Content rules** (macOS, #1634). The guard judges navigations only, so
each pane also gets a `WKContentRuleList` (`browser_pane::content_rules`)
that blocks EVERY load (subresources, `fetch`/XHR, WebSockets, frames) to
the same private names and to loopback, private and link-local address
literals. The pane is made at `about:blank`, the rules are installed
(`browser-driver-macos`, `native::install_content_rules`), and only then
is it navigated: no page loads before the rules apply. Rules WebKit
refuses close the pane, and `browser_open` rejects `browser_unprotected`
(fail closed). The rules are fixed when the pane is made: a policy change
applies to panes made after it. Windows and Linux block navigations only:
their subresource loads are not filtered yet (a follow-up).

**Residual gap.** Content rules match URLs, not resolved addresses: a
public name that resolves to a private address (DNS rebinding, or a record
that points inside) passes both the guard and the rules. A real fix needs
a filtering proxy, a separate decision.

**Site data.** Each thread has its own store. macOS 14+: a persistent
`WKWebsiteDataStore(forIdentifier:)`, its UUID kept in
`<data>/browser/stores.json`. Windows and Linux: a data folder per thread,
`<data>/browser/stores/<store id>` (the `WebView2` user data folder, or the
WebKitGTK website data manager's base folder; a `WebView2` folder still
locked at delete is retried at the next launch, which also deletes folders
the registry no longer names). macOS 12–13: a
non-persistent store (`incognito`), gone when the page closes. Deleted on
Forget site data (`browser_forget`), thread delete or archive (the UI calls
`browser_forget`), and sign-out (`host_sign_out`, `host_wipe`, the Doctor's
sign-out: all threads). A store still in use is retried at the next launch,
which also deletes stores the registry no longer names. Every permission
request (camera, microphone, location, notifications, …) is denied; no
autofill, no link preview, no drag-and-drop into the page.

**Downloads** go to `~/Downloads/Elitea/<thread_id>/` (a clash becomes
`name (2).ext`), never prompting; each one is a transcript card. The name
loses path separators, control and Unicode format characters (category
Cf: bidi overrides such as U+202E, zero-width marks, the BOM) and a leading
dot. On macOS a finished download gets `com.apple.quarantine`
(`0081;<hex time>;Elitea;<uuid>`: Gatekeeper checks it on first open) and
`com.apple.metadata:kMDItemWhereFroms` (its URL). A file that cannot be
quarantined is deleted and reported `success: false`. Two downloads of the
same URL in one pane are paired with their files first-in, first-out.

`rect` is `{x, y, width, height}` in the main page's CSS pixels (the host
scales it by the app's zoom).

| Command | Arguments | Result |
| --- | --- | --- |
| `browser_open` | `{thread_id, address, rect}` | `{url}` — opens the thread's page (or re-points it) at `address` (`example.com` means `https://example.com/`). Rejects `browser_invalid` (bad thread id or address), `browser_refused` (the guard; `message` says why), `browser_unprotected` (macOS: the content rules could not be installed, so the page was not opened), `browser_unavailable` (no main window) |
| `browser_set_rect` | `{thread_id, rect, visible}` | `null` — moves the page; `visible: false` hides it (another tab, a modal sheet, the tab in its own window). No page: no-op |
| `browser_go` | `{thread_id, action: "back" \| "forward" \| "reload" \| "stop"}` | `null`. Rejects `browser_closed`. Native on every system, so the page cannot override them: macOS `goBack`, `goForward`, `reload`, `stopLoading` on the WKWebView; Windows `WebView2` `GoBack`, `GoForward`, `Stop`; Linux WebKitGTK `go_back`, `go_forward`, `stop_loading`. Reload is `webview.reload()` everywhere |
| `browser_close` | `{thread_id}` | `null` — closes the page; its site data stays |
| `browser_forget` | `{thread_id}` | `{forgotten: boolean}` — closes the page and deletes the thread's store (`false`: it had none) |
| `browser_reveal_download` | `{thread_id, name}` | `null` — shows the downloaded file in Finder. Rejects `not_found`, `os_refused` |
| `browser_control` | `{thread_id, action: "get" \| "take_over" \| "hand_back" \| "decline" \| "watch" \| "unwatch", note?}` | `{control, reason, asked, watch, deadline_ms}` — the control pill (below), the state after the action. `note` (hand back only, at most 2048 bytes; trimmed, NUL bytes removed) rejects `browser_invalid` when longer. Take over while no turn drives, Decline with no request, and Hand back while the agent drives change nothing |

`browser://event`, emitted to the `main` webview:

```ts
type BrowserEvent = { thread_id: string } & (
  | { kind: "loading" | "loaded"; url: string }
  | { kind: "title"; title: string }
  | { kind: "refused"; url: string; reason: "scheme" | "http" | "private_network" | "forbidden" | "credentials"; message: string }
  | { kind: "download_started"; name: string }
  | { kind: "download_finished"; name: string; size: number | null; success: boolean }
  | { kind: "closed" } // the host closed the page (four live at most)
  | { kind: "control"; control: "idle" | "agent" | "user"; reason: string | null; asked: boolean; watch: boolean; deadline_ms: number | null }
);
```

**Control** (ADR-0048 decision 4, #1591; `src/browser_control.rs`). Who
drives the page: `idle` (no turn uses it), `agent` (from the turn's first
browser call), `user`. The `control` event fires on every change.

- **The person takes over** with Take over, or by clicking, pressing a key,
  scrolling or touching the page while the agent drives. On macOS the
  driver script reports trusted input (`isTrusted`) from its private
  content world to a message handler only that world can post to; the
  page can neither forge the report nor reach the handler. Text input
  (`beforeinput`, for an input method or dictation), paste and drop count
  too. Only the downs of the driver's own trusted clicks are ignored,
  one report each, within 300 ms. The agent's pending
  call answers `user_active` at once (a call already in flight is
  abandoned); its next calls answer `user_in_control`, except
  `browser_snapshot` and `browser_screenshot` while `watch` is on. A ref
  from before the person used the page answers `stale_ref`.
- **Hand back** returns the page to the agent. Its note becomes the
  person's message: it is steered into the turn at the next safe point.
- **The agent asks** with `browser_request_user`: `control: "user"`,
  `asked: true` and `reason` (at most 500 characters). Hand back answers
  the call `{status: "ok", note}`; Decline, or no answer within 10
  minutes (`deadline_ms`, Unix ms, shown in the banner; ADR-0048 names no
  figure, and the turn is blocked meanwhile, so not a rule ask's 30),
  answers `declined`. The person's input does not pause the question.
  Whether a hand back answers a question is decided in the same state
  change that ends it: a question asked during a hand back stays on
  screen.
- The turn ends: `idle`, `watch` off, a pending question declined. Each
  turn's toolset has its own id; only the turn that last called the pane
  ends its control, so an older turn finishing late leaves a newer one's
  pill and note sink alone.

Each browser call's tool step in the turn commit carries `browser_step`
(ADR-0048 decision 9, client contract 1.42): `v`, `tool`, `outcome` (`ok`
or the error code), `host` and `path` of the page (no query or fragment),
`ref` with its `role` and `name` (`path` segments that look like tokens,
a UUID or 16+ characters with a digit or of mixed case, become `{token}`),
`text` as `{chars, digest}` for
`browser_type` (the digest as `computer_step`'s), and `screenshot` as
`{taken, mime, bytes, width, height}`. The typed text is also replaced by
`text_chars` and `text_digest` in `args_summary` and `tool_inputs`. The
platform stores the record as an ADR-0042 run step of toolkit `browser`.

## Browser view socket (`src/view_socket.rs`, ADR-0048 decision 7, #1592)

The cloud browser's streamed view (ADR-0049 decision 6) in a cloud
thread's Browser tab and the chat's: a WebSocket to elitea-main's
`GET /api/v2/browser_sessions/{session_id}/view`. The route authenticates
with the bearer, which the page's `WebSocket` cannot send, so the **host**
opens it on its own HTTP/1.1 client (`SharedHttp::upgrade_client`: same
TLS roots as the pooled client, no h2, which has no upgrade), with
`Authorization: Bearer <access token>` and `X-Client-Version`, and no
`Origin`. The token never crosses the IPC. The page's side is
`apps/elitea-web/src/shared/desktop/hostViewSocket.ts`, a
`BrowserViewSocket` registered as `NativeTransport.createWebSocket`.

| Command | Arguments | Result |
| --- | --- | --- |
| `browser_view_open` | `{id, url, events}`: the page's id, the `wss://` (or `ws://`) view URL, and a channel (`__CHANNEL__:<callback>`) | `null` once the socket is under way. A view the host refuses also resolves, and closes on the channel with a status instead (the channel's end reaches the page before a rejection would): **403** when the URL is not the view route `…/browser_sessions/{id}/view` of the deployment the app is connected to **now** (its origin, scheme, host and port, must equal the current deployment's; the fetch scope, which keeps every deployment granted since launch, is not enough), or has userinfo, a query or a fragment; **429** with 8 open. Rejected: `invalid_request` (the id is open). |
| `browser_view_send` | `{id, messages: string[], close: [code, reason] \| null}` | `null` once queued in order. Text only (the view's JSON), at most 256 messages of 8 KiB each; `close` last (1000 or 3000–4999, else 1000; the reason cut to 123 bytes at a character boundary). `unknown_view` once the socket is gone. |

Events on the channel, numbered by Tauri and put back in order by the page:

- `{"t":"open"}` once the upgrade succeeded;
- `{"t":"text","d":"…"}` per text message;
- each **binary** message (a frame's JPEG) as the channel message's **raw
  bytes**: Tauri hands a raw body of 1 KiB or more to the page as an
  `ArrayBuffer` over its IPC protocol, one copy, never base64 (a body
  under 1 KiB is inlined as a number array; a JPEG frame is never that
  small);
- `{"t":"close","code":…,"reason":"…","status":…}` last. `status` is the
  HTTP status of a refused upgrade (404, 410, 429, 502, 503; 401 after one
  refresh and retry, or when signed out; 426 for a build under the
  deployment's minimum, also when the token read after a refresh says so),
  or of a view the host refused (403, 429, above); `null` when it opened,
  the deployment was not reached, or no HTTP/1.1 client could be built
  (the page reads that as transient). A page's `WebSocket` cannot
  read that status, so the browser asks the route over plain HTTP; the
  desktop does not.

A 401 on the upgrade refreshes once (`AuthService::refresh_from`, which
skips the exchange when a refresh already replaced that token) and
retries once. Pings are answered by the host. A message from the
deployment is at most 16 MiB. The upgrade must answer in 30 s (the route
waits up to 10 s for the browser service's first message); a close waits
5 s for the deployment's answer. A socket nobody reads any more (the page
stopped listening) sends its close and reads on for the deployment's
answer for at most 2 s before it is dropped. A page load closes every
socket of the old page, as it drops its fetches. The upgrade goes through
an HTTP/1.1-only client (system roots, else the built-in ones); if neither
builds, the open closes with no status rather than use a client that
would negotiate h2.

## Computer use (`src/computer_tools.rs`, `libs/rust/desktop-control`, ADR-0047, #1583)

A Local turn gets the `computer` toolset
(`computer_apps`, `computer_snapshot`, `computer_screenshot`,
`computer_act`, `computer_type`, `computer_key`, `computer_click_at`,
`computer_open_app`, `computer_wait`, `computer_request_user`) only while the
client policy's `local_work_computer_use` and `settings.json`
`"computer_use": true` are both on. Sub-agents never get it. Its calls show
as ordinary `tool_call` / `tool_result` events.

A computer call's `approval_request` is a `command_approval` with
`tool: "computer_read" | "computer_act"`, `detail: "<bundle id> · <window
title> · <action>"`, `computer: {bundle_id, app_name?, window_title?, action,
open_app, list_apps, control?: {role, name, destructive}}`, and
`attended_only: true` for an act in an unattended run (only the person at
the machine answers it; no answer declines). Its actions are `approve`,
`approve_thread` (when the turn has a thread), `approve_always` and `reject`.
When `approve_thread` is offered the card has `can_remember_thread: true`,
and `approval_respond` with `allow_thread` answers it ("Allow for this
thread"); where it is not offered, `allow_thread` is an approval once.

Both switches are read again at every call: with either off, the call
fails with `computer_use_off` and nothing is asked or read.

`computer_request_user` raises a `command_approval` with
`tool: "computer_request_user"`, `title: "The agent hands control to you"`,
`detail: <the reason>`, `bundle_id`, and a 15-minute wait: `approve` means
"done", and anything else, an `approval_closed` timeout included, declines.

Step records (ADR-0047 decision 9, #1585). Each computer call's tool step
in the turn commit carries `computer_step`: `v`, `tool`, `outcome` (`ok`,
an error code, or `declined`), `bundle_id`, `window_title`, `action`, `ref`,
`text` as `{chars, digest}` for `computer_type` and a `set_value` act
(`digest`: `hmac-sha256:` under a random key the recorder draws for the
turn and never stores or sends), and
`screenshot` as `{taken, mime, bytes, width, height, zoom, digest}` for a
call that captured one. The platform stores it as an ADR-0042 run step
record of the turn. The typed text never leaves the model's context: the
`tool_call`'s `args_summary`, the stored history and the commit's
`tool_inputs` carry `text_chars` and `text_digest` (`value_chars` and
`value_digest`) in its place, and sessions.db stores the model's function
call with `text_chars` (`value_chars`) only. A screenshot's thumbnail rides the
`tool_result` (`thumbnail`, above). The screenshot itself stays on the device
unless `startLocalTurn` answered `computer_use.upload_screenshots: true` (the
project setting): then it is uploaded with `uploadLocalTurnScreenshot`
(contract 1.41) in the background, in call order, each within 20 seconds;
the call never waits for it. When the run ends the turn waits up to 30
seconds in all for the uploads still running, then the record adds
`uploaded` and `artifact` (the stored path), or `uploaded: false` for one
that failed, was refused or did not finish.

### Session panel, stop shortcut and user-active guard (`src/computer_control.rs`, `src/computer_session.rs`, `src/computer_commands.rs`, ADR-0047 decisions 6 and 7, #1584)

The first computer call of a turn starts a **session**: the host starts a
listen-only input watch (a `kCGEventTap` on the session, `libs/rust/desktop-control/src/macos_input.rs`)
and shows the session panel. The watch tells the person's input from the
driver's own by the marker the driver stamps in `kCGEventSourceUserData`.

- **User-active guard.** A physical key, click, drag or scroll aimed at
  another app pauses the session at once (`paused_by: "user_active"`): the
  pending call ends with `user_active` (within 100 ms) and every later call
  answers `user_active` until **Resume**. Pointer moves alone do not pause.
  Input aimed at Elitea's own windows (the panel, the approval card) does not
  pause either.
- **Stop shortcut.** Control-Option-Escape (`stop_shortcut`,
  `ctrl+option+escape`), seen by the same watch, wherever the focus is: the
  pending call ends with `stopped_by_user` and the `computer` tools are gone
  for the rest of the turn. The next turn starts a fresh session.
- **No watch, no acts.** When macOS refuses the watch (no Accessibility or
  Input Monitoring), acts fail with `user_active_guard_unavailable`; reads
  (`computer_apps`, `computer_snapshot`, `computer_screenshot`,
  `computer_wait`) still run.

The pause and the stop are the same mechanism as the browser pane's
take-over (`src/control_state.rs`, shared with `src/browser_control.rs`):
one observed state per session, gated per turn, read again by every call.

**Panel window.** Label `computer-panel`, the bundled UI at
`index.html#computer-panel`: always on top, on every space, not closable,
minimizable or resizable, no Dock entry, shown while the session is active
or paused and hidden when the turn ends. Its own capability
(`capabilities/computer-panel.json`) grants `computer_session` and event
listening only.

| Command | Args | Returns |
| --- | --- | --- |
| `computer_settings_get` | none | `ComputerSettings` |
| `computer_settings_set` | `enabled: bool` | `ComputerSettings`; on is refused with `computer_policy_off` (policy) or `computer_accessibility_missing` |
| `computer_app_forget` | `bundle_id: string` | `ComputerSettings`, after "always for this app" (seeing and acting) is revoked in every workspace, live sessions included |
| `computer_open_privacy` | `grant: "accessibility" \| "screen_recording" \| "input_monitoring"` | nothing; opens that System Settings pane (fixed `x-apple.systempreferences:` URL per grant) |
| `computer_session` | `action: "get" \| "pause" \| "resume" \| "stop"` | `SessionView` after the action |

`ComputerSettings`: `{policy_allows, enabled, supported, read_only_reason,
accessibility, screen_recording, screenshot_tools, stop_shortcut,
remembered: [{bundle_id, sees, acts}]}`; the grants are `granted | denied |
unknown | not_required`, read live at every call. `enabled` is
`settings.json` `"computer_use"`. `read_only_reason` is `null`, or why the
agent can see apps but not act in them on this session (a Linux Wayland or
XWayland session, where the user-active guard cannot run).

`SessionView`: `{phase: "idle" | "active" | "paused" | "stopped", paused_by:
"button" | "user_active" | null, app, action}` (`app`: the app's name, else
its bundle id; `action`: the last action, at most 120 characters).

Event `computer://event`, kind `computer_session`, payload a `SessionView`:
every change, to the `main` and `computer-panel` webviews. The menu-bar item
mirrors it (the app and Pause or Resume, and Stop, at the top of its menu).

## Events

Eleven event names, all emitted to the `main` window only: `browser://event`
(Browser pane, above), `app://command`
(above), `app://context-menu` (`{request_id, id}`, the outcome of `context_menu_show`),
`agent://event`, `index://event`, `handoff://event` (Cloud handoff, above),
`process://event` (Background processes, above), `mcp://event` (Local MCP
servers, above), `lsp://event` (Language servers, above),
`compaction-settings-changed` (the saved `CompactionSettings`, after every
`compaction_settings_set`) and `workspace-context-compacted` (below). The webview may listen
(`core:event:allow-listen` / `allow-unlisten`), never emit.

`workspace-context-compacted`, after an idle compaction landed (**Context
compaction settings**); the thread's next turn starts from the summary:

```ts
type WorkspaceContextCompacted = {
  workspace_id: string;
  conversation_id: string; // as the thread's turns named it: the chat's GUID, or the conversation UUID
  reason: "idle";
  before_tokens: number;   // the estimated request before (ceil(bytes / 4))
  after_tokens: number;    // and after the fold
  context: ContextMeter;   // phase "compacted", used_tokens = after_tokens, no parts
};
```

`index://event`:

```ts
type IndexEvent = {
  workspace_id: string;
  phase: "queued" | "listing" | "parsing" | "building" | "saving" | "ready" | "stale" | "cancelled" | "error";
  message: string | null; // progress text, or why it failed
  status: IndexStatus;    // as index_status would answer now
};
```

A refresh reports `queued` while another folder's refresh runs, then
`listing`, `parsing` / `building` progress, then `saving` and `ready`, or
ends `cancelled` or `error`. `stale` is sent when a turn's changes make a
ready index out of date (its refresh follows a few seconds later). A
closed index (removed, turned off, or reopened under another policy)
reports nothing more.

`agent://event`:

```ts
type AgentEvent = { turn_id: string; seq: number; kind: string; payload: object };
```

`seq` starts at 0 for each turn and grows by one per event, in emission
order. Kinds and payloads:

| `kind` | `payload` |
| --- | --- |
| `status` | `{phase: "resolving" \| "starting" \| "running" \| "done" \| "cancelled" \| "error", message?: string, project_instructions?: string[], project_instructions_applied?: boolean, model?: TurnModel, continued?: number, host_prompt?: string, continued_automatically?: true, continuation_index?: number, unattended?: object, note?: string, timings?: Timing[]}` — `timings` (below) are the turn's phases measured since the previous `status`; `project_instructions` (on `running` only, when any) lists the project instruction files the folder holds for the turn, in order (the AGENTS.md paths or the root's README/NOTES fallback, then `SOUL.md`), with `project_instructions_applied` (`false` when the thread does not respect project instructions, issue 3130); `model` (on the first `running`) is the model the turn runs on, `{name, reasoning_effort?, chosen, pinned}` (`reasoning_effort`: `auto`, `off`, `low`, `medium` or `high`; `off` is no thinking, which a build before ADR-0038 named `none`) (`chosen`: the person's choice over the agent's model; `pinned`: the agent pins its model, so no choice is offered); `continued` and `host_prompt` (on a later `running`) say the run went on past its step limit for the n-th time from the host's own prompt, which is not the person's message; `continued_automatically`, `continuation_index` and `unattended` mark an unattended turn and its place in its chain (**Unattended turns**); `note` (on `done`) is `step_limit_reached` when the turn stopped at its limit |
| `text_delta` | `{text}` — model text as it streams |
| `thinking_delta` | `{text}` — the model's reasoning as it streams (the gateway's `reasoning_content` / `reasoning` deltas), sent next to `text_delta` as it arrives; the transcript folds it into a collapsed "Thinking" block of the step (issue 1228). Never logged |
| `thinking_end` | `{chars: number}` — a reasoning block closed (the model moved on to its answer or its tool calls, or its stream ended); `chars` is its length |
| `tool_call` | `{call_id, tool, args_summary, remote: boolean}` |
| `tool_result` | `{call_id, ok: boolean, summary, truncated: boolean, thumbnail?}`. `thumbnail` (a `computer` call that took a screenshot, ADR-0047 decision 9): the screenshot as a `data:image/jpeg;base64,` URL, at most 160 px on its long side and 9 KiB. It is for the local transcript only; the commit and the stored history never carry it, and the turn commit records the screenshot as its size and digest in the step's `computer_step`. |
| `usage` | `{model: string, step: number, prompt_tokens: number, completion_tokens: number, total_tokens: number, cached_tokens?: number, cache_write_tokens?: number, reasoning_tokens?: number, context?: ContextMeter}` — one of the turn's own model calls as the gateway reported it, sent once the call's stream ended (only when the gateway reported usage); `step` counts the turn's calls from 1. `prompt_tokens` is what that call sent, its cached reads (`prompt_tokens_details.cached_tokens`) and cache writes (`…cache_write_tokens`, Anthropic) included; `reasoning_tokens` are part of `completion_tokens` (`completion_tokens_details.reasoning_tokens`); each optional count only when non-zero. A step retried after a context overflow (below) sends the dropped call's usage too: both calls were billed. `context` (below) is that call's request occupancy as the host measured it before sending: the inspector's Context tab. A summary call's and a sub-agent's calls send none; they count in `usage_total` |
| `usage_total` | `{prompt: number, completion: number, cached: number, cache_write: number, reasoning: number, calls: number, subagents?: {same fields}}` — once the run ended, before `status` `done`/`error`/`cancelled`: every model call made on the turn's execution id (the agent's steps, compaction summaries and sub-agents together: what the gateway's request log holds for it); `subagents` is the sub-agents' share, when any ran. The thread history keeps it past its event cap; a thread's total is the sum of its turns' |
| `context` | `ContextMeter` (below) — the request occupancy when its `phase` changes: `compacting` as a summary call starts (the Context tab says "Summarizing…" while it runs), `compacted` once the step's request is the compacted one, `measured` again at the next call (or when a summary failed and the request went out uncompacted). A turn starts `measured`; calls that stay `measured` send none, their occupancy rides on `usage` |
| `approval_request` | `{request_id, kind?: "continue" \| "mcp_authorization", steps?: number, call_id?, toolkit?, server_url?, authorize_path?, tool, title, detail, command?: string[], paths?: string[], reason, source?: "workspace" \| "user" \| "default" \| …, rule?: string, justification?: string, loopback?: true, keep_alive?: true, can_remember: boolean, remember_scope?: "session"}` — `remember_scope: "session"` (a host-intel call, **Web toolkits**) makes "always" last until the app quits, and the card says "Allow for this session"; `loopback` and `keep_alive` mark a background command that may serve on localhost or that lives until the session ends (**Background processes**); `kind: "continue"` is the step limit's question (below), `kind: "mcp_authorization"` an MCP server's sign-in (**MCP sign-in**); `source` is the layer that asks, and when an approval rule asks, `rule` names it (`workspace#3`, `user#1`) and `justification` is its text (the card shows it in place of `reason`) |
| `plan_updated` | `{plan: {title, explanation?, status: "in_progress" \| "completed", steps: [{n, step, status: "pending" \| "in_progress" \| "completed" \| "cancelled"}]} \| null}` — the agent's checklist changed (the runtime planner's `update_plan`, `start_step`, `complete_step`, `delete_plan`, or the host copying an accepted plan in): the whole plan, `null` once deleted. The latest one is the plan; the thread history stores it like every event, so the todo pane replays after a restart. The plan itself lives in the session (`elitea.plan.v1:` state), so the next turn's planner reads it back |
| `plan_proposed` | `{request_id, call_id, plan}` — the agent's `exit_plan_mode`: the plan (Markdown, model-written) as a card with Accept / Decline; answered with `approval_respond` `accept` or `decline` (+ `feedback`). See **Plan mode** |
| `plan_accepted` | `{call_id}` — the person accepted the plan: the session left plan mode and the same turn goes on with every tool; the composer's plan switch turns off |
| `subagent_started` | `{agent_id, parent_call_id, ordinal: number, label?}` — the agent's `spawn_agent` call `parent_call_id` started a read-only sub-agent (**Sub-agents**, below); `ordinal` is its place among the turn's sub-agents, from 1 |
| `subagent_event` | `{agent_id, inner}` — what the sub-agent did: `inner` is `{kind: "tool_call", call_id, tool, args_summary, remote}`, `{kind: "tool_result", call_id, ok, summary, truncated}` (its own tool calls, never the turn's `tool_call`s) or `{kind: "text_delta", text}` (one model answer's text, at most 2 KiB); at most 200 per sub-agent |
| `subagent_finished` | `{agent_id, status: "completed" \| "failed" \| "budget_exhausted" \| "cancelled", steps, input_tokens, output_tokens, result?, error?, delegation_notice?}` — the sub-agent settled (`delegation_notice`, a cloud child only: Main's notice that the nested agent was narrowed by its edge's delegation grant, or refused with `status` `failed`, keyed by the call that started it; client contract 1.61, #2214): its report (`result` at most 8 KiB), once per run (a `send_input` that continues it starts another); `cancelled` when it was closed or the turn ended or was cancelled before it answered |
| `process_started` | `{process_id, call_id, command, tty: boolean, sandbox, loopback: boolean}` — a `run_command` call started a background process (**Background processes**) |
| `tool_output_delta` | `{call_id, process_id, stream: "stdout" \| "pty", data, offset: number}` — its output while this turn runs: at most 20 per second per process, at most 16 KiB each, `offset` the byte offset of `data` in the process's output |
| `process_exited` | `{process_id, call_id, status: "exited" \| "killed" \| "timed_out", exit_code?}` — it ended while this turn runs (the turn's end stops the ones it does not keep) |
| `approval_closed` | `{request_id, reason: "timeout"}` — the host closed an open `approval_request` nobody answered within its wait (today: an MCP sign-in, 10 minutes); the card goes, the turn's `hitl_exchanges` record it with `decision: "timeout"` and `source: "timeout"`, and an `approval_respond` for it answers `approval_closed` (every question has a wait: **Waits**) |
| `model_retry` | `{attempt, max_attempts, code, message, delay_ms, text_units, thinking_units}` — a failed model call is made again after `delay_ms` (**Model retries**). `attempt` counts from 1 to `max_attempts` (25). `text_units` and `thinking_units` are what the failed call streamed, in UTF-16 code units. The transcript drops them from its end, never past a tool row. It shows the retry until the model, a sub-agent or the compaction moves on |
| `steer_queued` | `{steer_id, text, revision: number}` — a steering message waits for the next safe point (**Steering**); sent again with the next `revision` when the person changes it |
| `steer_injected` | `{steer_id, text}` — the agent loop took the message: it is a user message of the turn from this point |
| `steer_dropped` | `{steer_id, text, reason: "removed" \| "turn_ended"}` — the message does not wait any more: the person removed it, or the turn ended before a safe point (the UI sends it as the next turn) |
| `error` | `{code, message, stage?, reference?, retry_after?, execution_id?, support_ref?}` — the turn failed. `support_ref` (ADR-0058 E8.13b) is the platform's support reference of the call that failed: the `X-Elitea-Support-Ref` header of a platform answer (else its body's `support_ref`), or of the model call's answer, kept only when it is a plain identifier (letters, digits, `_ . : -`, at most 128 bytes); absent for a failure no platform answer named (offline, a local refusal), and from an older host. The page shows it with Copy in the failure's details; the committed answer's `error` ends with `(support reference: …)` when there is one, for a reload or another client; the host never writes it to the log. A gateway refusal the page shows as a blocked notice (ADR-0058 decision 10, E6.5: `model_gateway.guardrail_blocked`, `model_gateway.rate_limited`, `model_gateway.member_budget_exhausted`, `model_gateway.project_budget_exhausted`, `model_gateway.budget_exhausted`, `model_gateway.forbidden`) has a neutral `message` (for the log and for an older page) and the page words the notice from `code` with client-core's texts (the `notice_kinds` table of `conformance/llm-caller/contract.json`). The committed answer's `error` keeps the reason and the reference, for a reload or another client. `stage` (`input` \| `output`, a guardrail block only) and `reference` (32 lower-case hex characters, the support reference) come from the gateway's `error.stage` and `error.reference`; a value of another form is dropped, and an older gateway sends neither. `retry_after` is the throttle's `Retry-After` in whole seconds. `execution_id` is the turn's (absent when it never started): the page asks the guardrail notices route with it for the control's name, which only the route sends, and only when the tenant allows it. The host never puts a control's name in the event |
| `resume_offered` | `{workspace_id, conversation_id}` — after an app start, on a turn that ran when the app stopped and that the host does not continue by itself: the UI may offer **Continue** (`agent_turn_resume`) (**Resume after restart**) |
| `done` | `{committed: boolean, commit: "pending" \| "none", execution_id?, conversation_id, message_ids: string[], changed_files: number, continuing?: true, floor_next?: {participant_id, agent_name, position}}` — sent before the turn's commit (below): `committed` is `false` and `commit` `pending` for a turn being saved, `none` for a cancelled one; `continuing` says the host starts the unattended chain's next turn, or the message's next agent (`floor_next`), by itself (**Unattended turns**, **Several agents in a thread**) |
| `commit_failed` | `{execution_id, code, message}` — after `done`: the turn's commit did not land after its retries; `turn_commit_retry` sends it again |
| `turn_continued` | `{next_turn_id, execution_id, continuation_index, chain_root_execution_id, kind: "step_limit" \| "tool_call_cap" \| "goal_not_met" \| "resume", resumed_after_restart?: true}` — after `done` and the commit of an unattended turn: the host started the next turn of the chain; with `kind` `resume` (and `resumed_after_restart`), on the turn that ran when the app stopped, after the next start (**Resume after restart**) (**Unattended turns**); its events come under `next_turn_id`. With `kind: "floor"` (no `chain_root_execution_id`; `continuation_index` is the agent's position, and `participant_id`, `agent_name`, `executor`): the host started the message's next agent (**Several agents in a thread**) |
| `floor_stopped` | `{code, message}` — after `done` of a turn whose `floor_next` does not answer: `floor_turn_superseded`, `floor_turn_refused`, `commit_failed`, `stopped_by_person` (the person's Stop exchange), `skipped_by_person` (every agent left skipped), or the start's refusal (**Several agents in a thread**) |
| `exchange` | `{remaining: string[]}` — the person skipped an agent of the exchange (`agent_exchange_skip`): the participant ids still queued, in order (**Several agents in a thread**, "Watching and stepping in"). Live view only: the thread history does not keep it |
| `agent_state` | `{participant_id, state: "idle" \| "thinking" \| "speaking" \| "working" \| "waiting" \| "success" \| "error" \| "waking", activity?: {tool?, tool_kind?, program?, waiting_on?: "person" \| "agent", peer_participant_id?, handoff_to?: string[]}}` — the turn's agent's live avatar state (ADR-0061 decisions 4a and 4b, #3057; `src/d0/agent_state.rs`), the shape of the cloud's `agent_state` frame. The host derives it from the turn's own events with the desktop rows of `libs/proto/contracts/agent-state-activity-v1.json` and sends it right after the event that changed the state or the activity, never otherwise, once Main named the turn's participant (from `status` `running` on). `tool` is the tool's name and `program` a command's program name (`run_command`, `process_started`: the basename of its first word that is not a `NAME=value`); both have every character outside `[A-Za-z0-9_.:-]` replaced by `_`, are cut to 64 bytes and are absent when no letter or digit is left: no command text or argument is ever in it. `tool_kind` is the tool's `tool-categories-v1` category when the host knows it. `waiting_on` is `person` on an approval, `agent` while a sub-agent or consult runs. `peer_participant_id` and `handoff_to` come with the local consults and hand-offs (#3064, #3065). A floor `turn_continued` moves nothing: the next agent's own turn reports its state. Live view only: the thread history does not keep it |
| `chain_ended` | `{outcome: "completed" \| "failed" \| "waiting" \| "limit_reached" \| "cancelled", limit?: "continuations" \| "spend" \| "deadline", message?, goal?: {outcome: "met" \| "not_met" \| "blocked" \| "not_checked", met: number, total: number, reason?}}` — after `done`: the unattended chain ends with this turn; `goal` is the last goal check's summary, when one was made |
| `run_brief` | `{turn_id, chain_root_execution_id, state: "ready" \| "failed" \| "off" \| "none", brief?}` — on the chain's first turn (possibly after its `done`), when the platform answered the run brief (**Run brief and goal check**, under **Unattended turns**) |
| `goal_checked` | `{turn_id, outcome: "met" \| "not_met" \| "blocked" \| "not_checked", conditions: {id, text, verdict, reason}[], met, total, reason?}` — after `done` of a turn that would end its chain, before `turn_continued` or `chain_ended` |

Order of a turn: `status` `resolving` → `status` `starting` → `status`
`running` → (`thinking_delta`, `thinking_end`, `text_delta`, `model_retry`, `tool_call`, `approval_request`, `plan_proposed`, `plan_accepted`, `plan_updated`, `approval_closed`, `tool_result`, `usage`, `context`, `subagent_started`, `subagent_event`, `subagent_finished`, `process_started`, `tool_output_delta`, `process_exited`, `steer_queued`, `steer_injected`, `steer_dropped`)* →
(`steer_dropped` `turn_ended`)* → `usage_total` → `status` `done` | `error` → `done` → (`commit_failed`). A cancelled turn
ends `usage_total` → `status` `cancelled` → `done` with `commit: "none"`; nothing is
committed and its execution expires on the server. A run that fails after
the start is still committed, as a failed answer (`is_error`), and its
`error` event comes before `status` `error`. `done` ends the turn for the
UI, and the host holds the workspace (`workspace_busy`) until it is sent,
so the UI is busy until `done`, not until `error`.

**The commit after `done`.** `done` is sent as soon as the run ends; the
turn's commit then runs in its conversation's lane (one at a time per
conversation, in order). The next turn of that conversation starts (its
`local_turn` start, whose memory recall reads the committed conversation)
only once the previous commit settled, so it waits in `status` `starting`
while one is still being saved. A commit that fails is retried with backoff
on the same execution id and body (`409 local_turn_already_committed`
counts as saved); after the last attempt (or at once for a refusal a retry
cannot change, such as `410` or `403`) the host sends `commit_failed`
(the turn's last event) and keeps the body in memory until the app quits.
`agent_turn_status` answers the settled state: its `done` payload carries
`committed: true, commit: "committed"`, or `commit: "failed"`. A quit with a
commit still running or failed is logged; that execution expires on the
server, as before.
The read-only, concurrency-safe calls of one model step (`read_file`,
`list_tree`, `search_files`, `find_files`, `read_output`, `read_document`,
git reads, the index tools)
run together, at most 8 at once, before the step's other calls; writes,
commands and remote toolkit calls then run one at a time in the model's
order, so at most one tool `approval_request` is open at a time. Their
`tool_call` and `tool_result` events interleave: match a result to its call
by `call_id`, never by position. The commit lists the steps in the model's
call order, whatever order they ran in.
**Tool output budgets** (`elitea-local-tools` `budget`). Every local tool
result the model reads stays within a token budget (estimated as
`ceil(bytes / 4)`): `read_file` and `read_output` 12k (whole lines,
`next_offset`; a line longer than a page continues at `next_column`),
`run_command` 6k for stdout and stderr together (head and tail),
`run_tests` 6k (counts, at most 20 failures or compiler errors of at most
2 KiB each, the whole log always spilled),
`search_files` and `find_files` 8k (`truncated`), `git_diff` and
`git_log` 8k, `read_document` 12k. When a command's, a diff's, a log's or
a document's output is cut, the whole of it is kept in a file under the
workspace's data directory (`sessions/<workspace id>/out/<conversation>/`,
`0700`, files `0600`, hidden from the file tools by the deny list even when
the workspace is the home folder), and the result names it as `output_id`;
the model pages it with `read_output` (by id only, no path, and only the
thread's own outputs). Outputs are per conversation (at most 64 MiB each,
256 MiB per workspace, the oldest dropped first), outlive a policy change
and an app restart for 24 hours, and go with `thread_history_delete`; a
gone id answers `local_tools.output_expired` (the model re-runs the tool).
A `tool_result`'s `summary` is unchanged.
**Documents** (`read_document`, #1220). PDF, Word, Excel, PowerPoint,
OpenDocument, RTF, EPUB and e-mail files are read as text, page by page (a
PDF page, a slide or a sheet is one page, marked `[page N]` in the text; a
format with no pages is page 1). Arguments: `path`, `pages` (`"5"`, `"1-20"`,
`"30-"`; default all) and `offset` (a character offset into the selected
text). The result carries `page_count`, `pages` (the range the text shows),
`text`, `truncated`, `extractor`, and, when something is left,
`next_offset` (continue inside the selection with the same `pages`) and
`next_pages` (the pages the selection did not reach: the extractor's answer
is capped, and so is the selection at 512 KiB). The host does not link the
extractor (xberg turns on `serde_json/preserve_order`); the release bundle
carries it as a second binary beside the executable,
`elitea-doc-extract-sidecar` (`apps/elitea-desktop/doc-extract-sidecar`,
its own lockfile). Per document the host sends the bytes on stdin (a
16-byte header, the media type, the file; no path) to one process run under
the session's sandbox (read-only, no network, the session's deny list, an
empty environment, 130 s wall clock then the process group is killed) and
reads at most 8 MiB of JSON back. A crash, a timeout or an unreadable file
is the tool's error (`local_tools.io`, `local_tools.timeout`,
`local_tools.binary`); the host keeps running. Without the sidecar (a
`cargo run` build) only text files are read and a PDF answers
`local_tools.unsupported`; where the sandbox cannot hide the denied
credentials, documents are not extracted
(`local_tools.sandbox_unavailable`). No command or event is added.
Inside a long turn, once a model request (its messages, the system
instruction and the tool declarations) passes 60% of the model's window,
the tool results older than the newest 6 are sent to the model as short
notes naming the tool, its arguments and any `output_id`
(`elitea-agent-runtime` `context::ToolResultElision`); the session and the
committed transcript keep them whole. The window is the turn's model
limits (**Context window**, below).

**Context window** (#1217). The turn's model limits are the resolved
version's frozen `model_context_limits` when it carries them, else the
model catalogue's row for the model
(`GET /api/v2/configurations/models/{project_id}?section=llm&include_shared=true`:
`context_window`, `max_output_tokens`, `max_input_tokens`; the turn's
project's own row before a shared one), read once per app session (a
sign-out, sign-in or deployment switch reads again). Only a definitive
answer is kept: a 2xx, or a 404 (the model is not described); a catalogue
that could not answer now (a network error, 401, 403, 408, 429, a 5xx) is
asked again next turn, the turn running on the fallback meanwhile. A model
the catalogue does not describe runs on a 128k window (the elision's
default) with 4k output, marked `window_fallback: true`. The order inside a long session: the older tool
results are elided first (above); then, before every model call, the step
compaction (`elitea-agent-runtime` `context_management::StepCompaction`)
measures the provider body the host will send (messages, system
instruction, tool declarations; `ceil(bytes / 4)` tokens) and, once it
passes the window minus a reserve of 16k tokens (at most a quarter of the
window; the request's output reservation when larger), folds everything
before a cut point into a `context_summary` v1 record, keeping about the
newest 20k tokens (at most half the trigger) verbatim. A cut is at a turn's
start or at a step with no tool call open (a call and its result are never
parted). The summary is asked of the project's low-tier default model
(the catalogue's `low_tier_default_model_name`) when the catalogue lists
it with a described `context_window` at least the agent's, else of the
agent's own model, through the same
`/llm` route and execution id (its spend is the turn's), without tools and
without prompt-cache directives, and streams nothing to the UI (the meter's
`context` event says `compacting` while it runs); it carries
the previous summary's objective and a cumulative `files_touched` entry
(`[{path, op: read|edit|write|delete}]`, in `key_facts`). A summary that
ignores the template is asked for once more without tools, then kept as a
plain-text v1 record (≤ 32 KiB). When even the kept tail does not fit, the
step starts from the summary, the last user message and the last tool
result cut short. When the summary model fails, a request that still fits
(or a `/compact` one) goes out uncompacted and the meter says `measured`;
one that does not fit fails the turn with the summary call's error. A model
refusal for a too-long request (`context_length_exceeded`, or a `length`
finish with no answer text, no tool call and fewer than 512 output tokens
and under half the request's own `max_tokens`, so an agent with a small
`max_tokens` that uses it is not an overflow) compacts and retries the
step once; a second one, or a summary that fails on that retry, fails the
turn with `context_overflow` ("… Start a new thread to continue."). An
answer whose text already streamed (`text_delta`) is never retried this
way, so the UI never shows a dropped answer before a new one (a cut stream
is retried by **Model retries**, whose `model_retry` drops what it streamed). After a compaction the host appends
an adk `EventCompaction` marker to the turn's session after the last event
it folds, so the next turn's history starts from the summary instead of
summarising the thread again; the turn's commit carries the latest summary
as `context_summary` (the shared v1 record, never a host format; a server
that does not know the field ignores it). An agent version whose
`context_settings` say `enabled: false`, `enable_summarization: false` or
`session_compaction: false` runs without compaction; `session_compaction:
{reserve_tokens?, keep_recent_tokens?, fresh_window?}` tunes it and
`summary_instructions` guide the summary. The app's **Context compaction
settings** apply on top: `auto: false` drops the threshold (only `/compact`
and the overflow retry compact, and the meter carries no
`compact_at_tokens`),
`threshold_percent` can only move the trigger earlier, and neither switches
on a compaction the agent version turned off.

```ts
type ContextMeter = {
  used_tokens: number;      // the request's estimated input tokens
  window_tokens: number;    // the window the budget uses (the model's, at most 272k)
  percent: number;          // used of window, 0-100 (the meter's figure; it warns at 80)
  phase: "measured" | "compacting" | "compacted";
  compacted: boolean;       // this turn compacted
  compacted_at?: string;    // when it last did (RFC 3339, UTC)
  window_fallback: boolean; // the 128k default: the catalogue did not name the model's
  compact_at_tokens?: number; // the estimate at which the host compacts; the window past it is the compaction's buffer
  parts?: ContextParts;     // what fills the request
  measured_at?: string;     // when the host measured it (RFC 3339, UTC)
};

type ContextParts = {
  system_tokens: number;    // the system message: instructions, environment, AGENTS.md
  tool_tokens: number;      // the host's and the agent's tool declarations
  mcp_tool_tokens: number;  // the person's local MCP tools (`mcp__…`)
  skill_tokens: number;     // the `load_skill` declaration and the skills picked for the turn
  message_tokens: number;   // the rest: the conversation and the host context
};
```

An idle thread is compacted by the host, not by the UI's next message: while
the prompt cache is still warm, from the cached last request
(**Context compaction settings**, "Idle compaction"). The UI tells the host
when the composer holds unsent text (`compaction_idle_hold`) and shows
`workspace-context-compacted`.

It carries estimates and budget arithmetic only, never model content. The
host measures each part of the provider body at the same rate as the whole
(4 bytes a token). `message_tokens` takes what is left, so the parts add up
to `used_tokens`. The Context tab of the thread's inspector shows the parts,
the compaction's buffer and the free space.
Events are not replayed: a UI that may have missed one (the window was
hidden, a cancel was answered `turn_unknown` or `turn_not_cancellable`)
asks `agent_turn_status` and takes its `done` payload as the event.

**Timings.** A `status` event carries, as `timings`, every phase of the
turn measured since the previous `status` (absent when none was):

```ts
type Timing = { phase: "resolving" | "participant" | "starting" | "first_token" | "tools" | "committing"; ms_since_turn_start: number; phase_ms: number };
```

`resolving` is the agent version's read (`resolved_version`; on a warm
turn its revalidation, beside the start), `participant` the conversation
lookup (the answering participant and UUID; on a warm turn its re-read,
beside the start), `starting` from `status` `starting` until the local turn
is started and its session ready (a seed included), `first_token` from `status` `running` to the model's first
streamed chunk, `tools` the wall time any tool call ran (overlapping calls
counted once), `committing` the commit with its retries (it runs after
`done`, so it is in the log line only, never on a `status`). `ms_since_turn_start` is
when the phase ended, from `agent_turn_start`. A phase before the first
token that takes longer than 2 s is logged as a warning, and each turn
logs one line with all of them (`local turn timings: resolving=…ms …`):
what to compare before and after a change.

**Model retries.** The host makes a failed model call again when another
call may mend it. These failures are retried: the gateway does not answer
(`model_gateway.unavailable`), and the gateway answers 408, 429 or 5xx.
A stream that is cut off, stalls for 5 minutes or ends before its finish
reason is retried too (`model_gateway.incomplete_stream`).

The host makes at most 25 retries, for at most 15 minutes from the first
try. It waits 1 s, then twice as long each time, to a maximum of 30 s. A
longer `Retry-After` (whole seconds, at most 120 s) replaces that wait.
Before each wait the host sends `model_retry`. Summary and sub-agent calls
send it too, with nothing to drop.

These failures are not retried: 400, 401, 402, 403, 409, a too-long
request and a malformed stream. A stream that sent its finish reason and
then lost its last bytes is kept. Usage that a failed call reported counts
toward the turn's tokens.

When the host gives up, the turn fails with the last code. Its message
names `/retry`. The composer's `/retry` and the error's Retry button send
the last message again. They keep its "@" references, skills and custom
command, but not its images.

The model call has no whole-call timeout. Its response head must come
within 90 s. Then each chunk must come within 5 minutes of the one before.

**Step limit.** Each run of the agent takes at most its step limit of
model steps. The workspace's own setting sets it
(`workspace_agent_settings_set`, `/steps`, or the composer's step-limit
chip). Without a setting, the limit is 1024. A number is at most
1 000 000, and `"unlimited"` sets no limit.

The host does not read the agent's `meta.step_limit`. The cloud stamps 25
on every agent. A remote definition must not set how long a local run
goes unattended.

A turn also stops at 512 tool calls, the most that one commit can carry
(`note: "tool_call_limit_reached"`). The transcript then offers Continue:
it starts a new turn from the host's prompt, with a new budget (an
unattended grant with `continue_tool_call_cap` does that by itself).
When a run ends because it used them (adk's own end of the run, not a
count), the host asks `approval_request {kind: "continue", title: "The agent
used its N steps", detail: <the start of the agent's last text>, steps: N,
can_remember: false}`. It is asked through the prompt only: no workspace
rule or remembered choice answers it, and `allow_always` answers once.
`allow_once` / `allow_always` continue: the same agent runs again on the same
session, within the same execution, from the host's prompt "Continue from
where you stopped." (`status` `running` with `continued`), at most 3 times a
turn. An unattended grant with `continue_step_limit` answers it without a
card (`source: "grant"`); an unattended turn without it asks the person,
as every other turn does.
`deny`, no answer within 10 minutes, or a fourth limit end the turn
normally: what happened is committed as one turn (its `hitl_exchanges` hold
each question as kind `continue`), and `status` `done` carries
`note: "step_limit_reached"`. Cancelling while the question is open cancels
the turn.

`message_ids` are the question's and the answer's message UUIDs, in that
order: the messages the commit writes. `approval_request.can_remember` is true when
`allow_always` is remembered for this workspace (a simple command or a
file change); otherwise `allow_always` answers once and the UI does not
offer it. For `run_tests` the remembered choice is the runner kind
(`cargo`, `go`, `vitest`, …) for this workspace: a later run of that
runner, whatever its filter, within the sandbox and network it was
approved with, is not asked again (one that is destructive with the
network off still is); it is asked first when it sets `network: true`.
It is false for a `run_command` that would run unconfined,
decided per command from the sandbox chosen for it: none (a host that
allows unenforced sandboxes), Landlock alone (Linux without bubblewrap,
under partial enforcement), or a bubblewrap walk cut at its cap. Such a
command is asked every time, so a remembered choice would never apply.
Its result carries `enforcement: "partial"` or `"none"` and, for Landlock
and a cut walk, an `enforcement_note` saying what was not hidden; the
turn's `local_work` report keeps the weakest `enforcement` and its note. `can_remember` is
computed from the very precondition the host's `remember` checks; should
storing the choice still fail (the scope the person picked does not match,
or the store cannot be written), the call is approved once and a warning
logged — an approval is never turned into an error. Remote toolkit
confirmations (`confirmation_required`) never remember.

## Web toolkits (#1238)

A `remote_toolkit` of type `web` (`web_search`, `web_fetch`) or
`host_intel` (`internet_host_search`, `internet_host_lookup`) runs on a
cloud worker through `executeRemoteToolkitTool`, like any remote toolkit:
no provider key and no fetch reaches the device. The desktop adds three
things.

- **Policy.** The turn offers a `web` toolkit only while
  `local_work.web` is true, and a `host_intel` toolkit only while
  `local_work.host_intel` is true. Absent is off. The server refuses a call
  while the policy is off (403 `local_work_policy_refused`).
- **Approvals.** Each call goes through the session's rules before it is
  sent. `web_search` and `web_fetch` are allowed, and the transcript shows
  the query or URL. A host-intel call raises an `approval_request` with
  `tool_confirmation`'s fields, `detail` set to the query or IP,
  `can_remember: true` and `remember_scope: "session"`. `allow_always`
  then approves every host-intel call until the app quits; nothing is
  written to the workspace's rules. Plan mode keeps all four tools.
- **Framing.** The tool result is one `<web_result nonce="…"
  toolkit="…">` block under the thread's nonce, so fetched text is data
  and cannot close the block.

These calls go through the remote toolkit path, not the session's tool
dispatch, so the person's `PreToolUse` and `PostToolUse` hooks do not run
around them, and a hook `match` naming one never fires.

A budget refusal arrives inside the framed result as `error.code`
(`model_gateway.project_budget_exhausted`, …) and `error.public_code`
(`PROJECT_BUDGET_EXHAUSTED`, …), the codes a model refusal carries. The
provider was not called.

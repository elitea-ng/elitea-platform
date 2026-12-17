# @elitea/client-core

Pure TypeScript shared by the Elitea clients:

- the web app and the desktop UI (`apps/elitea-web`, with its `desktop` Vite mode in the Tauri host `apps/elitea-desktop`)
- the mobile app (`apps/elitea-mobile`, Expo)

The package is private and has no runtime dependencies. It has no build step:
each app compiles the TypeScript source with its own toolchain. The API
contract is NOT here. It stays in `services/elitea-main/api/openapi/v2.yaml`,
and each app generates its own client from it.

## Contents

| Import | What | Used by |
| --- | --- | --- |
| `@elitea/client-core/stream` | `EventStreamParser`: the WHATWG `text/event-stream` parser for clients that read SSE with `fetch` | desktop (`shared/desktop/fetchEventSource.ts`), mobile (`api/sse/stream.ts`) |
| | `EXECUTION_EVENT`: the SSE event names of the execution replay stream | web (`shared/api/sse/executionEvents.ts`), mobile (`features/chat/frames.ts`) |
| | `FRAME_TYPE`: the chat stream frame vocabulary | web (`SocketMessageType` in `features/chat-messages/lib/chatStreamFrame.ts`), mobile (`turnReducer.ts`, `toolActivity.ts`) |
| | Steering (client contract 1.27, `stream/steering.ts`): `parseSteeringMessage` / `parseSteeringList` (an unknown state reads as `pending`), `mergeSteering` (a higher `revision` wins and a final state beats `pending`, so a replayed `steer.*` event cannot undo an injection; a new item goes in `created_at` order), `isSteeringCarryOver` + `foldSteeringByAnswer` (the server carried a leftover message to the author's newer answer: the same `id` under another answer with a higher `revision` moves the item), `visibleSteering` (hides an item whose `message_id` is already a transcript row), `leftoverSteering` + `joinSteeringTexts` (the `turn_ended` messages of this client, joined with a blank line as the next turn's message), `steeringRetryAfterMs` / `steeringWaitSeconds` (the wait of a 429 `rate_limited`, from `retry_after_ms`), `STEERING_ERROR` codes and the 16 KiB bound | web (`features/chat-messages/model/useChatSteering.ts`), mobile (`features/chat/turnController.ts`) |
| | The blocked notice (client contract 1.72, ADR-0058 decision 10, `stream/blockedNotice.ts`): `parseBlockedNotice` (an unknown `kind` gives `undefined`; a reference that is not 32 lower-case hex characters, a `retry_after` that is not a positive integer or is not on `rate_limited`, and a policy over 120 characters are dropped, never the notice), `blockedNoticeOf` (a frame's `response_metadata`), `blockedNoticesOf` / `parseBlockedNotices` (`blocked_notices`, at most 16), and `blockedNoticeText`: the lines of a notice as stable keys (`blockedNotice.<kind>[.<stage>]`, then `blockedNotice.policy`, `.retry` (`.retryOne` for one second), `.reported`, `.reference`) with English source strings and `<policy>`, `<retry>`, `<reference>` placeholders (`fillBlockedNoticeMessage`). Web and desktop translate the keys; mobile shows the source strings. No text names a detector, a label or a score. `gatewayRefusalNotice`: the notice of a desktop local turn's gateway refusal code (`model_gateway.guardrail_blocked`, `.rate_limited`, the three budget codes, `.forbidden`), with the host's stage, reference and wait kept only when they fit (ADR-0058 E6.5) | web, desktop, mobile (rendering: E6.3-E6.6) |
| | `ANSWER_DELTA_TYPES`, `TURN_FAILURE_TYPES`, `TOOL_CALL_TYPES`, `PAUSE_FINISH_REASONS`: the frame classes every client applies the same way | web (`chatStreamTurnEnd.ts`), mobile (`turnReducer.ts`, `toolActivity.ts`, `api/queries/messageTraces.ts`) |
| | `parseEventData`: `JSON.parse` of an SSE `data` field that never throws | web, mobile |
| | Skipped capabilities (#3592, #4044): `parseSkippedCapabilities` (the worker's `skipped_capabilities`: closed shape, deduplicated, at most 32), `withoutUncalledTools` (#3931/#4051: one left-out tool is named only when the turn called it, matched in the worker's sanitized form), `skippedCapabilityLine` / `skippedCapabilityLabel` / `SKIPPED_CAPABILITIES_TITLE` (the English source strings web translates) | web (`features/chat-messages`), mobile (`features/chat/skippedNotice.ts`) |
| `@elitea/client-core/conversation` | `classifyMessage`: the rendering class of a message (human, agent to humans, agent to agent, ephemeral, heartbeat, system) from the contract 1.38 fields (ADR-0050 decision 7e) | web (`features/chat-messages`), mobile (`features/chat/messageModel.ts`) |
| | `applyAgentStateFrame`, `shownState`, `nextChangeAt`, `avatarMotion`: the avatar state machine over `agent_state` frames. `success`/`error` show for `ONE_SHOT_MS` (3 s); one avatar per list animates (the active participant's newest message); reduced motion and data-saver show the still | web (`AgentAvatar`), mobile (`AgentAvatar`) |
| | `MOTION_SPEC`: the default motion pack, one motion per state in token roles (`MOTION_TONE`), rendered with CSS on web and desktop and Reanimated on mobile (ADR-0050 decision 6) | web, mobile |
| | `defaultAvatarOf`, `DEFAULT_AVATARS`, `DEFAULT_AVATAR_NAMES`: the closed set of default sub-agent avatars (`default:<name>`), each one image as role-coloured paths; an unknown key has none and the client draws the brand mark. The agent runtime drops other `default:` keys at spawn (no avatar) | web (`AgentAvatar`), mobile (`DefaultAvatarGlyph`) |
| `@elitea/client-core/agent-builder` | `draftReducer`, `draftStreamReader`, `draftRequestBody`: the streamed agent draft as one state machine (ADR-0037) | web and desktop (`features/agent-builder`), mobile (`features/agent-builder`) |
| | `localAgentPrompt`, `validateLocalAgent`, `localAgentPath`: the local agent (`AGENTS.md`) and the loader's caps | desktop (`features/agent-builder`) |
| | `agentBranches`: the one branch question (local or Elitea agent) | web, desktop, mobile |
| | `agentCreateBody`: the create-application body for a reviewed draft | mobile (the web review form keeps its own) |
| `@elitea/client-core/limits` | `NAME_MAX_LENGTH` (128) and `DESCRIPTION_MAX_LENGTH` (2000): the entity text limits of client contract 1.52 (issue 1968), the numbers the server enforces. `characterCount` counts code points as the server counts runes; `textLimitState`, `exceedsLimit` feed a counter and the submit gate; `clipToLimit` is for text a client derives, never for what the user typed | web and desktop (`shared/lib/textLimits.ts`), mobile (`ui/textLimit.ts`, `TextField` `characterLimit`) |
| `@elitea/client-core/support` | `effectiveSupportContact`, `normalizeSupportContact`, `supportContactLink`: the IT support line (client contract 1.45, ADR-0052 decision 7): the managed `support_contact` beats the workspace's, one line of at most 200 characters, and at most one `https:`, `mailto:` or `tel:` link made from it | desktop (`widgets/account-menu`, Settings › Troubleshoot), mobile (`security/supportContact.ts`) |
| `@elitea/client-core/toolkit` | `readToolkitCredentialReference`, `collectCredentialTitles`, `isToolkitCredentialMissing`: whether the credential a toolkit's settings name (`<type>_configuration.elitea_title`) still exists; an unsettled read is never "missing" | web (`entities/credential`: tool cards, chat participants #4029), mobile (`api/queries/toolkitIssues.ts`, #4010) |
| `@elitea/client-core/telemetry` | `scrubReport`: the client error report (ADR-0058 §12, the payload of E9.1b) with every rule applied before it leaves the device: fields outside the report shape (and so any conversation content: chat text, prompts, tool arguments) dropped; home-directory paths reduced to `~` (`/Users/x`, `/home/x`, `C:\Users\x`, in `file://` URLs and stack frames); URL queries and fragments removed (a frame's `:line:column` kept); `Authorization` values, bearer tokens, JWTs, credential parameters and long opaque tokens replaced; message cut at 1 KiB, stack at 8 KiB, breadcrumbs limited to the allowlisted types and the newest 20, the body under 16 KiB. `scrubText`, `scrubRoute` are its rules. The cases are `test/scrub-cases.json` (V8, JavaScriptCore/Hermes and Rust panic stacks), a fixture for the desktop host and the server scrubber too | web, desktop, mobile (each reporter story adopts it: E9.3, E9.4a, E9.5) |
| | `resolveTelemetryLevel({policy, userChoice, managedLevel})`: the effective level (`off`, `errors`, `errors_and_performance`) and whether the Settings control is visible or hidden with a reason. Order: `forbidden` (off, hidden), `required` (the policy level, hidden), a managed level (hidden, `managed`), the person's choice (at most the policy level), then `default_on` (the policy level) or `default_off` (off). A missing or unknown policy reads as `forbidden` | web, desktop, mobile |
| `@elitea/client-core/wiki` | The DeepWiki readers (#3983-#3986, #3993): `parseCitations` / `splitCitations` / `cleanHeading` (the citation markers), `buildSourceLink` (lines on the code host at a commit, or null), `answerSourcesFromText` (an answer's sources), `wikiToolkitIdOf` / `inventoryCitationsOf` (what a `wikis_query` or `inventory_search` output names), `getConfiguredRepoIdentity` / `filterManifestsByRepo` (which wikis a toolkit's repository owns), `manifestPages`, `buildWikiTree`, `versionOptions` / `openVersion`, `createSlugger` / `slugify` (heading anchors), `wikiPageObjectKey` and the manifest types | web (`entities/wiki`, `features/wiki-browser`, chat `AnswerSources`), mobile (`api/queries/wikis.ts`, `features/wiki`, `features/chat/AnswerSources.tsx`) |
| `@elitea/client-core/brand` | `ELITEA_MARK_SVG`, `ELITEA_MARK_VIEWBOX`, `ELITEA_MARK_ASPECT`: the Elitea mark | mobile (`components/EliteaMark.tsx`) |
| | `DEFAULT_PRODUCT`, `DEFAULT_BRAND_HUE`: the default identity | web (`defaultPackSync.test.ts`), mobile (`EliteaMark.tsx`) |
| | `DEFAULT_PACK_ACCENTS`: the default pack's accent inputs | mobile (`theme/brandPack.ts`) |

## Brand: one source, derived copies

The canonical artwork is `src/brand/logo-mark.svg` and `src/brand/logo-full.svg`.
The canonical identity is `src/brand/identity.ts`. Edit only these files.

`scripts/gen-brand.mjs` writes the derived copies of the artwork:

- `src/brand/mark.gen.ts`: the mark as a string, for React Native `SvgXml`
- `apps/elitea-web/public/brand/{logo-mark,favicon,logo-full}.svg`: the files the default pack's `assets.*` name
- `apps/elitea-web/src/shared/ui/icons/svg/{logo-mark-icon,logo-icon}.svg`: `<LogoMarkIcon>` and `<LogoIcon>`

The default pack (`apps/elitea-web/src/shared/brand/tokens/default.pack.json`)
and `src/brand/defaultPack.gen.ts` are hand-maintained: the generator that
wrote them (`gen-brand-tokens.mjs`) read the `apps/elitea-ui` palettes and went
with that submodule. Edit them alongside `identity.ts`;
`apps/elitea-web/src/shared/brand/__tests__/defaultPackSync.test.ts` fails when
the three disagree.

Run the artwork generator after an edit:

```bash
node libs/ts/client-core/scripts/gen-brand.mjs
```

It has a `--check` mode, and `ci-web.yml` runs it. These values are the
product DEFAULT only. ADR-0024 runtime branding is unchanged: a workspace brand
pack replaces the name, the colours and the artwork at run time on every client.

## How each app consumes the source

| Tool | Configuration |
| --- | --- |
| Web `tsc`, Vite, Vitest | `tsconfig.json` `paths`: `"@elitea/client-core/*": ["../../libs/ts/client-core/src/*/index.ts"]`, through `vite-tsconfig-paths`. `vite.config.ts` adds the package to `server.fs.allow`. |
| Web and elitea-main images | The Containerfiles keep the repository layout (`/build/apps/elitea-web`) and copy `libs/ts/client-core/` next to it. |
| Mobile `tsc` | The same `paths` entry in `apps/elitea-mobile/tsconfig.json`. |
| Mobile Metro (Expo SDK 58) | `tsconfigPaths` (on by default) resolves the alias. `metro.config.js` adds the package to `watchFolders` and the app's `node_modules` to `resolver.nodeModulesPaths`, so a Babel helper that the transform adds to a package file resolves. |
| Mobile jest | `moduleNameMapper` for the alias, and `moduleDirectories` with `<rootDir>/node_modules` for the same reason. |

The source uses extensionless relative imports, because the apps do not set
`allowImportingTsExtensions`. Keep every file free of React, MUI, React Native,
storage and `fetch`.

## Checks

```bash
cd libs/ts/client-core
npm test                  # node:test on the TypeScript source (Node >= 24 strips the types)
npm run typecheck         # strict, with the web app's TypeScript and @types/node
npm run check:generated   # the derived artwork matches the canonical SVGs
```

`npm test` loads `test/register.mjs`, a resolve hook that maps an extensionless
import to its `.ts` file. The typecheck uses `apps/elitea-web/node_modules`, so
run `npm ci` in `apps/elitea-web` first. `ci-web.yml` (job `gates-static`) runs
all three. `ci-mobile.yml` compiles, tests and bundles the package through the
mobile app.

## Decisions (2026-10-21)

The investigation compared what each app implements today. Only logic that is
pure, equivalent in both apps, and a drift risk moved here.

### Shared

- **The SSE parser.** The desktop parser (`shared/desktop/sseParser.ts`) was a
  port of the mobile parser (`api/sse/parser.ts`), and the two had drifted
  already. The desktop copy commits the resume cursor at dispatch, as the
  WHATWG standard says. The mobile copy moved the cursor on an `id:` line of
  an event that was then cut off, so a resume could skip that event. The
  shared parser is the desktop one, so the mobile app gets the fix. The
  option is `maxEventChars` (the bound is on UTF-16 code units). The tests of
  both copies are merged here. The mobile test that replays its recorded
  streams stays in the app, because the fixtures are the app's.
- **The stream vocabulary.** The web app listed every frame type
  (`SocketMessageType`). The mobile app compared string literals. Both used
  the same event names, the same failure, delta and tool-call sets, and the
  same pause reasons. A new or renamed frame type now changes one list.
- **The brand defaults.** The mobile app kept a verbatim copy of the mark
  (with a parity test that read the web file) and hand-copied the default
  pack's hue and accents. The web app had three copies of the mark artwork
  (public, favicon, icon). All of them now derive from one source.

- **The agent builder (2026-10-26, ADR-0037).** The draft stream's frames,
  the builder's states (idle, streaming, review, failed), the request body
  with its bounded history, the local agent's caps and the branch question.
  Each host keeps its own HTTP client (the web `http.ts`, the mobile
  `expo/fetch` transport) and its own screens; the review form is the web
  one on web and desktop. The schemas are not copied here: they are
  `AgentDefinition` and `LocalAgentDefinition` in `v2.yaml`, served by
  `getAgentSchema`, and the constants here only mirror the loader's caps.

### Not shared, with the reason

- **Conversation delta sync (`changes_since`, tombstones, the sync cursor,
  page patching).** Only the mobile app syncs deltas. The web and desktop
  clients read the grouped folder listing and patch it in place
  (`removeRow`, cache invalidation): they have no cursor, no tombstones and
  no infinite pages. The mobile sync engine writes to its encrypted SQLite
  store in the same transaction as the cursor (`sync/engine.ts`,
  `db/repo.ts`), and its page patching works on TanStack `InfiniteData`.
  Neither part is pure or has a second consumer. Move the cursor and
  tombstone rules here when a second client syncs deltas, for example a
  desktop offline cache.
- **Turn-state reduction.** The reducers differ on purpose. The web reducer
  folds frames into the full message tree: sub-agents and their ownership,
  swarm hand-offs, reasoning, canvas, static pipeline pauses and node
  recovery. The mobile reducer folds one turn into a flat state for a phone
  thread: one answer, a capped tool list and one pause. The desktop Local
  work reducer (`features/workspace/model/turnReducer.ts`) folds a different
  channel, the host's `agent://event` stream. A shared reducer would force
  one view model on three different screens. The rules they agree on (the
  frame classes above) are shared.
- **Colour parsing and brand-pack mapping.** The web `color.ts` parses any
  CSS colour to re-hue the whole MUI palette. The mobile `theme/color.ts` is
  a strict allowlist, because it reads colours from a server pack into
  native styles. Their contracts are different.
- **Theme tokens.** The web palette is the MUI token set of the default pack
  (`default.pack.json`, `palette.augment.d.ts`). The mobile app has its own
  design system ("Elitea AI design tokens v1", `docs/design-tokens.json`),
  and reads only an allowlist of pack tokens (`TOKEN_MAP`). The default pack
  stays generated in the web app, and elitea-main pins its copy to it.

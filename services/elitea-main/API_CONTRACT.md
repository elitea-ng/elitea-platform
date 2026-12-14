# API Contract: SPA ↔ Go Backend

This document defines the exact response shapes expected by the EliteaUI SPA for each endpoint served by `elitea-main`. The SPA (RTK Query) is the source of truth — the Go backend must match these shapes exactly.

**Exception: the client contract.** For the operations tagged `client` in `api/openapi/v2.yaml`, the source of truth is the spec plus its committed lock (`api/openapi/client-contract/v1.lock.json`), not the SPA. Native clients ship on their own release cycle, so those operations follow the additive-only rules in [Client contract](#client-contract-adr-0025) below. If the SPA needs one of them to change incompatibly, that change is a contract major bump.

## Response Shape Legend

| Shape | JSON | Used by |
|-------|------|---------|
| **Paginated rows** | `{"rows": [...], "total": N}` | Most paginated lists (apps, skills, toolkits, tags, icons, public apps) |
| **Paginated items** | `{"items": [...], "total": N, "offset": N, "limit": N}` | Configurations only |
| **Plain array** | `[...]` | Authors, trending authors, default icons, permissions |
| **Single object** | `{...}` | Detail endpoints, settings, mutations |
| **Wrapped result** | `{"result": {...}}` | Fork toolkit |

---

## Endpoint Contract Table

### Applications (`/elitea_core/applications/...`)

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /applications/prompt_lib/{pid}` | `v2apps.List` | `{"rows": [...], "total": N}` | ✅ OK |
| `GET /application/prompt_lib/{pid}/{aid}` | `v2apps.Get` | Single object `{id, name, version_details, ...}` | ✅ OK |
| `GET /versions/prompt_lib/{pid}/{aid}` | `v2apps.ListVersions` | `{"items": versions}` | ⚠️ NEEDS CHECK — SPA usage unclear |
| `GET /version/prompt_lib/{pid}/{aid}/{vid}` | `v2apps.GetVersion` | Single version object | ✅ OK |

### Public Applications

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /public_applications/prompt_lib` | `coreHandler.PublicApplications` | `{"rows": [...], "total": N}` | ✅ OK |
| `GET /public_application/prompt_lib/{aid}[/{vname}]` | `coreHandler.publicApplicationDetail` | Single object `{id, name, version_details, ...}` | ✅ OK |

### Admin Published Agents

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /admin_published_agents/administration` | `coreHandler.AdminPublishedAgents` | `{"items": [...], "total": N}` | ⚠️ UNKNOWN — admin UI may expect `items` or `rows` |

### Icons

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /upload_icon/prompt_lib/{pid}` | `coreHandler.ListUploadedIcons` | `{"rows": [...], "total": N}` | ✅ FIXED |
| `GET /default_icons/prompt_lib/{pid}` | `coreHandler.DefaultIcons` | **Plain array** `[...]` | ✅ FIXED |
| `GET /upload_skill_icon/prompt_lib/{pid}` | `coreHandler.ListSkillIcons` | `{"rows": [...], "total": N}` | ✅ FIXED |
| `POST /upload_skill_icon/prompt_lib/{pid}[/{vid}]` | `coreHandler.UploadSkillIcon` | icon_meta object `{name, url, size, ...}` | ✅ FIXED |
| `PUT /upload_skill_icon/prompt_lib/{pid}/{vid}` | `coreHandler.UpdateSkillIcon` | `{"updated": true}` | ✅ FIXED |
| `DELETE /upload_skill_icon/prompt_lib/{pid}/{name}` | `coreHandler.DeleteSkillIcon` | `{"ok": true}` | ✅ FIXED |

Skill icons share the agent icons' `icons` bucket and their public
`/icons/{pid}/{filename}` download route; a `skill_` filename prefix separates
the two galleries. See `internal/api/v2/eliteacore/skill_icon.go` for why the
prefix lives in the filename rather than in a key directory.

### Skills (`/elitea_core/skills/...`)

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /skills/prompt_lib/{pid}` | `v2skills.List` | `{"rows": [...], "total": N}` | ✅ OK (needs verify) |
| `GET /skill/prompt_lib/{pid}/{sid}[/{vid}]` | `v2skills.Get` | Single skill object | ✅ OK |

### Toolkits (`/elitea_core/tools/...`)

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /tools/prompt_lib/{pid}` | `v2toolkits.List` | `{"rows": [...], "total": N}` | ✅ OK |
| `GET /tool/prompt_lib/{pid}/{tid}` | `v2toolkits.Get` | Single toolkit object | ✅ OK |
| `GET /toolkits/prompt_lib/{pid}` | `v2toolkits.ListTypeSchemas` | Type schemas array | ✅ OK |
| `GET /toolkit_types/prompt_lib/{pid}` | `v2toolkits.ListTypes` | `{"rows": [...], "total": N}` | ✅ FIXED |
| `GET /toolkit_available_tools/prompt_lib/{pid}/{tid}` | `v2toolkits.AvailableTools` | `{"tools": [...], "total": N}` | ⚠️ NEEDS CHECK |
| `POST /fork_toolkit/prompt_lib/{pid}` | `v2toolkits.ForkToolkit` | `{"result": {...}}` | ⚠️ NEEDS CHECK |
| `GET /index_meta/prompt_lib/{pid}/{tid}` | `v2toolkits.IndexMeta` | **Plain array** `[...]` | ✅ FIXED |

### Tags (`/elitea_core/tags/...`)

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /tags/prompt_lib/{pid}` | `v2tags.List` | `{"rows": [...], "total": N}` | ✅ OK |

### Configurations (`/configurations/...`)

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /configurations/{pid}` | `v2configs.List` | `{"items": [...], "total": N, "offset": N, "limit": N, "shared": {...}}` | ✅ OK |
| `GET /configuration/{pid}/{cid}` | `v2configs.Get` | Single config object | ✅ OK |
| `GET /models/{pid}` | `v2configs.ListModels` | `{"items": [...], "total": N}` | ✅ OK |

### Social (`/social/...`)

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /social/authors/{pid}` | `v2social.ListAuthors` | **Plain array** `[...]` | ✅ FIXED |
| `GET /social/author/` | `v2social.GetAuthor` | Single object `{id, name, email, ...}` | ✅ OK |
| `PUT /social/author/` | `v2social.UpdateAuthor` | `{"ok": true}` | ✅ OK |

### Trending Authors (`/elitea_core/trending_authors/...`)

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /trending_authors/prompt_lib/{pid}` | `coreHandler.TrendingAuthors` | **Plain array** `[...]` | ✅ FIXED |

### Author Detail (`/elitea_core/author/...`)

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /author/prompt_lib/{aid}` | `coreHandler.Author` | Single object `{id, name, email, ...}` | ✅ OK |

### Agent Categories

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /agent_categories/prompt_lib/{pid}` | `coreHandler.AgentCategories` | `{"categories": [...], "total": N}` | ✅ OK (SPA uses `data?.categories`) |

### Recommendations

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /recommendations/prompt_lib/{pid}` | `coreHandler.Recommendations` | `{"applications": [...], "total": N}` | ✅ FIXED |

### Notifications

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /notifications/notifications/prompt_lib/{pid}` | `notificationsapi` (reviewed route; `coreHandler.Notifications` only where it is not composed) | `{"rows": [...], "total": N}` | ✅ OK — `client` contract |

### Users/Roles

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /users/{mode}/{pid}` | `coreHandler.Users` | `{"rows": [...], "total": N}` | ✅ OK |
| `GET /roles/{mode}/{pid}` | `coreHandler.Roles` | **Plain array** `[...]` | ✅ OK |

### Permissions

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /permissions/prompt_lib/{pid}` | `coreHandler.Permissions` | **Plain array** `[{name, enabled}, ...]` | ✅ OK |

### Platform Settings

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /platform_settings/prompt_lib[/{pid}]` | `coreHandler.PlatformSettings` | Single settings object | ✅ OK |

### Project Context

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /project_context/prompt_lib/{pid}/project-context` | `coreHandler.ProjectContext` | `{"content": "...", "enabled": bool}` | ✅ OK |
| `GET /project_info/prompt_lib/{pid}/project-info` | `coreHandler.ProjectInfo` | `{"name": "...", "icon_meta": ...}` | ✅ OK |

### Search Options

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /search_options/prompt_lib/{pid}` | `coreHandler.SearchOptions` | `{"tags": [...], "collections": [...]}` | ✅ OK |

### Chat Config

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /chat_config/prompt_lib/{pid}` | `coreHandler.ChatConfig` | `{"models": [...], "default_model": "..."}` | ✅ OK |

### Collections

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /collections/prompt_lib/{pid}` | `coreHandler.ListCollections` | `{"rows": [...], "total": N}` | ✅ OK |
| `GET /collection/prompt_lib/{pid}/{cid}` | `coreHandler.GetCollection` | Single object `{id, name, applications: {rows, total}, pipelines: {rows, total}}` | ✅ OK |

### Pin/Unpin

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `POST /pin/prompt_lib/{pid}/{type}/{eid}` | `coreHandler.Pin` | `{"ok": true}` | ✅ OK |
| `DELETE /pin/prompt_lib/{pid}/{type}/{eid}` | `coreHandler.Unpin` | `{"ok": true}` | ✅ OK |

### Conversations

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /conversations/prompt_lib/{pid}` | `v2convs.List` | `{"rows": [...], "total": N}` or plain array | ⚠️ NEEDS CHECK |
| `GET /messages/prompt_lib/{pid}/{cid}` | `v2convs.ListMessages` | `{"items": [...], "total": N, "page": N, "page_size": N, "total_pages": N}` | ✅ OK — `client` contract (`listConversationMessages`) |

### Support Assistant

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /support_assistant/config/` | `coreHandler.SupportConfig` | Single config object | ✅ OK |

### Context Manager

| Endpoint | Go Handler | Expected Response | Status |
|----------|-----------|-------------------|--------|
| `GET /context_manager/summaries/{pid}/{cid}` | `v2contextmgr.ListSummaries` | `{"summaries": [...]}` | ⚠️ NEEDS CHECK — unique key name |

---

## Client contract (ADR-0025)

Native clients (mobile and desktop) are built and released separately from a deployment, and one client talks to many deployments of different versions. Decision 6 of ADR-0025 therefore makes the operations they depend on a declared contract.

### What is in it

Every operation tagged `client` in `api/openapi/v2.yaml`. `client` is always the **last** tag, because the web client's generator (orval `tags-split`) files an operation under its first tag. The gate refuses `client` in any other position.

| Area | Operations |
|------|-----------|
| Discovery | `getClientDiscovery` (`GET /.well-known/elitea-client`), `getBrandingPackJSON` |
| Native sign-in | `authorizeNativeClient`, `exchangeNativeToken`, `revokeNativeToken` |
| Device registry | `listNativeDevices`, `revokeNativeDevice` |
| Projects | `listProjects` — `GET /api/v2/projects/project/default/1`. The trailing `1` is a literal path segment, not a filter. The route answers every project the caller can open. |
| Conversations | `listConversations`, `getConversation`, `createConversation`, `deleteConversation` |
| Messages | `listConversationMessages` |
| Chat | `sendChatMessage`, `regenerateChatMessage`, `continueChatExecution`, `uploadConversationAttachment` |
| Streaming | `streamExecutionEvents` (`GET /api/v2/executions/{project_id}/{execution_id}/events`) |
| Notifications | `listNotifications`, `markNotificationsSeen`, `markNotificationSeen`, `streamNotificationEvents` |
| Participants (1.1) | `addConversationParticipants`, `deleteConversationParticipant`, `listParticipantCandidates` |
| Agents, skills, toolkits (1.1) | `listApplications`, `getApplication`, `listApplicationSkills`, `listToolkitInstances`, `listToolkitAvailableTools` |
| Tool history (1.1) | `listMessageTraces`, `getMessageTrace` |
| Attachments (1.1) | `downloadConversationAttachment` |
| One attachment's delete (1.14) | `deleteConversationAttachment` |
| Current user (1.2) | `getCurrentAuthor` (`GET /api/v2/social/author`) |
| Stop (1.3) | `cancelChatExecution` (`DELETE /api/v2/elitea_core/task/prompt_lib/{project_id}/{response_message_id}`) |
| Message feedback (1.3) | `getMessageFeedback`, `setMessageFeedback`, `deleteMessageFeedback` |
| Export (1.3) | `exportConversation` |
| Notification deletes (1.3) | `deleteNotification`, `deleteNotifications` |
| Suggestions and discover (1.3) | `getRecommendations`, `listPublicApplications` |
| Memories (1.3) | `listMemories`, `deleteMemory`, `clearMemories` |
| Usage and budget (1.3) | `getProjectUsage`, `getProjectBudget`, `getMemberBudget` |
| Rename (1.4) | `updateConversation` (`PUT /api/v2/elitea_core/conversation/prompt_lib/{project_id}/{conversation_id}`) |
| Internal tools (1.15) | `updateConversationInternalTools` (`PATCH /api/v2/elitea_core/conversation_internal_tools/prompt_lib/{project_id}/{conversation_id}`) |
| Pins (1.4) | `pinEntity`, `unpinEntity` (`POST`/`DELETE /api/v2/social/pin/prompt_lib/{project_id}/conversation/{conversation_id}`) |
| Local turns (1.5) | `startLocalTurn` (`POST /api/v2/elitea_core/local_turn/prompt_lib/{project_id}/{conversation_id}`), `commitLocalTurn` (`POST /api/v2/elitea_core/local_turn_commit/prompt_lib/{project_id}/{execution_id}`) |
| Resolved definition (1.6) | `resolveApplicationVersion` (`GET /api/v2/elitea_core/resolved_version/prompt_lib/{project_id}/{application_id}/{version_id}`) |
| Remote toolkit call (1.6) | `executeRemoteToolkitTool` (`POST /api/v2/elitea_core/remote_toolkit_call/prompt_lib/{project_id}/{toolkit_id}`) |
| Cloud browser view (1.40) | `viewBrowserSession` (`GET /api/v2/browser_sessions/{session_id}/view`, a WebSocket) |
| Computer use screenshots (1.41) | `uploadLocalTurnScreenshot` (`POST /api/v2/elitea_core/local_turn_screenshot/prompt_lib/{project_id}/{execution_id}`) |
| Avatar pack media (1.46) | `getAgentMedia` (`GET /api/v2/agent_media/{project_id}/{file}`, public, not version-gated) |

Contract 1.1 also adds the discovery document's `attachments` policy, typed attachment items on messages (`AttachmentMessageItem`), the `sender` of a `chat_user_mentioned` notification, and the agent progress frame catalogue below. A client gates each on `client_contract` ≥ 1.1 and treats a 404 or 501 from an older server as "not available".

Contract 1.2 adds the client's "who am I" read and a distinct frame for a paused tool call:
- `getCurrentAuthor` (`GET /api/v2/social/author`) answers the caller's `id` (user id), `name` (display name), `email`, `avatar` (a URL, absolute or relative to the deployment origin; `""` when none) and `personal_project_id`. `personal_project_id` is `""` while a fresh account's personal project is still being provisioned (the first read starts it): poll until it is set. Every other key in the answer is outside the client's concern and may be ignored.
- `agent_tool_paused` (below). A tool call that pauses for the user — a sensitive tool awaiting approval, or a clarifying question — is no longer reported as `agent_tool_error`, and its stored trace step (`listMessageTraces`) has `is_error: false` with a pause `finish_reason`. A 1.1 server sends `agent_tool_error` with the LangGraph interrupt as its text for the same call.

Contract 1.3 tags reads and writes the web app already served, describes the server-side stop, and adds data controls to the policy:
- **Stop** (`cancelChatExecution`) stops the run on the server; dropping the stream alone does not, and the run keeps spending the budget. Only the conversation's author or the user who asked may stop it; an invalid project id answers 403 (the project permission check runs first), not 400. A repeated stop by the same caller answers 204 again, also after the run settled; an answer that completed or failed on its own, or is not the caller's, answers 409 without saying which. A stopped turn with no output is removed with its question; one with partial output keeps it. A stopped regeneration with no output keeps its question and its answer, settled empty (`is_error: false`, no items): the previous answer's text is not restored, but its feedback is kept. The response message id is matched case-insensitively (the server folds it to its lowercase canonical spelling), unlike `question_id`. After a 204, close the stream and reload the transcript. Both workers honour it: the run's desired state becomes CANCELLED, which the Python worker reads on its next lease poll or output acknowledgement (a synchronous SDK step already running completes first, and the run still settles as cancelled) and the Rust worker through its lease monitor, which stops the model run (`native_agent_lifecycle.rs` `drive_native_stream`; covered by `output_delivery_tests.rs` `durable_stop_interrupts_only_the_owned_run_then_settles_cancelled` and the Python delivery suites).
- **Regenerate** has one handler, the reviewed agent-execution route. A stub that answered `{"ok": true}` without running anything used to be mounted on the same path and is removed (`TestRegenerateHasOneHandlerTheReviewedOne`).
- **Notification deletes** reach the caller's other devices as `deleted` tombstones in the `changes_since` delta, so a dismissed notification does not come back.
- **Discover**: `listPublicApplications` is the catalogue of published agents (`rows[].project_id` is always the public project; `version_id` is the published version; the icon is in `meta.icon_meta`). To chat with one, create a conversation in the caller's personal project (`createConversation`) and add the agent as a participant (`addConversationParticipants` with `entity_name: application`, `entity_meta: {id, project_id: <row.project_id>}`, `entity_settings: {version_id}`). The turn resolver admits exactly one foreign project, the public one, and only a `published` version (`agent_catalogue_turn_postgres_integration_test.go`); nothing is forked or copied. Any other project's agent is refused at send.
- **Usage and budget** are totals only: billing has no per-model or per-agent dimensions in the budget figures.
- **Data controls** in the policy (public in discovery and full in the token response): `allow_share_out` (copy, share, export; default true), `allow_share_in` (system share sheet into the app; default true), `allow_cloud_stt` (speech recognition that leaves the device; default false), `notification_preview` (`none` or `title`; default `none`; treat an unknown value as `none`), `allow_notification_actions` (default true), `allow_system_surfaces` (titles on widgets and quick actions; default false, which means counts only). The client enforces them; an admin sets them in the `native_client_policy` Configuration section.

Contract 1.4 serves the Chats list's row actions (agent-zefir issue 6): rename, pin and unpin, each reaching the caller's other devices through the conversation list's `changes_since` delta.
- **Rename** (`updateConversation`) is the PUT the web app's rename already sends, with the same permission (`models.chat.conversation.update`) and the same conversation access rule (the chat authority's detail rule; a conversation the caller cannot see answers 404). It writes only the keys the body states, so `{"name": ...}` alone renames and leaves privacy, folder, instructions and settings alone. `name` is trimmed; a name that is not a string, is blank after trimming, is longer than 256 characters or contains a control character answers 400 and writes nothing (a 1.3 server stored nothing for an empty name and answered 200). The answer is the stored conversation with `id` as a string, as `createConversation` answers it. The renamed row comes back in the delta with its new `name` and `updated_at`.
- **Pins** (`pinEntity` / `unpinEntity` with `entity_type` `conversation` and the numeric conversation id) are the project's shared pin, the one the web app's "Pin on top" sets: one pin per project and conversation, kept for the members of the project rather than per member. Pinning needs the same conversation access as reading it (404 otherwise, and nothing is stored). Both answer `{"ok": true}`; a repeated unpin succeeds.
- **`is_pinned`** is on every conversation list row, in the page and in the delta. It is only the flag: the row never names who pinned it. A new pin and an unpin that removed a pin stamp the conversation's sync position in the same transaction as the pin, so the delta re-delivers the row to every member who can see the conversation (a web pin reaches the app, and the other way round), and a member who cannot see a private conversation is told nothing of its pin. A pin does not change the row's `updated_at`; a repeated pin or unpin changes nothing and re-delivers nothing. Like every change, the row is re-delivered while it is inside the delta's settle window and not after (`conversation_pin_sync_postgres_integration_test.go`).
- **Delete** is unchanged and confirmed for a pinned conversation: one `deleted` tombstone, no row, and the pin goes with the conversation.

Contract 1.5 serves the desktop app's local work (ADR-0029).
- **`local_work`** is a new group in the token response's `client_policy` (ADR-0029 decision 6): `allowed` (default false), `shell` (default true), `max_sandbox_mode` (`read-only`, `workspace-write` or `full-access`; default `workspace-write`; the widest mode allowed, treat an unknown value as `read-only`), `network` (default false), `command_allow`, `command_deny` and `path_deny` (pattern lists, at most 200 patterns of at most 512 bytes; a deny wins), `local_mcp` (default false), `local_index` (default true), `cloud_sync` (default false) and `memory_write` (default true; recall is always allowed). Discovery publishes only `local_work_allowed`. The desktop enforces the group; the server refuses a local turn start while `allowed` is false. An admin sets it in the `native_client_policy` Configuration section, where the save refuses an unknown sandbox mode and a blank, too long or control-character pattern.
- **Local turns** (ADR-0029 decision 5c). A native token or PAT caller only; a browser session answers 403 `local_turn_requires_token`. The permission is the chat send's, `models.chat.messages.create`.
  - `startLocalTurn` refuses with 403 `local_work_disabled` while `local_work.allowed` is false. Otherwise it opens an execution owned by the caller in the conversation (`elitea_runtime.local_turn_executions`, shared 0155) and answers its `execution_id`, `response_message_id`, `expires_at` (24 h) and `memory_recall`. Send `execution_id` as `X-Elitea-Execution-Id` on the turn's `/llm` calls; the edge keeps it while the turn is live (uncommitted and before the deadline, or committed less than 5 minutes ago). `memory_recall` comes from the cloud admission's resolver, recomputed on every call; append its `text` to the instructions after one blank line. The same `question_id` replays the start (`created: false`). The turn is bound to the credential family that started it (a native device session, whose access tokens rotate under one anchor token, or one PAT): the commit, a remote toolkit call and `/llm` attribution all require that family, so another device or token of the same user gets 404 `local_turn_not_found` (and its `/llm` id is dropped), and the same `question_id` from it answers 409 `local_turn_conflict`. The answering agent's version is pinned at the start: switching the participant's version mid-turn does not change the turn.
  - `commitLocalTurn` writes the question (uuid `question_id`), the answer (`response_message_id`), the tool and thinking steps (as trace steps, `listMessageTraces`) and the resolved HITL exchanges through the existing chat and trace tables, so other clients receive them in the `changes_since` delta. Both messages are dated at the commit, after every message the conversation already holds (the question, then the answer), and carry `executed_by: desktop`; the memory recall's "previous turn" counts a local turn from its start, so a memory saved while it ran is still reserved for the next turn; the answer carries `memories_used`, `hitl_exchanges`, `resolved_hitl_interrupt_ids` and the bounded `local_work` report (at most 50 commands of 300 bytes and 200 paths of 400 bytes, plus the reported totals). An audit event (`event_type` `agent`, entity `local_turn`) summarises the commands and paths. The server cannot verify the report; it is what the client said. The same body replays (`created: false`); another body answers 409; another caller 404; a turn past its deadline 410.
  - No worker runs a local turn: it is not in `execution_jobs`, has no events stream, and does not count against the cloud admission cap.

Contract 1.6 serves what a desktop's local agent loop needs from the cloud (ADR-0029 decisions 3 and 5).
- **Resolved definition** (`resolveApplicationVersion`, decision 5a). An agent or pipeline version resolved for execution: the saved version after the same freeze a cloud turn's admission runs (model resolved, blocked toolkits dropped, configuration references expanded, internal MCP selection applied, skills frozen), with every credential removed. It shares that freeze with the worker's private runtime-context route and differs only after it: the worker's route redeems the sealed references, this one never does. Each tool has a `kind`: `remote_toolkit` (no settings and no meta; `selected_tools` (after the guardrails removed blocked names) with `all_tools` (true only when the author selected nothing, which means every tool; an empty `selected_tools` with `all_tools: false` means every selected tool is blocked and none may be called) and a `toolkit_ref` of `toolkit_id`, `project_id` and a stable opaque `ref`, `tkr1_` plus 32 hex, derived from the project, the agent, the version, the toolkit and its type, so it names this toolkit of this version only), `application` (a nested agent: resolve its `application_id`/`application_version_id` with the same operation) or `platform_mcp` (`server_name`, one of the internal builders `mcp_elitea_internal_*` the version selects; since client contract 1.16 also `selected_tools`/`all_tools` — the frozen selection, every tool of the server, less what the guardrails block: `all_tools` stays true while they block none of its tools, and once they block one it is false and `selected_tools` lists the remaining tools, the same predicates executeRemoteToolkitTool admits a call with —, `tools` (`[{name, description}]`, the tools it offers as the server's internal MCP endpoint lists them, each description at most 512 bytes; absent where no MCP server is composed) and a `toolkit_ref` whose `toolkit_id` is `0` and whose `ref` is derived the same way with the server's type, so the desktop runs its tools through executeRemoteToolkitTool; a server older than 1.16 sends no ref). A `{{secret.*}}` reference anywhere else (instructions, a variable value) reads `[secret withheld]`, and `withheld_secrets` lists the JSON Pointer (RFC 6901, into `version_details`; sorted, empty when none) of every string so rewritten: a local run would see the placeholder, so the desktop can choose to run that agent in the cloud instead. Memory recall is not in it (startLocalTurn answers it). The permission is the version read, `models.applications.version.details`; browser sessions are served too (a read). The frozen `project_context` is included only when the caller also holds `models.project_context.view` (the project context read routes' permission); otherwise it is omitted, `project_context_withheld` is true and `definition_sha256` is computed over the document served. 404 for an absent pair, 422 `application_version_unresolvable` for a version a cloud run would refuse too, 501 where the deployment runs no cloud agents, 503 for a dependency fault. `definition_sha256` changes with `version_details` and the ids; the `ETag` is a digest of the whole answer (so `withheld_secrets` and `project_context_withheld` too). It is resolved on every call, under the caller's permissions; an `If-None-Match` naming the current `ETag` then gets `304` with that `ETag` and no body, and a caller who may not read the version gets its 403/404, never a 304.
- **Remote toolkit call** (`executeRemoteToolkitTool`, decisions 3 and 5b). Runs ONE tool of ONE saved toolkit (or project MCP server toolkit) on a cloud worker through `toolkit.call_tool.v1`, the path test_tool uses, under the caller's grants; write operations are allowed. **Platform MCP servers** (client contract 1.16, issue 1231): `toolkit_id` `0` with a `platform_mcp` tool's `toolkit_ref` names one internal builder of the version (`mcp_elitea_internal_*`). Every check below applies the same way (the ref must be the one 5a gives that server of that version, else `toolkit_ref_mismatch`; a server the frozen version does not select is `tool_not_in_agent`; the guardrails' `mcp` and builder blocks are `tool_blocked`; sensitive confirmation, rate, audit with the builder type). The tool runs in process in Main through the same dispatch the internal MCP endpoint `/app/{project_id}/mcp/<category>` serves to a cloud turn, AS THE CALLER (each operation re-checks its own permission, so a viewer may list but not create; no token is minted and no worker is involved); `mcp_authorization_reference` is refused (400) for it. An unknown tool answers 422 `remote_tool_unsupported` `reason: unknown_tool` naming the server's tools; MCP exposure switched off answers 422 `reason: unsupported_toolkit`; an operation's refusal is 200 `ok: false`, `status: tool_error`. The same Idempotency-Key with the same body answers the first call's result without running it again, on whichever replica the retry reaches: the call's key (a hash of caller, project and Idempotency-Key) is claimed in the JetStream KV bucket `ELITEA_PLATFORM_MCP_REPLAY` before the tool runs and holds the answer for 15 minutes after it. A retry that finds the call still running waits up to 10 s for its answer (looking again after 250 ms, doubling to at most 4 s, at most 8 looks), then answers 409 `remote_toolkit_in_progress` (without `task_id`); the same key with another body is 409 `idempotency_conflict`; an answer too large to keep (over 192 KiB) is replayed as 200 `ok: false`, `status: tool_error`, `result_omitted: true` with the first call's `replayed_status`, never run again. A replica lost mid-call leaves its key in progress until it expires, so that call never runs a second time with that key. Without the store the call never runs: 503 `remote_toolkit_unavailable_now` (Retry-After) when the bucket cannot be reached, 501 `remote_toolkit_unavailable` on a deployment without the live-update NATS, or whose bucket was missing or misconfigured when elitea-main started (it starts anyway and logs an error naming the nats-bootstrap Job). The rate limit is checked before the key is claimed, as for a saved toolkit: while the caller is over it, a replay and a retry of a call still running are answered 429 too. The body is `execution_id`, `application_id`, `version_id`, `toolkit_ref`, `tool_name`, `arguments` (one JSON object) and optionally `confirmation`, `request_id`, `mcp_authorization_reference`; settings and a model are never accepted (unknown fields are refused with 400) and credentials are never returned. A toolkit that calls a model uses the running version's frozen `llm_settings` (its `model_name`, resolved against the project's model catalogue by the freeze, and its temperature, max_tokens, reasoning_effort). **The call has exactly the authority of a chat turn of the agent it runs in.** `execution_id` must name a live local turn (startLocalTurn's: this caller's, started with this credential family, this project's, not committed, not past its deadline, `local_work.allowed` on — the start/commit checks; 403 `local_work_disabled`, 404 `local_turn_not_found`, 409 `local_turn_already_committed`, 410 `local_turn_expired`). `application_id`/`version_id` must be the turn's agent version (the answering participant's mapped version, pinned when the turn started) or a nested agent reachable from it through `application` tools (bounded walk, depth 4); a nested agent's tools are reachable because a cloud turn of the parent reaches them through the child. The server freezes that version as resolveApplicationVersion does and answers 403 `tool_not_in_agent` unless the toolkit is one of its tools and `tool_name` is in the same `selected_tools` the resolved definition carries (or `all_tools` is true); 403 `tool_blocked` for a toolkit or tool the guardrails block (the freeze's predicates); 403 `toolkit_ref_mismatch` unless `toolkit_ref` is the one 5a gives that toolkit of that version. A model turn (no agent) calls no toolkit. A tool the guardrails mark sensitive answers 409 `confirmation_required` with `hitl_interrupt` (the chat `ClientFrameHitlInterruptDetail` shape, `guardrail_type: sensitive_tool`, `action_label`, `policy_message`; arguments not echoed) until the call carries `confirmation: {approved: true, approved_at, interrupt_id}`: `interrupt_id` echoes the 409's `hitl_interrupt.interrupt_id`, which the server derives from the turn, the toolkit, the agent version, the tool and the SHA-256 of the arguments and recomputes from the call it receives, so the approval runs that call only; it is used once (a repeat of the consuming request with the same Idempotency-Key is the same call; any other request presenting it gets 409 `confirmation_required` again, with the next interrupt id; consumptions are recorded in `elitea_runtime.local_turn_confirmations`, shared 0155); `approved_at` is RFC 3339, at most 15 minutes old (an older approval asks again) and not more than 5 minutes in the future; the approval travels to the worker as `sensitive_action_approval` in the run's runtime context, next to `sensitive_gate: "enforce"`, and both workers enforce `toolkit_security` themselves (the Python worker refuses a blocked tool and a run with no policy for every producer, and, under the gate, a sensitive tool without an approval; the Rust worker refuses every sensitive tool on this path). Only this call sends `sensitive_gate` and `sensitive_action_approval`: test_tool, the MCP toolkit run, the code platform and index start send the runtime context they always sent, so a worker built before these keys accepts their runs during a rolling deploy. Every call that names a tool writes an audit event (`remote_toolkit_call`: caller, project, toolkit, tool, turn, confirmation, outcome, SHA-256 of the arguments — never the arguments). At most 60 admitted runs a minute per caller per replica (429 `rate_limited`, Retry-After); only a call that admits a new run is counted, after every check — a refused or invalid call, and a retry whose Idempotency-Key already admitted its run, cost nothing (while the caller is over the limit, such a retry is answered 429 too). A native token or PAT caller only (a browser session answers 403 `remote_toolkit_requires_token`). The permission is new, `models.applications.tool.execute` (shared 0156: admin, editor and viewer — the roles that may chat — centrally and on every saved per-project matrix), not `tool.patch`. 200 `ok: true` with `result` (or `truncated`), or `ok: false` with `status: tool_error`; 409 `mcp_authorization_required` with `authorization_required` in the fields of `ClientFrameMcpAuthorizationRequest` (MCP OAuth references resolve server-side); 422 `remote_tool_unsupported` with `reason` `unsupported_toolkit`, `unknown_tool` (refused before anything runs) or `worker_refused` (the worker refused the tool: the Rust worker runs only read-only, non-sensitive tools in this path); 501 `remote_toolkit_unavailable` where no toolkit worker is composed; 502 `remote_toolkit_failed`; 504 `remote_toolkit_timeout` after the 60 s bounded wait, with the still-running `task_id`. Body at most 1 MiB. `Idempotency-Key` is REQUIRED (400 `idempotency_key_required`): a retry with the same key and body joins the run the first attempt admitted (scoped to caller and toolkit) and never runs the tool again — it answers the result once there is one, or 409 `remote_toolkit_in_progress` with `task_id` while that run is still going; after a 504, replay with the same key.

Contract 1.13 stops a same-name upload from overwriting an earlier file (issue 1059). `uploadConversationAttachment` stores a name the conversation already holds under the next number after the highest one held (`photo (1).jpg`, the number before the extension; a lost race may end on a random suffix) and answers that name in `filepath`; two concurrent uploads of one name always get two names (the key is reserved through the unique (bucket, key) index of `elitea_storage.objects` before the bytes are written). Existing objects and paths are unchanged. A client sends back the `filepath` it was given, as before, and from 1.13 needs no random suffix of its own; a busy name is never refused.

Contract 1.14 closes three follow-ups of 1.1 (issue 1062):
- **One file's delete** (`deleteConversationAttachment`, `DELETE /api/v2/elitea_core/attachments/prompt_lib/{project_id}/{conversation_id}/{name}`) removes one uploaded file that no message carries, addressed like the download, under `models.chat.attachments.delete` and the conversation's access rule (404 for a conversation the caller cannot see). A file any message carries (in any conversation of the project, so a fork's shared copy counts) answers 409 `attachment_in_use` and nothing is deleted; delete the message with its attachments instead. Bytes go before the record, so a 500 is retried safely. 204 on success, 404 for a file the route did not store.
- **Extraction warm-up**: an uploaded document's text is extracted in the background right after the upload and filed in the same sidecar a turn reads (`elitea_storage.attachment_extractions`, by object version), so the first turn that carries the file reads it instead of waiting. The warm-up shares the turn path's extraction slots, at most eight wait at once (more are skipped and the turn extracts), and it never delays or fails the upload. Images are not warmed.
- **Mentions on the message**: a user message's `metadata` carries `mentioned_user_ids` (the ids the sender tagged, in order, deduplicated, at most 64) and `mentions_everyone` (true for `@everyone`), stored at admission. A client renders exact mentions from them instead of matching names in the text. They are who was tagged, not who was notified. Messages sent before 1.14 have neither key.

Contract 1.15 lets a native client change a conversation's internal tools without racing other settings writes (issue 1060). `updateConversationInternalTools` (`PATCH /api/v2/elitea_core/conversation_internal_tools/prompt_lib/{project_id}/{conversation_id}`, body `{"internal_tools": [names]}`) replaces `meta.internal_tools` and no other key in one statement (jsonb_set over the row), under the PUT's permission and access rule. Names are checked against the catalogue the agent turn admits (`agent_chat.sql`; 400 for any other name), so a toggle can never make every later send answer 422; the turn's other 422 rule (a toolkit participant in an agent conversation) is about participants and does not apply to the list. `updateConversation` still replaces the whole `meta` it is sent, except that a document without `internal_tools` now keeps the stored list, so a PUT of other settings and a PATCH of the list never clobber each other. `updateConversation` was already in the contract (1.4); nothing about it needed a separate client tag.

Contract 1.17 records the model a local turn ran on (issue 1228). `commitLocalTurn` takes `assistant_message.model_name` (at most 256 bytes): the agent's own model, or the chat model the person chose for that turn in the desktop app. The answer's metadata carries it as `model_name`, as a cloud turn's answer does; a commit without it (an older client) leaves the key out and digests as before. The server does not check it against the catalogue: the gateway already governed every model request of the turn.

Contract 1.18 records a local turn's context summary (issue 1368). `commitLocalTurn` takes `context_summary`: the latest summary the turn's model requests started from or made when the desktop compacted the thread, in the runtime's shared v1 record (a JSON object with `version` 1, at most 32 KiB compacted, no NUL escape; anything else is 400 `invalid_local_turn`). The answer's metadata carries it as `context_summary`, for the cloud executor that takes the thread over. A commit without it (an older client, or a turn that never compacted) leaves the key out and digests as before.

Contract 1.19 lets the chat send carry project skills (issue 1364). `payload.skills` on `sendChatMessage` takes up to five `{source: "project", id}` entries: skills of the path's project that the answering agent version does not carry, picked in the web chat's `~` menu as the desktop's `/` menu does. The server reads each skill's `base` version itself, under the caller's `models.applications.skills.details` and folder access, and never takes skill text from the request. A picked skill is applied to that turn only, counts with the version's `~name` skills toward five skills and 64 KiB of instructions, and is not added to the agent's `load_skill` catalogue. Refusals: 400 for a malformed or repeated pick, 403 `project_skills_forbidden`, 404 `project_skill_unknown`, 422 `project_skills_limit`, `project_skills_too_large` and `project_skill_name_conflict`. A regenerate of the answer does not re-apply the picked skills (its request carries none).

Contract 1.20 adds createMemory to the native client contract: the desktop's save_memory tool (#1233) writes through it. `commitLocalTurn`'s `local_work` takes `memories_saved` and `memories_deleted` (issue 1415): the ids of the memories the turn's save_memory and delete_memory calls created and removed, stored on the answer's `local_work` (at most 200 each, positive ids only, with `memories_saved_total` and `memories_deleted_total`) and counted in the commit's audit entry; a report without them digests as before.

Contract 1.21 lets a native client rewind a conversation and retry a fork safely (issue 1234). `forkConversation` takes `mode` (`fork`, the default, or `rewind`, which needs `message_id`), `branch_summary` (a rewind's only: the runtime's v1 context summary record, at most 32 KiB; absent, the server builds one from the text of the turns it did not copy) and `fork_id`, an idempotency key: a retry answers the same fork (201, its row now, with an empty `forked_messages`) and copies nothing, while one for another source, fork point or mode answers 409 `fork_id_conflict`. `ConversationForkedFrom` gains `mode`, `cut_message_uuid` (the copy's fork point) and, on getConversation of a rewind, `branch_summary`. A fork over 1000 message groups answers 413 `fork_too_large`, and one of a Local work thread the cloud executor owns 409 `thread_executor_is_cloud`; a refused fork creates nothing.

Contract 1.22 adds metered tool operations and the web policy keys (issue 1238). The desktop's `web` (`web_search`, `web_fetch`) and `host_intel` (`internet_host_search`, `internet_host_lookup`) toolkits run on a cloud worker and bill per unit through the gateway's budget engine. `UsageModelEntry` gains `operation` (`llm` or `tool`) and, on a tool row, `units` and `unit` (`request`, `credit` or `page`), with the vendor as `provider` and the operation as `model`. `AnalyticsUsageFigures`, `AnalyticsRunModel`, `AnalyticsRunUser` and `AnalyticsAutomatedActivity` gain `tool_calls` and `tool_cost` (billed, an exact decimal, absent when there was no tool call), and their `cost` is the model estimate plus `tool_cost`. The client policy's `local_work` (`LocalWorkPolicy`) gains `web` and `host_intel`: absent or false is off, and the server refuses a remote call of that toolkit from a local turn while it is off (403 `local_work_policy_refused`).

Contract 1.23 adds startLocalChildTurn and readLocalChildTurn (issue 1239): a nested agent of the agent a desktop runs locally runs as a cloud child turn, an ordinary cloud turn in a hidden child conversation (`source` `local_child`, `meta.parent_execution_id`) under the person's own grants. Only token callers with `models.chat.messages.create`, under a live local turn of theirs (`execution_id`), and only for an `application` tool of that turn's agent version (403 `child_agent_not_in_agent`). A pipeline is never a child (422 `child_agent_unsupported`; the desktop refuses a nested pipeline before it asks). The start is idempotent by `idempotency_key` (a retry answers the same child with `created: false`; another input under the key is 409 `idempotency_conflict`) and answers 202 with `child_execution_id`, `response_message_id` and `conversation_uuid`. readLocalChildTurn reports `running`, `completed` (the answer, at most 256 KiB, a tool-call summary and the child's model usage), `failed`, `interrupted` (the pause without tool arguments, answered with continueChatExecution on the child conversation), `authorization_required`, `output_limit` or `cancelled`. The child is stopped with cancelChatExecution on its `response_message_id`.

Contract 1.24 adds generateConversationName: a short title of a conversation from its first question and answer, made by the project's default model and billed to the caller. The route renames the conversation only while its name is still the `expected_name` the client gave it, so it never overwrites a person's own rename. It answers the name the conversation has then and `renamed`. It answers 502 when the model gives no title and 503 when no LLM gateway is configured.

Contract 1.25 completes the workspace store's Phase 2 and the take back up to turn k (issue 1187). publishWorkspaceSegment takes `kind` `PUSH`: an incremental segment on the live COMPACT, with 1 to 8 sha1 `prerequisites` that must each be a current ref value of the thread (409 `prerequisite_unknown`, also when the thread has no live COMPACT); a PUSH supersedes nothing, and the live chain is capped (409 `segment_chain_too_long`; a COMPACT resets it). getWorkspaceFetchPlan answers the newest live COMPACT and every later PUSH, oldest first, or only the PUSH segments after `since_seq` when it is past the COMPACT. releaseWorkspaceHandoff takes `turns_not_taken` (0 to 1000): more than zero keeps the remaining cloud turns until `cloud_copy_delete_after`. reclaimWorkspaceHandoff with `rest: true` then moves that released LOCAL thread to RECLAIMING with a new epoch (a retry answers the same row), 409 `handoff_erased` when the grace is over or the copy was erased, `stale_epoch` when nothing is left to take, `local_turn_in_progress` while a local turn is open; the release of a rest take back keeps the first grace; a rest take back not released within an hour returns to LOCAL with the rest still pending (a new epoch, so the late release is refused with `stale_epoch`), and one never released returns to LOCAL when the grace ends. getWorkspaceHandoff answers `rest_pending`, judged by the database clock. Readers always ask for the plan from `since_seq` 0; the PUSH-only answer past the COMPACT exists for no current client.

Contract 1.26 adds the Files changed view of a cloud thread (issue 1187, ADR-0034 Phase 2). getWorkspaceHandoffChanges answers, for the current handoff, the cloud turns on the live chain from the handoff snapshot to `refs/elitea/cloud`, oldest first, each with the files it changed (status `added`, `modified`, `deleted` or `renamed`, +/- line counts where the worker counted them, `binary`, `too_large`, `has_diff`), and the files every turn changed since the snapshot (`cumulative`). each turn carries its `number` on the chain. `complete` is false when a turn on the chain has no record; the walk still lists the turns below it, and when the tip has none, the turns and `cumulative` start at the newest record (`cumulative_commit` names the commit the cumulative set and its diffs belong to). getWorkspaceHandoffDiff answers one kept unified diff (at most 48 KiB) by `commit`, `scope` (`turn` or `cumulative`, the latter with `cumulative_commit`) and `path`, 404 `diff_not_found` otherwise. A path the exclusions or the path deny list match is never listed (it is counted in `hidden_files`) and its diff is never served, except, as at the send, a file the exclusions match that was explicitly included (`included_excluded`, when the policy allows includes); the path deny list wins over an include. Both reads are for any caller who may read the conversation, as getWorkspaceHandoff. The worker records the changes after each publish over the runtime plane (gRPC WorkspaceRecordChanges); Main reads no git pack.

Contract 1.27 adds steering during execution: a message sent while a cloud chat turn runs is a steering message. steerChatExecution queues it against the running answer (`Idempotency-Key` required; a retry answers the same message, another content under the key is 409 `idempotency_conflict`) and answers 202 with a `SteeringMessage`. The worker injects it at its next safe point, after the tool calls of a step and before the next model request, as a user message of the same turn; it is then `injected` and a normal user message of the conversation (`message_id`), placed directly after the turn's question. listChatExecutionSteering reads every message of the turn in every state; updateChatExecutionSteering edits a `pending` one and removeChatExecutionSteering removes it (409 `steering_not_pending` once it is injected). A pending message that no safe point reached before the turn ended reads `turn_ended`. handOffChatExecutionSteering (`POST .../steering/handoff`, `Idempotency-Key` required) takes the caller's `turn_ended` messages in one step and answers them (state `handed_off`); the client sends their texts, joined by a blank line, as the next message. A retry with the same key answers the same messages. When no client hands off within about 10 seconds of the turn's end, the steering hand-off routine of elitea-main (registry row `main.steering_handoff`, leased so one replica runs it) takes them the same way and starts the next turn itself: as the author, after it resolves the author's `models.chat.messages.create` permission again, with the previous turn's participant and its stored settings. Both take rows with one guarded update, so only one of them gets a message and the next turn starts once. A turn the server starts has no MCP tokens (they are never stored); an MCP server that needs one asks for authorization in the turn. When the author already sent a newer message in the conversation after the turn ended, the server carries the messages over to the author's newer turn (same `id`, the newer answer's `response_message_id`, `revision` + 1, `steer.queued` on the newer turn's stream): a running newer turn injects them at its next safe point, before its own steering; a newer turn that ended, or a pipeline turn, leaves them `turn_ended` on the newer answer, and its hand-off starts the next turn with them. Nothing is dropped. A turn that the user stopped, or that failed, is never continued by the server: its `turn_ended` messages wait, and the client offers to send them. The hand-off body names the `question_id` of the client's next send; when no message with that id exists about a minute later (the tab closed first), the server starts that turn itself with the same question id, so a late send reaches the same turn. Every SteeringMessage carries `queue_order` (ascending, with gaps), the order the worker injects them in; clients order by it. The list keeps the waiting messages and then the newest final ones (at most 64). The execution event stream carries `steer.queued`, `steer.injected` and `steer.dropped`. The permission is the send's and the caller must be a user participant of the conversation; a turn that is not running answers 409 `turn_not_running`, a pipeline turn 409 `steering_not_supported`, ten waiting messages 409 `steering_queue_full`, more than 30 a minute 429 `rate_limited`. The text is at most 16 KiB; the audit holds its SHA-256, never the text. A desktop local turn steers on the device and sends the messages its agent took, in order, as commitLocalTurn `steering_messages` (at most 10, part of the commit body and its idempotency); the commit stores them as user messages directly after the question with `meta.steering.origin` `local`. "Stop and send" stays cancelChatExecution followed by an ordinary send.

Contract 1.28 adds generateApplicationDraftStream and getAgentSchema (ADR-0037, conversational agent creation). generateApplicationDraftStream is the streamed twin of generateApplicationDraft: one gateway completion per call (gRPC over mTLS, billed to the caller like `predict_llm`), with `conversation_history` (at most 20 turns) and `current_draft` so a person can refine a draft over several turns. It answers 400 for an unusable body and 503 when no LLM gateway is configured, as plain JSON; otherwise it answers 200 `text/event-stream` at once with `draft.token` frames (model text, display only), then `draft.complete` (the full `ApplicationDraft`) or `draft.error` (`code`, `status` 422/500/502, `message`), and the stream ends. getAgentSchema answers the contract's `AgentDefinition` and `LocalAgentDefinition` components as JSON Schema with a `schema_version` (also the ETag); both draft routes validate their draft against that `AgentDefinition`, so they refuse the same drafts with the same `code`. Both need `models.applications.applications.create`. Nothing is saved: the client saves the reviewed draft with createApplication.

Contract 1.29 lets a cloud thread push a branch and open a pull request (a merge request on GitLab) through a credential its owner chooses (ADR-0034 decision 10, amended 2026-10-26). setWorkspaceHandoffPullRequestCredential (PUT) takes `credential`: a GitHub or GitLab configuration reference `{type, elitea_title, private}` (the project's or a shared configuration, or with `private` one of the caller's own), or `null` to clear it; the thread's owner only, cookie or token, while the thread has a cloud copy (409 `handoff_not_in_cloud`, `handoff_erased`); a choice only while the policy allows pull requests (403 `pull_requests_disabled`); 422 `pull_request_credential_invalid` for a reference that does not resolve to a configuration of that type for the caller; 503 `handoff_unavailable` where the deployment cannot store one. It answers `pull_request_credential`. getWorkspaceHandoff answers `pull_request_credential` (the reference, never a secret); getWorkspaceHandoffPolicy answers `pull_requests` (the platform cloud_executor.pull_requests narrowed by the project), `pull_request_approval` (each pull request is an approve or reject card first; a project can require it, never waive it) and `pull_request_credentials` (the deployment can store a credential). Main expands the reference as the owner only for a running cloud turn of the thread, over the claim-bound runtime plane (gRPC WorkspaceForgeCredential); the token never reaches the sandbox, the worker sends it only to the configuration's own host over HTTPS, and refuses a configuration whose host or repository is not the folder's upstream remote's.

Contract 1.36 adds the computer use policy keys (ADR-0047 decision 3, issue 1582). The client policy's `local_work` (`LocalWorkPolicy`) gains `computer_use` (absent or false is off, the default), `computer_use_apps_allow` (bundle ids or `prefix.*` families; empty or absent is no ceiling) and `computer_use_apps_deny` (added to the platform deny list the desktop always applies). The desktop enforces all three; the server only stores and delivers them.

Contract 1.37 adds `browser_submits` to the unattended grant of a chat request, a schedule and a webhook (ADR-0049 decision 7, issue 1596): at most 32 lowercase DNS host names on which the cloud browser of an unattended run may submit a form or upload a file without asking. A consequential or payment control always asks. A bad host refuses the grant with 422 `unattended_grant_refused` (`field` `browser_submits`). The usage ledger's tool row `unit` gains `second` (cloud browser engine time). The run cap override refuses the cloud browser caps (`max_browser_seconds`, `browser_monthly_quota`) with 422 `cap_not_overridable`.

Contract 1.38 types the participants and authors of a chat (ADR-0050 decision 7, issue 1605). A `ConversationParticipant` gains `kind` (`human`, `agent`, `ephemeral_agent` or `system`; absent for an attachment such as a toolkit) and `persona` (`display_name`, `pronouns`, `role`, later `avatar_pack`), the soul of the agent version the conversation runs, refreshed on every turn. A `ConversationMessage` (and the details route's message groups) gains `author_kind`, `addressed_to` (participant ids; empty is everyone), `visibility` (`all`, or `side` for agent-to-agent talk) and `cause` (`human_message`, `agent_mention`, `heartbeat`, `delegation`, `system`; absent when unknown). `sent_to_id` is deprecated and kept for one release. On the execution event stream every node event of a chat run carries `participant_id` and `addressed_to`, the same values the persisted answer carries, and a new `agent_state` frame `{participant_id, addressed_to, state}` follows each frame that moves the participant to a new state (`thinking`, `speaking`, `working`, `waiting`, `success`, `error`, `waking`; `idle` before the first frame). A stream resumed with a Last-Event-ID starts with one `agent_state` without an SSE id, the participant's state at the cursor. A fan-out wake answers as the participant of the run it wakes. Main adds both on the way out; the stored frames and their digests do not change. A client ignores a frame type it does not know.

Contract 1.66 adds `activity` to the `agent_state` frame (ADR-0061 decision 4a, issue 3068), `AgentStateActivity`: with `working` on `agent_tool_start`, `tool` (the call's `tool_name` only, every character outside `[A-Za-z0-9_.:-]` replaced by `_`, cut to 64) and `tool_kind` (its category in `tool-categories-v1.json`, only when listed); with `waiting`, `waiting_on: person` on a HITL interrupt, a confirmation, `agent_tool_paused` or `mcp_authorization_required`, and `waiting_on: agent` on a sub-agent's other frames (which moved the caller to `working` before 1.66). `peer_participant_id` and `handoff_to` are declared for the desktop host's local frames and later producers; Main does not derive them yet. A change of the state or of the activity writes a frame; the frame carries `activity` only when there is one, never tool arguments, and still has no SSE id. The cloud rows of `libs/proto/contracts/agent-state-activity-v1.json` are the table; `internal/api/v2/executions/participant_activity_test.go` reads them. The `activity` key is additive: a client before 1.66 ignores it. The sub-agent row is a **behaviour change**, not an addition: a client before 1.66 sees a delegating agent `waiting` where it saw `working`, and one that keeps `waiting` when a run ends without a terminal frame (the person-pause rule of client-core before 1.66) keeps that avatar on its waiting halo until the next frame; 1.66 client-core settles a wait on an agent (`settleAvatarStates`).

Contract 1.39 adds the browser pane policy keys (ADR-0048 decision 8, issue 1590). The client policy's `local_work` (`LocalWorkPolicy`) gains `browser` and `browser_agent` (default true: the desktop browser pane exists, and the agent may drive it), `browser_allow_domains` and `browser_deny_domains` (at most 200 entries each, `example.com` or `*.example.com`; a non-empty allow list is a ceiling, a deny wins; a stored allow list whose every entry is invalid is sent as `["no-host.elitea.invalid"]`), `browser_http` and `browser_private_network` (default false). The admin native client policy schema validates the two lists. The desktop local turn's `unattended` grant (`LocalTurnUnattendedRequest`) gains `browser_submits`, the same host list as contract 1.37's cloud part: the hosts on which a browser pane submit or upload is answered by the grant. A `hitl_exchanges` entry (`LocalTurnHITLExchange`) gains `host`: on a `browser_submit` exchange, the page host the answer was for. The commit ledgers a grant answer of kind `browser_submit` only when the stored grant's `browser_submits` names that host.
Contract 1.40 adds the cloud browser view (ADR-0049 decision 6, issue 1597). `viewBrowserSession` (`GET /api/v2/browser_sessions/{session_id}/view`) is a WebSocket upgrade, authenticated by the session cookie or a native bearer token; a browser page must send an `Origin` of the deployment's public origin (the desktop app's `tauri://localhost` and `http(s)://tauri.localhost` are admitted too). The run's owner, or a principal who may read the run's conversation, may watch. The owner, or such a viewer who also holds `models.chat.messages.create` in the project, may drive. A lingering session (the run ended) opens watch-only. Down: `hello` (`can_control`, `lingering`), `frame` headers each followed by ONE binary JPEG message, `notice`, `refused` for an up message that was not relayed, and `end`. Up: `ack` after each frame shown, then for a driving viewer `pointer`, `wheel`, `key`, `take_over` and `hand_back` (with an optional note for the agent). Every refusal is an HTTP status before the upgrade, and `hello` follows the supervisor's admission: a session the caller may not watch is 404 (not told apart from an absent one), an ended session or one past its wall time and linger 410, too many open views or a supervisor at capacity 429, an unreachable or refusing supervisor 502, and a session or access check that could not be answered 503. A plain GET without the upgrade headers gets the same refusals and, for a view that would be admitted, 426, without taking a view slot or reaching the supervisor: a browser, which cannot read a refused upgrade's status, asks it this way. Access is checked again every 30 seconds: a viewer who may no longer watch is closed with 4403 `access_revoked`; one who may no longer drive gets a `control_revoked` notice and stays watch-only.

Contract 1.41 adds desktop computer use step records and the screenshot upload opt-in (ADR-0047 decision 9, issue 1585). A project setting, configuration type `computer_use` in section `project_settings` (written under `models.project_settings.edit`), holds `upload_screenshots` (default false). `startLocalTurn` answers it as `computer_use` (`LocalTurnComputerUse`); an unreadable setting answers false, and a client reads an absent object as false. With it false the screenshots a turn's computer tools take stay on the device. With it true the desktop host uploads each one with `uploadLocalTurnScreenshot`: a PNG or JPEG named `computer-screenshot-<id>.png|.jpg`, base64, with its `sha256:` digest, stored as an attachment of the turn's conversation and answered as `filepath`; only the starting credential's uncommitted, unexpired turn takes one (404, 409, 410), one turn takes at most 64 screenshots (429 `computer_screenshot_limit`) and 64 MiB of them (413 `computer_screenshot_limit`), the stored name carries the turn's execution id, and without the opt-in the answer is 403 `computer_screenshot_upload_off`. A `commitLocalTurn` tool step of a computer call may carry `computer_step`, its step record: `v`, `tool`, `outcome`, `bundle_id`, `window_title`, `action`, `ref`, `text` as `{chars, digest}` (`digest`: a keyed digest (`hmac-sha256:`, under a random key the desktop draws for each turn and never stores or sends, so it compares texts within one turn and cannot be brute-forced back into a short PIN or password)) and `screenshot` as `{taken, mime, bytes, width, height, zoom, digest, uploaded, artifact}`. The commit stores it as an ADR-0042 run step record of the turn (kind `tool_call`) and drops any other key, so no typed text reaches the record; a record that is not an object, or too large, is dropped with a warning and the turn is still committed; the computer call's `tool_inputs` carry `text_chars`/`text_digest` (or `value_chars`/`value_digest`) instead of the text.

Contract 1.42 adds desktop browser pane step records (ADR-0048 decision 9, issue 1591). A `commitLocalTurn` tool step of a browser pane call may carry `browser_step`, its step record: `v`, `tool`, `outcome` (`ok`, or the browser error code such as `user_active`, `user_in_control` or `declined`), `host`, `path` (the URL path without query or fragment), `ref`, `role`, `name`, `text` as `{chars, digest}` (the keyed digest of 1.41) and `screenshot` as `{taken, mime, bytes, width, height}`. The commit stores it as an ADR-0042 run step record of the turn (kind `tool_call`, toolkit `browser`) and drops any other key, so neither typed text nor a URL query reaches the record; a step that carries both records keeps `computer_step`. A `browser_type` call's `tool_inputs` carry `text_chars`/`text_digest` instead of the text. No operation is added.

Contract 1.43 adds an agent's own memory (ADR-0050 decision 1b, issue 1607). A version's `meta` may carry `memory` (`AgentMemorySettings`): `enabled`, `write` (`auto_attended`, the default, `auto`, `review` or `off`) and `recall` (`max_entries` 1–50, default 12; `max_tokens` 100–8000, default 1500); an unknown key or a value out of range is 422 `memory_block_invalid`. A new agent's first version gets `{enabled: true, write: auto_attended}`; a version without the block has memory off, so existing agents keep their behaviour. A client reads an absent block as off. The Memory routes (`listAgentMemory`, `getAgentMemoryEntry`, `updateAgentMemoryEntry`, `deleteAgentMemoryEntry`, `clearAgentMemory`, `setAgentMemoryOptOut`) are web routes, not in the native contract; they are described in the spec.

Contract 1.46 brings an agent's avatar pack to native clients (ADR-0050 decision 6, issues 1619 and 1835). `getAgentMedia` (`GET /api/v2/agent_media/{project_id}/{sha256}.{ext}`) is tagged `client`. It is root-mounted and public like `/icons`, so the X-Client-Version gate never judges it and it never answers 426. A participant's `persona.avatar_pack`, the "later avatar_pack" of contract 1.38, carries the pack of the version the agent runs: an `AgentAvatarPackV1` object, read live on every participants read, absent when there is none. The 1.38 lock declared it a string. That declaration stays, because a type change breaks the major. A client reads the value as unknown JSON, validates it (`avatarPackOf`, `@elitea/client-core/conversation`), and ignores anything that is not a pack. A server before 1.46 sends the same object from #1619 on; a native client reads it only from a server that says 1.46.

Contract 1.47 lets a desktop Local work thread hold several agents, local and cloud, under the floor (ADR-0050 decision 7f, issue 1806). `startLocalTurn` takes `addressed_to`, the agent participants a message names in order, and `floor_turn`, a later agent's turn of a message Main routed. `LocalTurnStarted` answers `floor`, the routed order, and `executor` (`local` or `cloud`, from the participant mapping's `entity_settings.executor`). A later turn is admitted only for the agent at that position of a message Main routed and only while no newer message has started (`409 floor_turn_refused`, `floor_turn_superseded`). Every field is additive: a client before 1.47 never sends them, and a thread with one agent behaves as before. Mobile runs no local turns.

Contract 1.48 adds the cloud sub-agent lane (ADR-0050 decision 4, issue 1823). A temporary sub-agent a cloud run starts with `spawn_agent` streams as `agent_subagent` frames (`ClientFrameAgentSubAgent`) on the answer's own `execution.node_event` stream: `response_metadata.subagent_v1` is one step, `kind` `started` (with `parent_call_id`, `ordinal`, `label`, `display_name`, `avatar`), `resumed`, `tool_start`, `tool_end`, `text` or `finished` (`status`, `steps`, tokens, `result`, `error`). A client folds them into one lane per `agent_id` under the `spawn_agent` row whose call id is the lane's `parent_call_id`. The answer keeps the folded lanes as `metadata.subagents_v1` (`SubAgentLane`, items `SubAgentLaneItem`), so a reload shows them. Arguments and results are short summaries with secrets masked, and every text is untrusted plain text. Everything is additive: a client before 1.48 ignores the frame and the property, and a server before 1.48 sends neither.

Contract 1.49 types the participant's avatar pack (issue 1881). `ConversationParticipantPersona.avatar_pack_v1` is an `AgentAvatarPackV1` object: the pack of the version the agent runs, read live on every participants read, served only for a participant of the conversation's own project bound to a version of its own agent, and absent when there is none. `persona.avatar_pack` stays the string contract 1.38 reserved and is deprecated: servers 1.46 to 1.48 sent the object there, against its declared type, so a strict codegen client could reject the whole participant. From 1.49 the server never sends it. A 1.46 to 1.48 client therefore stops seeing the pack and falls back to `entity_settings.icon_meta`, which Save keeps equal to the pack's still, so only the state motion is lost. A 1.49 client reads `avatar_pack_v1`, and may read the old key from a 1.46 to 1.48 server.

Contract 1.50 nests a depth-2 sub-agent lane under its depth-1 parent (ADR-0050 decision 4, issue 1872). At `subagents.max_depth` 2 a `started` step may carry `depth` (1 or 2; absent reads as 1) and, at depth 2, `parent_agent_id`, the `agent_id` of the sub-agent that started it. A client folds a depth-2 lane into the named parent's own `children` (a `SubAgentLane[]`) instead of the top level; `metadata.subagents_v1` is always the run's depth-1 children, each carrying its own settled `children`. A lane never carries more than one level of `children` (sub-agent depth is at most 2). Everything is additive: a client before 1.50 reads `depth` and `parent_agent_id` as absent fields it ignores and never sees `children`, so a depth-2 lane it cannot nest would have shown at the top level before this contract — the storage change (issue 1923, `chat_message_subagent_lanes`) that made nesting practical to compute on read landed first and changed no wire shape by itself.

Contract 1.121 lets the model find and load project skills on agent and model chats (ADR-0050 amendment 3, issue 3642). `ConversationSkillList` adds the required `model_skills`, the conversation's "Let the model use project skills" (on unless the conversation turned it off), and the new `client` operation `updateConversationSkillSettings` (`PUT /elitea_core/conversation_skill_settings/prompt_lib/{project_id}/{conversation_id}`, body and answer `ConversationSkillSettings`) sets it under `models.chat.conversation.update` and the message-write rule; every change is audited with the new value. `VersionMeta.use_project_skills` is the agent version's "Use project skills": true on a new agent's first draft, absent (off) on every earlier version and on a new version made from one, only a boolean, and a change on a version save is audited. `ConversationMessage.metadata.invoked_skills` is typed (`MessageInvokedSkill`) and adds `loaded_by_model` and `skill_version_id` for a skill the model loaded from the catalogue. A client before 1.121 ignores the new keys; a server before 1.121 sends neither and has no settings route (404). Additive.

Contract 1.120 adds the console action `security_export_manage` to `AdminConsoleDocument.actions` (ADR-0058 E5.10, issue 2412): it is held with `security.export.manage`, which no console item carries, and the admin console shows the Security signals Export tab (the sink read, Send test event and the dead-letter re-drive) by it. Presentation only: the sink routes keep their own gate. Not tagged `client`. Additive.

Contract 1.119 adds `acknowledged_breaks` to the chain verify routes (ADR-0058 E4.15b, issue 2665). `verifyAuditChain` (`AuditChainVerification`) and `verifyRunSteps` (`RunStepsVerification`) list the breaks the walk found acknowledged by a re-anchor whose signed chain link verifies with the checkpoint public keys, as `ChainAcknowledgedBreak` items (`break_sequence`, `acknowledged_at_sequence`, `link_id`, `key_id`), in walk order. Such a break is not a failure: `ok` is true when the rest of the chain holds, and the rows from the break to the acknowledged position are not verified or counted. Optional and absent when there is none, so older clients are unaffected. Neither operation is tagged `client`. Additive.

Contract 1.118 adds project export sinks (ADR-0058 E4.13a, issue 2400): `listProjectAuditExportSinks`, `createProjectAuditExportSink`, `getProjectAuditExportSink`, `updateProjectAuditExportSink`, `deleteProjectAuditExportSink`, `testProjectAuditExportSink` and `getProjectAuditExportSettings` under `/projects/{projectID}/audit_export/`, gated by `configuration.project_settings.edit`, with the `ProjectAuditExportSink*` and `ProjectAuditExportSettings` schemas. The admin `AuditExportSink.origin` enum adds `project`, the delivery state adds `project_sinks_disabled`, and `AuditExportSinkError` names the project sink codes. Tagged `settings`, not `client`. Additive.

Contract 1.117 lists the `security-signals` item of the Security area in the `getAdminConsoleDocument` examples of the Global administrator, the Platform administrator and the Security auditor (ADR-0058 E5.3, issue 2405): the Security signals console item shipped with its Overview tab, so the capability document now opens it for a holder of `security.signals.view` (the Overview's reads accept no other name). No schema change; not tagged `client`. Additive.

Contract 1.115 adds following an evidence reference (ADR-0058 E7.1b, issue 2682). `resolveProjectEvidenceReference` (`POST /elitea_core/evidence_references/prompt_lib/{project_id}/resolve`, `runs.evidence.read` in the project) and `resolveCentralEvidenceReference` (`POST /admin/evidence_references/administration/resolve`, `runs.evidence.read` in the administration mode, and the caller may view the signal) take an `EvidenceReferenceResolveRequest` (`reference`, the `signal.evidence.ref` of an exported signal, and `reason_code`, an `AccessReasonCode`: optional on the project route, required on the central one) and answer an `EvidenceReferenceContent`: the referenced side of the referenced step as `RunStepContent`, plus `signal_event_id`. The run, the step and the side come only from the verified reference, and the signal it names must still carry them. Every refused reference answers the same 404. A read is audited before it is answered and refused (503) when it cannot be; a central read also writes the security audit event `ai.elitea.security.v1.evidence.read` and raises `access.evidence_read`. Neither is tagged `client`. Additive.

Contract 1.106 adds `has_swarm` to the `listApplications` row (issue 3425): true when the agent's default version has Swarm Mode on (`meta.internal_tools` lists `swarm`). Such an agent cannot be attached as a tool of another agent or pipeline: `updateApplicationRelation` refuses the attach of a child version with Swarm Mode on with 400 `agent.swarm_tool_refused`, and the web + Agent menu shows the row disabled with the reason. Read-only and optional (absent reads as false). Additive. (1.103 to 1.105 belong to other open work.)

Contract 1.102 documents two optional fields of `ErrorResponse` (ADR-0058 E8.20, issue 2692): `support_ref`, the request's support reference (`sr-` and 16 hex characters, the value of the `X-Elitea-Support-Ref` header), and `trace_id`, the trace id of the server's request span (32 lower-case hex characters). The shared error writer answers `trace_id` beside `support_ref` only when the request was traced; with no valid trace context the body is unchanged. The span id is never answered, and a caller's `traceparent` is reflected only when the caller was signed in and its trace was continued. Additive.

Contract 1.101 pages the Audit Trail span list by keyset and caps its count (ADR-0058 E11.6b, issue 2714). `listAuditSpans` accepts `cursor` (the previous page's `next_cursor`) and `include_total` (default true). Sorted by `timestamp`, a page that more rows follow carries `next_cursor` (the last page has none), and a request with `cursor` reads the rows after that page's last row in (`timestamp`, `id`) order, so rows written between two requests neither repeat nor shift the pages; `offset` is ignored with a cursor. Any other sort keeps `offset` paging, and a cursor sent with another sort, the other `sort_order` or a value the list did not give out answers 400 `audit.cursor_invalid`. `total` counts at most 10 000 rows (`total_capped` true when more match) and is absent with `include_total=false`, so it is no longer required in `AuditSpanPage`. An admin operation, not tagged `client`: the client subset and the lock's operations do not change.

Contract 1.100 adds security signal triage (ADR-0058 E5.5a, issue 2407). `reviewSecuritySignal` (`PUT /admin/security_signals/{signal_id}/review`, body `SecuritySignalReviewRequest`: `state` `acknowledged`, `resolved` or `false_positive`, a `reason_code` from a fixed list and an optional `note` of at most 500 characters) appends a review; the newest review is the signal's state. `actOnSecuritySignal` (`POST /admin/security_signals/{signal_id}/actions/{action}`, `action` `suspend_agent`, `open_user` or `false_positive`, optional body `SecuritySignalActionRequest`) runs a response and records it as a review; `suspend_agent` also needs `safety.suspend`, and 409 answers a signal with no agent or person to act on, or an agent already suspended. Both answer a `SecuritySignalReview` (it names no reviewer), are gated on `security.signals.review` in the administration mode and are flagged for review under a break-glass elevation. The signal list and detail gain `triage_state` (`new`, `acknowledged`, `resolved` or `false_positive`), and the list's `triage_state` filter, reserved until now, applies (also `open`: new or acknowledged). Neither operation is tagged `client`. Additive.

Contract 1.99 adds the security signal aggregates and the notice reference lookup (ADR-0058 E5.2b, issue 2668). `getSecuritySignalAggregates` (`GET /admin/security_signals/aggregates`, `security.signals.view` in the administration mode, every partition or the `project_id` filter) and `getProjectSecuritySignalAggregates` (`GET /elitea_core/security_signals/prompt_lib/{project_id}/aggregates`, `security.signals.project.view`, that project only) return a `SecuritySignalAggregates`: `series` (one point per bucket, category and severity; `bucket` is `15m`, `1h`, `6h` or `1d`, any other value reads as `1h`), `top_projects`, `top_agents`, `top_sources` (at most 10 each) and `open_high_severity`, over `since`..`until` (default the 24 hours before `until` or now, at most 90 days, else 400). `resolveSecuritySignalReference` (`GET /admin/security_signals/references/{reference}`) and `resolveProjectSecuritySignalReference` (`GET /elitea_core/security_signals/prompt_lib/{project_id}/references/{reference}`) resolve a blocked notice reference (32 hexadecimal characters; a uuid-form signal id is refused with 400 before any lookup) to a `SecuritySignalReferenceResolution`: `resolved_to` `signal`, `window_summary` (the summary of the coalescing window that folded the refusal) or `open_window`, with the `signal` detail and the `window`. A reference of another project, an unknown and an expired reference answer the same 404. None of the four is tagged `client`. Additive.

Contract 1.98 adds the image host list to `PlatformSettings` (ADR-0058 E3.13, issue 2658): `markdown_image_mode` (`allowlist` or `open`; a deployment that never saved the setting is `open`, a fresh install starts in `allowlist`, an unreadable setting answers `allowlist`) and `markdown_image_hosts`, the effective list (the administrator's hosts, then the object store's public hosts, in `allowlist` mode; empty in `open`). An entry is an exact host, a host and port, or `*.domain`, which matches names under the domain, never the domain itself and never an IP address. The deployment's own origin is always allowed and never listed. A client treats an unknown mode as `allowlist`. `getPlatformSettings` is not tagged `client`, so the lock's operations do not change. Additive. (1.97 belongs to other open work.)

Contract 1.91 adds two optional response fields to admin reads (ADR-0058 E11.1c, issue 2710, and E11.6a, issue 2486): `erased` on `AuditChainVerification` (`verifyAuditChain`), the rows whose hashed email was erased with the person's account through the recorded chain exception of shared 0345, whose link is checked and whose content cannot be, not counted in `checked`; and `date_from` / `date_to` on `AuditSpanPage`, `AuditTracePage` and `ProjectUserActivity` (`listAuditSpans`, `listAuditTraces`, `listProjectUserActivity`), the window the read applied. Those three reads now default to the last 30 days when the request names neither date; a given date is taken as it is. All admin operations, not tagged `client`: the client subset and the lock's operations do not change. Additive. (1.89 and 1.90 are held by other open work.)

Contract 1.88 adds `exfil_url` to the run view's verdict `detector_type` enum (ADR-0058 E3.11a, issue 2383): the gateway's output detector for URLs that carry data to a host outside a list. A client that parses verdicts must accept the new value. Additive.

Contract 1.87 adds the security signal read API (ADR-0058 E5.2a, issue 2404): `listSecuritySignals` (`GET /admin/security_signals`) and `getSecuritySignal` (`GET /admin/security_signals/{signal_id}`), gated on `security.signals.view` in the administration mode, read every project and the platform partition; `listProjectSecuritySignals` (`GET /elitea_core/security_signals/prompt_lib/{project_id}`) and `getProjectSecuritySignal` (`.../{signal_id}`), gated on `security.signals.project.view` in the project, read that project's partition only, and a signal of another project or of the platform partition answers 404. The lists are newest first with cursor paging (`limit` 1 to 200, default 50; `next_cursor`) and the filters `since`, `until`, `category`, `type`, `severity` (repeated or comma separated), `min_confidence`, `agent_id`, `actor_role` and, central only, `project_id` (0 is the platform partition); `triage_state` is accepted and ignored until E5.5a. `signal_id` is the signal's `event_id`. A `SecuritySignalDetail` carries the stored `signal` object of the envelope, the actor with its `role` (`subject` or `affected`), the correlation ids of the evidence link and `contributing_signal_ids` of a derived signal. A person is a subject surrogate, never a user id. The two detail operations are tagged `client` (the mobile signal screen, E5.16): the lock gains them. Additive.

Contract 1.85 adds `getUserActivitySummary` on `/elitea_core/user_activity_summary/administration` (ADR-0058 E10.4b, issue 2707): for one `user_id` and a window of at most 90 days, one entry per UTC day with a completed model call, carrying `model_calls` and `runs_with_model_calls` (the distinct runs those calls were made for; a run that made no model call is not counted), read from the gateway request log across projects, with the calls of runs no person started left out. Schemas `UserActivitySummary` and `UserActivityDay`. A user id with no account answers 404 `audit.activity_user_not_found`; a missing or bad user answers 400 `audit.activity_user_invalid`, a missing, reversed or wider window 400 `audit.activity_window_invalid`. A database without the request log answers 501 `audit.activity_source_absent`. Gated on `models.admin.audit_trail.view`. It is an admin operation, not tagged `client`, so the client subset and the lock's operations do not change.

Contract 1.83 adds the client error report route and the desktop assembler key (ADR-0058 §12 E9.1b, issue 2697; ADR-0058 §3 E9.10a, issue 2556). `reportClientError`, `POST /telemetry/client`, takes one `ClientErrorReport` (`error_class`, `message`, `app_version`, `platform` required; `stack`, `os_version`, `route`, `support_reference`, `level`, up to 20 `breadcrumbs`) and answers 202 `ClientErrorReportAccepted` (`accepted`, `dropped_fields`). The caller's kind comes from its credential (a browser session is web, a native device session its platform's kind); a personal access token or a kind whose policy is `forbidden` is 403 `telemetry_forbidden`, a `level` above the policy's level 403 `telemetry_level_not_allowed`, a body over 16 KiB 413, too many reports 429 with `Retry-After`. The server scrubs every free-text field again and drops (and counts) a field over its bound, a page route that is not template-shaped, a request breadcrumb's route that is not one of Main's route templates and a breadcrumb type outside the allowlist; the report is kept. `registerNativeAssemblerKey` and `getNativeAssemblerKey`, `PUT`/`GET /auth/native/devices/{device_id}/assembler_key`, register (or replace at once) and read back by id (`NativeAssemblerKey`: `key_id`, `registered_at`, `replaced` on PUT) the Ed25519 public key of the calling desktop device, with a proof of possession; only the device's own native session may call them (403 `assembler_key_native_session_required`, 403 `assembler_key_desktop_only`, 404 for any other device), and revoking the device deletes the key. Additive: no client calls either route yet (the reporters are E9.3 to E9.5, the desktop key E9.10b).

Contract 1.80 adds the Audit Trail export (ADR-0058 E5.17, issue 2419): `exportAuditTrail`, `GET /elitea_core/audit_export/administration`, the filtered rows of `listAuditSpans` as a CSV or a JSON array of `AuditSpan`, at most 100 000 rows, with `X-Audit-Export-Rows`, `X-Audit-Export-Total` and `X-Audit-Export-Truncated`. Every export writes its own Audit Trail row (`audit.export`) first and answers 503 when it cannot. Additive and admin-only: no `client`-tagged operation changes.

Contract 1.79 adds the client telemetry policy (ADR-0058 §12, E9.1a, issue 2458) and the desktop outcome kinds (ADR-0058 E9.8a, issue 2465). `ClientTelemetry` is one client kind's `{policy, level}`: `policy` one of `forbidden`, `default_off`, `default_on`, `required`; `level` one of `errors`, `errors_and_performance` (no performance payload is defined yet). The native token response's `client_policy.client_telemetry` is the entry for the kind of the device's own platform (macos, windows, linux: desktop; ios, android: mobile; absent for `other`), taken from the platform recorded on the device session at sign-in (what the device declared then, not a per-request value); `PlatformSettings.client_telemetry` is the caller's kind's entry (web for a browser, `forbidden` for a native session of platform `other` or while the setting cannot be read); the anonymous, cached discovery document's `client_policy.client_telemetry` (`ClientPublicTelemetry`) carries the `desktop` and `mobile` entries only, two enums each and nothing else, because it cannot know the caller. `LocalTurnCommitRequest.signal_contract` (integer, `1`; absent is a desktop from before and commits as before) says the step records carry `outcome_kind`, a closed enumeration on `computer_step` and `browser_step` and on the new `local_step` of a refused local tool call (`{v, tool, outcome_kind}`): `ok`, `declined`, `refused_secure_field`, `refused_policy`, `refused_scheme`, `refused_egress`, `rejected`, `failed`. Main keeps a valid kind in the stored step record, and drops and counts an unknown one without refusing the commit. Additive.

Contract 1.77 adds `tz` to `getAuditSpanHeatmap` and `getAuditTraceHeatmap` (ADR-0058 E10.7, issue 2479): the viewer's IANA time zone. When the bucket is one day (a window over 30 days) each bucket is a local day in that zone and its `x` is the local midnight, so the page's day labels and the counts agree; shorter buckets stay on the UTC grid. A name that is not an IANA zone answers 400. Optional and additive: without it day buckets start at UTC midnight as before. Admin operations, not tagged `client`: the client subset and the lock's operations do not change.

Contract 1.75 adds platform notifications (ADR-0058 E11.5a, issue 2485). A notification may name no project: a personal access token about to expire, a security signal for a central auditor. `Notification.project_id` stays a required integer and is `0` for such a row (no project has id 0); the new `scope` (`platform` or `project`) says which, on every list, delta, single read, mark-seen and `notifications_notify` frame. A client reads `scope` leniently: an unknown value, or none (a server before 1.75), falls back to `project_id` (`0` is platform). The routes stay per project: a platform row is listed and marked seen through any project the caller works in, because the store is scoped to the user and the path project is only authorization context. Additive: a client before 1.75 reads a platform row as project 0.

Contract 1.74 puts the Audit Trail reads in the spec (ADR-0058 E10.5a, issue 2477): `listAuditSpans`, `listAuditTraces`, `getAuditSpanHeatmap`, `getAuditTraceHeatmap` and `listProjectUserActivity`, on `/elitea_core/{audit,audit_traces,audit_heatmap,audit_trace_heatmap,project_user_activity}/administration`, with the schemas `AuditSpan`, `AuditTrace`, `AuditHeatmap` and `ProjectUserActivity` and examples shaped like the rows the writers store (a session relay row, a legal hold, a row stored without a trace id before shared 0301, a deleted person with a `user_id` and a null `user_email`). The routes and their answers are unchanged; they are admin operations, not tagged `client`, so the client subset and the lock's operations do not change. Native clients use none of them.

Contract 1.72 adds the blocked notice (ADR-0058 decision 10, issue 2421). `BlockedNotice` is one typed notice for a refusal a person was shown: `kind` (`guardrail`, `tool_denied`, `approval_rejected`, `rate_limited`, `budget_exceeded`, `suspended`, `cap_reached`, `egress_refused`, `access_denied`; a client treats an unknown kind as no notice), `stage` (`input` or `output`, for `guardrail` only), `policy` (the control's display name, at most 120 characters, only when the tenant allows it), `reference` (a support reference of 32 lower-case hex characters, random and never the event id), `retry_after` (seconds, for a throttle) and `reported`. It never names the detector, a finding label or a score. It may travel as `response_metadata.blocked_notice` on the failure frames `error`, `llm_error` and `agent_exception` (catalogued as `ClientFrameTurnFailure`), as `blocked_notice` on an `agent_tool_error` call entry, and as `blocked_notices` (at most 16) on `RunGuardrailNotices`. `components/examples/BlockedNotice*` holds one example per kind and guardrail stage; `libs/ts/client-core/src/stream/blockedNotice.ts` parses and words it, and its test reads those examples. Additive: every member is optional, and a client before 1.72 behaves as before. Main sends no notice yet (E6.1b, E6.9).

Contract 1.70 records project instructions (issue 3130). `commitLocalTurn`'s `local_work` gains `project_instructions` (`applied` and the `files` found: AGENTS.md, SOUL.md), present when the turn's folder held project instruction files; `applied` is false when the person turned the desktop thread's "Respect AGENTS.md" off. It is stored bounded (at most 20 files, each cut to 400 bytes) on the answer's `local_work.project_instructions`, and web and mobile show it read-only. Absent, nothing is stored and the commit digest is unchanged.

Contract 1.69 adds Full auto (ADR-0061 amendment of 2026-11-26, issue 3079). The client policy's `local_work.full_auto` (key `local_work_full_auto`, default true) lets a person run a desktop thread in Full auto, which answers every approval question Bypass answers and also the trusted folder's "read untrusted, then act" gate, except a built-in hard-deny list; false hides the mode and the desktop refuses a turn in it. `commitLocalTurn`'s `local_work` gains `full_auto` (`answered` and up to 50 `asks` of `command`, `reason`, `tainted` and `held`), stored bounded on the answer's `local_work.full_auto`; its presence is the viewers' "Full auto" marker. Absent, nothing is stored and the commit digest is unchanged.

Contract 1.68 adds local hand-offs and consults (ADR-0061 decisions 3c and 3e, issues 3063 and 3065). `handLocalFloor` (`POST /elitea_core/local_turn_hand_floor/prompt_lib/{project_id}/{execution_id}`) is the desktop's `hand_floor` tool, bound to a live local turn of the caller: the body is the worker's (`participant_ids`, `message`) plus optional `consults` pairs, and the answer the worker's `elitea.runtime.hand-floor.v1` result with a `hand_id` per queued agent; Main decides with the cloud's guards, and a cloud agent's turn cannot hand off (409 `floor_turn_refused`). A committed or expired turn answers 409 `local_turn_not_live`. `startLocalTurn`'s `floor_turn` takes `hand_id` instead of `position`, and the start of a handed turn answers `hand_off` (its framed `user_input`, the hand-off message and the thread's agents). `skipLocalFloorHands` (`POST /elitea_core/local_turn_hand_floor_skip/prompt_lib/{project_id}/{question_id}`) skips queued hand-offs with `stopped_by_person` or `skipped_by_person`. `LocalTurnFloorAgent` gains `application_id`, and `commitLocalTurn` gains `consults` (the thread members a turn consulted, stored as side messages with cause `delegation`, a consult of no local agent of the thread left out; part of the commit digest only when present). Additive: `floor_turn.position` is no longer required only because `hand_id` replaces it on a handed turn.

Contract 1.67 adds trusted folders (ADR-0061 decisions 5b and 5i, issues 3059 and 3060). The client policy's `local_work` (`LocalWorkPolicy`) gains `folder_trust` (admin key `local_work_folder_trust`, default true): a person may trust a desktop folder so its commands run outside the OS sandbox, effective only while `max_sandbox_mode` is `full-access` and `network` and `shell` are on; the desktop suspends every trusted folder when the policy stops allowing it. The local turn commit's `local_work` (`LocalTurnWorkReport`) gains `host_commands` (how many commands ran outside the sandbox) and `trusted`, and a `LocalTurnCommand` gains `execution: host`; all are omitted when absent, so the commit digest of an older report is unchanged. The stored answer meta's `local_work` carries `host_commands`, `trusted` and `ran_outside_sandbox: true` when `host_commands` is above 0. Additive.

Contract 1.56 reads the workforce of a project (issue 1632, ADR-0051 M6): `listAgentWorkforceProposals` (`GET /elitea_core/agent_workforce/prompt_lib/{project_id}/proposals`, `kind=marketplace` for the hire and report proposals of workforce managers; agent managers only) and `getAgentWorkforce` (`GET .../agents/{application_id}`: the probation of an automatically hired agent) are tagged `client`. Additive.

Contract 1.55 reads the feedback of a Marketplace listing (issue 1631, ADR-0051 M5): `searchMarketplaceListings` (`GET /elitea_core/marketplace_listings/prompt_lib/{project_id}`, find a listing by `entity_id`) and `getMarketplaceFeedback` (`GET /elitea_core/marketplace_feedback/prompt_lib/{project_id}/{listing_id}`: reviews, workforce reports, rating distribution, signals; no item carries a project id or name) are tagged `client`. Additive.

Contract 1.54 adds renaming an artifact file (issue 2015): `moveObject`, `POST /artifacts/objects/{projectID}/{bucket}:move` with `{from, to, overwrite?}`, copies the object to the new key and deletes the old one (bucket write access; needs the artifacts create and delete permissions). 409 when the target exists and `overwrite` is not true, 404 for a missing source, 400 for an invalid key or `from == to`. Additive.

Contract 1.53 adds messages for people alone (issue 1970). A `sendChatMessage` that mentions people (`user_ids`, `is_mentioning_everyone`) and addresses no agent is stored and notifies them, and starts no turn: the answer is 201 `ChatMessagePosted` (`message_id`, `created`, `turn_started` false, no `events_url`). Additive: a client that reads `events_url` only on a 201 with an execution keeps working.

Contract 1.52 limits entity text (issue 1968). A name (agent, pipeline, toolkit, credential, personal access token, folder, conversation, skill) is at most 128 characters and a description at most 2000, counted in characters (runes), not bytes. A longer value answers 400 `{"error": "name must be at most 128 characters", "field": "name", "max_length": 128}`. Chat message bodies and agent instructions stay unlimited. Additive in the wire sense (`ErrorResponse` gains `field` and `max_length`); the conversation create, update and fork `name` limit is described, not declared as `maxLength`, because the additive-only rule does not allow a new bound on a request. A conversation name was capped at 256 before; the migration truncates stored text over the limits.

The client policy has no operation of its own. Its public part is in the discovery document, and the full policy is `client_policy` in every token response.

`info.x-elitea-client-contract` states the version, for example `"1.0"`. Discovery serves the same value as `client_contract`.

### The additive-only rule

Within one major version, the `client` subset may only grow. `internal/api/clientcontract` enforces this in `go test` (`task test` and the ci-go Test job). It compares the spec with the committed lock of its major, `api/openapi/client-contract/v<major>.lock.json`.

**Breaking changes** (the gate fails):

| Where | Change |
|-------|--------|
| Operation | It is removed, or is no longer tagged `client`. |
| Parameter | It is removed; it changes from optional to required; or a new required parameter is added. |
| Request body | It becomes required; a property is removed; a property becomes required; a new required property is added; an open object becomes closed. |
| Response | A status code, media type, header or property is removed; a required property becomes optional. |
| Any schema | Its `type` or `format` changes; a member is removed from an enum. |
| Nullability | A request field stops accepting `null`; a response field may now be `null`. |
| Request values | An `enum` is added to a request field or parameter that had none; `minLength`, `maxLength`, `minimum`, `maximum`, an exclusive bound, `minItems` or `maxItems` is added or tightened; a `pattern` is added or changed. |

**Additive changes** (allowed): a new operation; a new optional parameter or property; a new response status; a new enum member; a looser request; a constraint on a response field.

Clients must therefore:
- ignore unknown response properties;
- tolerate unknown enum values, unknown SSE event types and unknown `data.type` frames;
- treat an unknown status code by its class (4xx or 5xx).

**When the spec grows**, `TestClientContractLockIsCurrent` fails until the lock is regenerated in the same change:

```bash
cd services/elitea-main
go test ./internal/api/clientcontract -run TestClientContract -update
```

The lock diff is how a reviewer sees the new promise. `-update` refuses to record a breaking change, also when the lock was deleted first (it then compares with the base branch's copy). `TestClientContractLocksKeepTheBaseBranchPromise` compares every lock with the base branch's (`CLIENT_CONTRACT_BASE_REF`, default `origin/main`), so a hand-edited lock cannot carry a breaking change either; CI fetches the base and fails if it is missing.

**A breaking change** is a new major version:
1. Bump `info.x-elitea-client-contract` to `N+1.0`, and bump `discovery.ClientContract` to match. `TestClientContractVersionAgrees` ties them together.
2. Create `vN+1.lock.json` with `-update`. **Keep** `vN.lock.json`; the test refuses a missing older lock.
3. Keep serving the previous version for at least two minor server releases. That is an operational policy; the test can only check that the older lock still exists.

### Chat send and `question_id`

`question_id` is required. The client generates it, and it must be a **lowercase** canonical UUID: an uppercase spelling is refused with 400. It is the turn's admission idempotency key (`internal/application/agentexecution/start.go`, `IdempotencyKey: request.QuestionID`).

- Generate it once per user message and persist it with the unsent message.
- **The same `question_id` with the same body** replays the original admission. The response is 200 with `created: false` and the same `execution_id`, `response_message_id` and `events_url`.
- **The same `question_id` with a different body** answers 409 with `Agent execution request conflicts with an existing turn`.
- A lost response, a timeout or a 503 at capacity: resend the identical request, then follow the `events_url` it returns. Never mint a new `question_id` for a retry.
- A regeneration's key is its own `regeneration_id`, with the same rules.

`events_url` is always a same-origin **absolute path** (`/api/v2/executions/{project_id}/{execution_id}/events`), never a full URL. Resolve it against the deployment origin you signed in to.

`response_message_id` is the `uid` of the assistant message group that the turn writes. It appears in the message list once the turn is admitted.

### Execution event stream

- Each event is `id: <cursor>`, `event: <type>`, `data: <one-line JSON>`. The cursor is a uint64 that strictly increases within the execution.
- **Resume** by sending the last `id` you processed as `Last-Event-ID` or `?cursor=`. Replay is strictly after that cursor, so a resumed stream neither drops nor repeats an event. Sending both with different values answers 400. Sending neither replays from the start.
- The stream is replayed from PostgreSQL, so any replica can serve a resume.
- `execution.replay_reset` means frames before its cursor were pruned. Reload the transcript.
- **The server does not close the stream when a turn ends.** The client recognises the terminal frame and closes the stream itself. Today's frames (`execution.node_event`, whose `data.type` names the frame) are terminal when the frame is one of:
  - `pipeline_finish`;
  - `agent_response` with a non-empty `response_metadata.finish_reason` (an `agent_response` without one is an intermediate answer inside a pipeline);
  - `error`, `llm_error` or `agent_exception`;
  - `mcp_authorization_required` **with** a `response_metadata.authorization_requests` array (without it, the frame is progress);
  - `agent_hitl_interrupt`, **unless** it is a fan-out child pause. A fan-out child pause carries both `response_metadata.metadata.parent_agent_name` and `response_metadata.metadata.child_thread_id`. In that case the child's siblings keep streaming on the same stream, and only the parent's terminal frame ends the turn. An in-process parallel aggregate (`response_metadata.hitl_interrupts` entries that each carry a `parent_agent_name`, but with no `child_thread_id`) **is** terminal;
  - the SSE event `execution.failed` (`code`, `safe_message`, `retryable`), which also covers cancellation and deadline retirement.
- `agent_requires_confirmation` (output limit reached) is not itself terminal. Answer it with `continueChatExecution` and `agent.continue.output-limit.v1`.
- These rules describe the current reference client (`apps/elitea-web/src/features/chat-messages/lib/chatStreamTurnEnd.ts`). A dedicated terminal event is not part of contract 1.x.
- **Robust settle check:** after the stream closes or breaks, read the message list. An answer is settled when its group has no `is_streaming` and `metadata.is_error` is **present**. An absent `is_error` means the turn is still running.

### Agent progress frames (contract 1.1, 1.2)

The `data` of an `execution.node_event` names its frame in `data.type`. The frames a client renders tool activity and pauses from are a catalogue: `x-elitea-client-frames` at the root of `v2.yaml` maps each type to the schema of its `data`, and `internal/api/clientcontract` locks those schemas like a response (additive only). Both workers' unit tests capture these frames into `testdata/client-frames/{python,rust}.json`, and `TestClientFrameCatalogueAcceptsWorkerFrames` validates the captures against the catalogue, so a worker cannot change a catalogued frame silently.

Every frame is `{type, stream_id, message_id, content, response_metadata, created_at, …}`. Ignore keys you do not know.

| `data.type` | `response_metadata` | Terminal? |
|---|---|---|
| `agent_tool_start` | One tool call: `tool_name`, `tool_run_id` (the call's key), `tool_inputs` (the arguments; may be sensitive — show on demand), `tool_meta.name`, `metadata.toolkit_name`/`toolkit_type`/`display_name`/`parent_agent_name`, `timestamp_start`. | No |
| `agent_tool_end` | The same call completed: `finish_reason: stop`, `tool_output` (text), `timestamp_finish`. A client that missed the start builds the call from this frame. When the output was too large for one frame, `tool_output` is `""` and `tool_output_chunks: {total, tool_output_sha256}` names the chunks that came before. | No |
| `agent_tool_error` | The same call failed: `finish_reason: error`, `error`; `content` repeats the error. | No |
| `agent_tool_paused` (1.2) | The same call paused for the user and did **not** fail: `error: null`, `finish_reason` `awaiting_approval` (a sensitive tool), `awaiting_input` (a clarifying question) or `interrupted` (another interrupt), and `pause: {interrupt_id, guardrail_type}` — `interrupt_id` is the one on the `agent_hitl_interrupt` that follows. Show the call as waiting on that card. After the pause is answered, the continued run starts the call again under a new `tool_run_id`. | No |
| `agent_tool_output_chunk` | `tool_output_chunk: {tool_call_id, index, total, tool_output_sha256}`; `content` is the slice. Concatenate the slices of one `tool_call_id` in `index` order; the SHA-256 of the result is `tool_output_sha256`. | No |
| `agent_hitl_interrupt` | `hitl_interrupt` (the pending interrupt: `interrupt_id`, `tool_call_id`, `message`, `available_actions`, `guardrail_type`, `action_label`, `policy_message`, `tool_name`, `toolkit_name`, `tool_args`, `questions`), `hitl_interrupts` (every pending one; a parallel pause has several), `thread_id`. | Yes, except a fan-out child pause (see "Execution event stream") |
| `mcp_authorization_required` | `server_url`, `resource_metadata_url`, `resource_metadata`, `www_authenticate`, `tool_run_id`, `tool_name`, `toolkit_name`, `toolkit_type`. Sent twice: first as progress, then as the terminal frame, which also carries `authorization_requests[]` (one entry per toolkit that needs sign-in) and `thread_id`. The tool has not run. | Only with `authorization_requests` |
| `agent_requires_confirmation` | `finish_reason: length`; `content` is the offered action. The answer stopped at the model's output limit. | No (the answer still settles) |

Group tool calls under `metadata.parent_agent_name` when it is set: a sub-agent ran them.

**Answering a pause** is `continueChatExecution` with the pause's `message_id` (the paused answer) and `thread_id`:

| Pause | `execution_contract` | Body |
|---|---|---|
| One HITL interrupt | `agent.continue.hitl.v1` | `hitl_resume: true`, `hitl_action`, and `hitl_value` per action (below). |
| Several (parallel), or a fan-out child | `agent.continue.hitl.v1` | `hitl_resume: true`, `hitl_decisions: [{interrupt_id, tool_call_id?, action, value?}]`, one per interrupt. |
| Toolkit sign-in | `agent.continue.authorization.v1` | `authorization_request_id` + `authorization_action` (`authorize` or `skip`). `skip` continues without the tool. |
| Output limit | `agent.continue.output-limit.v1` | The paused answer's `message_id`. |

`hitl_value` (and each decision's `value`) by action:
- `approve`, `reject`: absent.
- `edit`: a non-empty **string** — the edited value. For a tool-call pause that is the edited arguments as JSON text.
- `block_with_comment`: a non-empty string, the comment.
- `answer` (an `ask_user` pause): an **object** keyed by question id, each value the chosen option(s) or free text. A plain string is also accepted.

A pause answered elsewhere (another device, the web) answers 409 with an `*_already_resolved` error and `retryable: false`: reload the transcript instead of retrying. After a reload, a pending pause is in the paused answer's `metadata` (`hitl_interrupt`, `hitl_interrupts`, `authorization_requests`, `output_limit_reached`).

### Incremental sync (`changes_since`)

`listConversations`, `listConversationMessages` and `listNotifications` accept `changes_since`:
- **Absent:** the legacy page, unchanged.
- **Empty or `0`:** a full sync in delta shape.
- **Otherwise:** the `next_cursor` from a previous delta of the same list. For conversations, that means the same project and the same `source`, `entity_name`, `entity_meta_id`, `mine` and `hidden`.

The delta response:
- **Rows** are the legacy row shape, oldest change first, plus `tombstones` (`id`, `uuid`, `reason` = `deleted` | `access_lost`, `deleted_at`), `next_cursor` and `has_more`. `total` keeps its legacy meaning: the whole list now.
- **Settle window:** the cursor never passes the database clock minus 5 s, so recently changed rows come back again. **Upsert by id.**
- **Paging:** while `has_more` is true, call again immediately with `next_cursor`. Rows and tombstones are each capped by `limit` (default and maximum 100).

`access_lost` means the item left this list for this caller: it was made private, the caller was removed as a participant, a private conversation an admin listed lost its last user participant, or it no longer matches the filter. A private conversation's deletion is told only to its author, its former user participants and project admins, and to everyone when it was public before it was made private.

Losing access to a whole project is **not** a tombstone. The client gets 403 and drops that project's cache.

Errors:
- **400 `invalid_sync_cursor`:** a cursor from another list or scope.
- **400 `invalid_limit`.**
- **400 `invalid_sync_request`:** notifications only. `changes_since` combined with `offset`, `only_new`, `only_total`, `search`, `event_type`, `sort_by` or `sort_order`.
- **410 `sync_cursor_expired`:** the cursor is older than tombstone retention (`offline_retention_days` cap 90 + 7 = 97 days), or, for conversations, it was issued before the caller gained or lost project admin (which changes what the list shows without any tombstone). Discard that list's cache and resync with `changes_since=0`.
- **501:** a composition without the delta store.

The notification SSE stream (`notifications_ready`, then `notifications_notify`) is a hint. After any reconnect gap, sync the list.

### Native sign-in, devices and policy

- **Verify `iss`** on every authorization response (RFC 9207). It must equal the discovery document's issuer, which defends against mix-up between deployments.
- **Refresh rotates** the token on every use. Serialise refreshes, and persist the new pair durably before you use it.
- **Re-delivery window:** within 30 s (`ELITEA_NATIVE_REFRESH_REDELIVERY_WINDOW`; 0 means strict), presenting the immediately previous refresh token again returns the **same** new pair, so a response lost on a mobile network can be retried safely. Any other reuse revokes the device session.
- **Discriminating a 401:** if `body.error` is the **string** `device_revoked` (the flat ADR body, with `WWW-Authenticate: Bearer error="invalid_token", error_description="device_revoked"`), wipe local data and sign in again. If `body.error` is an **object** (the nested envelope, for example `token_rejected`), refresh once and retry.
- **426 `client_upgrade_required`** (header `X-Min-Client-Version`): send `X-Client-Version: MAJOR.MINOR.PATCH[-pre]` on every request.
  - Only callers holding a native access token, and the native token endpoint, are judged. PAT and cookie callers are exempt.
  - Below the effective minimum (the maximum of the policy's minimum and the client's own) the answer is 426. On the token endpoint the 426 comes before the code or refresh token is consumed.
  - A value that does not parse answers 400.
- **Native endpoints and discovery:** while no native client is registered, the native endpoints answer 404 and discovery says `native_auth: null`.

---

## Confirmed Mismatches (ALL FIXED)

All confirmed mismatches have been resolved.

## Previously Fixed (this session)

| # | Endpoint | Was | Now | Handler Location |
|---|----------|-----|-----|-----------------|
| 1 | `GET /upload_icon/prompt_lib/{pid}` | `{"items":[],"total":0}` | `{"rows":[],"total":0}` | `eliteacore/handler.go:1786` |
| 2 | `GET /default_icons/prompt_lib/{pid}` | `{"items":[...],"total":N}` | `[...]` plain array | `eliteacore/handler.go:1733` |
| 3 | `GET /social/authors/{pid}` | `{"items":[...],"total":N}` | `[...]` plain array | `social/handler.go:166` |
| 4 | `GET /social/trending_authors/prompt_lib/{pid}` | `{"items":[...],"total":N}` | `[...]` plain array | `social/handler.go:197` |
| 5 | `GET /trending_authors/prompt_lib/{pid}` | `{"items":[],"total":0}` | `[...]` plain array | `eliteacore/handler.go:1543` |
| 6 | `GET /recommendations/prompt_lib/{pid}` | `{"items":[...],"total":N}` | `{"applications":[...],"total":N}` | `eliteacore/handler.go:1686` |
| 7 | `GET /toolkit_types/prompt_lib/{pid}` | `{"toolkit_types":[...],"total":N}` | `{"rows":[...],"total":N}` | `toolkits/handler.go:98` |
| 8 | `GET /index_meta/prompt_lib/{pid}/{tid}` | `{"items":[...],"total":N}` | `[...]` plain array | `toolkits/handler.go:422` |

---

## Key Rules for Future Endpoints

1. **Paginated lists with infinite scroll** → `{"rows": [...], "total": N}`
2. **Configurations only** → `{"items": [...], "total": N, "offset": N, "limit": N}`
3. **Non-paginated collections** (authors, trending, default icons, permissions, roles) → **Plain array** `[...]`
4. **Detail/single resource** → Single object `{...}`
5. **Mutations** → `{"ok": true}` or the created/updated object
6. **Context manager summaries** → `{"summaries": [...]}`
7. **Never mix `items` and `rows`** — check the SPA endpoint definition before implementing

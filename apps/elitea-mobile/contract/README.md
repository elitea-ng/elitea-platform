# contract/

The app's API surface. The mobile client is generated from the server's OpenAPI document in
this repository, `services/elitea-main/api/openapi/v2.yaml`: there is no pinned copy and no
overlay. When the app needs an operation or a field the spec does not define, add it to the spec
(and the server) in the same change.

| File | What it is |
|------|------------|
| `client-operations.json` | The operationIds kept in the generated client. Everything else in the spec is pruned. |

## Generated client

`scripts/contract.mjs` turns the spec into `src/api/generated/elitea.gen.ts` (committed, types
only, consumed by `openapi-fetch`):

| Command | What it does |
|---------|--------------|
| `npm run contract:build` | prune the spec to `client-operations.json` plus the `$ref` closure, write `contract/.build/pruned.yaml` (ignored) |
| `npm run contract:gen` | build, then run `openapi-typescript` (pinned `7.13.0`) and write the generated file |
| `npm run check:generated-client` | regenerate in memory and fail if the committed file differs (CI, `.github/workflows/ci-mobile.yml`); `--write` regenerates |

The generated file depends only on the PRUNED document (and `info.x-elitea-client-contract`), so
editing a spec operation the app does not use does not make it stale. Server-sent-event
endpoints are typed by hand in `src/api/sse/`.

Until the app moved into this repository (2026-10) it pinned a verbatim copy of the spec, with
an overlay for operations the pin lacked; the history below records which client contract version
brought each operation the app uses.

## Client contract 2.2

| Area | What |
|---|---|
| The console's own signal read leaves the client subset (epic 4671) | `getSecuritySignal` is no longer tagged `client`: the app reads `GET /security_signals/{signal_id}`, and the retirement of the console's address is recorded in the lock (`retired_operations`). A server of 2.1 or later has the neutral address. |

## Client contract 2.1

| Area | What |
|---|---|
| Signal detail at a neutral address (epic 4671) | `getClientSecuritySignal` is `GET /security_signals/{signal_id}`: the same read, permission and answer as `getSecuritySignal` (`GET /console/security_signals/{signal_id}`), at an address that names no console. The app reads the signal detail there and no longer declares `getSecuritySignal`. |

## Client contract 2.0 (ADR-0068)

Every id of a project, chat, agent, toolkit, skill, agent team and of an agent or skill version is a
string with format `uuid`; names do not change. The generated file holds `string` for them (a `format:
uuid` string has no separate type in `openapi-typescript`), so the app's own id types, its stored ids
and its links change in the same step as the app's minimum contract major (`SUPPORTED_CONTRACT_MAJOR`
in `src/api/discovery.ts`) and its version, which the server's minimum for native clients (2.0.0)
requires. Users, messages, folders, participants, notifications and all other objects have GUIDs too.

The app accepts client contract 2 only (`SUPPORTED_CONTRACT_MAJOR`). A server of 1.x gets the message
that the server is older and its administrator has to upgrade it; a server of 3.0 or later, that the app
needs an update. Contract 2.0 holds everything of 1.x, so the `speaksContract(document, 1, n)` gates below are
always true for a supported server (`speaksContract` treats a later major as holding an earlier one); a function added
after 2.0 is gated with `speaksContract(document, 2, n)`. Tests run against the discovery document the server's
own tests write (`src/api/serverDiscovery.test.ts`), and `scripts/ci/check-client-contract-major.mjs` fails when the
server and the app name different majors.

An object has one id, `id`: the second fields `uuid` and `uid` are gone, and so are the ids of the address from
the request bodies (`project_id`, `conversation_uuid`, `message_id`, `stream_id`). The body of a queued message
does not name its project or its conversation; the outbox row does. `listProjects` is
`/projects/project/default`, without a placeholder id.

## Client contract 1.1

Every operation the app uses is defined upstream and tagged `client`. Two were
renamed when they moved from the overlay: `startApplicationTurn` is now
`sendChatMessage` (its body schema `ChatSendRequest`), and `updateNotifications`
is now `markNotificationsSeen`. The path parameter of the transcript and send
routes is `{conversation_id}` (it takes the conversation's id).

| Area | operationIds |
|---|---|
| Chat | `getConversation`, `createConversation`, `deleteConversation`, `listConversations`, `listConversationMessages`, `sendChatMessage`, `continueChatExecution` |
| Participants | `addConversationParticipants`, `deleteConversationParticipant`, `listParticipantCandidates` |
| Attachments | `uploadConversationAttachment`, `downloadConversationAttachment` (`GET`; the binary body is read as bytes) |
| Tool history | `listMessageTraces`, `getMessageTrace` |
| Agents, skills, toolkits | `listApplications`, `getApplication`, `listApplicationSkills`, `listToolkitInstances`, `listToolkitAvailableTools` |
| Native client | `getClientDiscovery`, `getBrandingPackJSON`, `exchangeNativeToken`, `revokeNativeToken` |
| Who am I (1.2) | `getCurrentAuthor` (`GET /api/v2/social/author`; only the user id is kept) |

Discovery's `attachments` block and the agent progress frames (the
`x-elitea-client-frames` catalogue, typed by hand in
`src/features/chat/frames.ts`) are 1.1 additions; the app gates them on
`client_contract` >= 1.1 (`speaksContract` in `src/api/discovery.ts`) and
treats a 404 or 501 from an older server as "not available".

Contract 1.2 (additive) tags `getCurrentAuthor` `client` as the "who am I"
read, adds the `agent_tool_paused` frame (a tool call that paused for the
user, not a failure) and documents the pause `finish_reason`s on trace steps.
The route and the trace fields exist on a 1.1 server too; a 1.1 server sends
`agent_tool_error` with the interrupt's repr for a pause, which the app still
recognises.

## Client contract 1.3

The server's 1.3 work (elitea-platform PR #1090) is released in v4.7.0. Every 1.3 operation the app uses is tagged `client`:

| Area | operationIds |
|---|---|
| Chat | `cancelChatExecution` (server-side Stop), `regenerateChatMessage`, `getMessageFeedback`, `setMessageFeedback`, `deleteMessageFeedback`, `exportConversation`, `getRecommendations` |
| Notifications | `deleteNotification`, `deleteNotifications` (a deletion reaches the caller's other devices as a `deleted` tombstone in the `changes_since` delta) |
| Memory | `listMemories`, `createMemory`, `deleteMemory`, `clearMemories` (the caller's own memories in the project) |
| Usage | `getProjectUsage` (current-period totals; money fields are removed for a member who may not see them) |
| Discover | `listPublicApplications` (the public catalogue: `{rows, total}`, `total` counts the filtered set; rows carry the public `project_id` and the published `version_id`), `getPublicApplication` (welcome message and conversation starters; not tagged `client` upstream, read as optional enrichment: the details screen works without it) |

`NativeClientPolicy` and `ClientPublicPolicy` carry the six data controls
(`allow_share_out`, `allow_share_in`, `allow_cloud_stt`,
`notification_preview`, `allow_notification_actions`,
`allow_system_surfaces`).

The app calls the 1.3 operations only when discovery says `client_contract`
>= 1.3 (`speaksContract(document, 1, 3)`); on an older server the feature is
hidden. The data controls default to the server's own defaults when a server
sends none (src/security/policy.ts `DATA_CONTROL_DEFAULTS`).

Starting a chat with a Discover agent follows the 1.3 server semantics: `createConversation` in the
caller's active project, then `addConversationParticipants` with `entity_meta.project_id` set to
the public project and `entity_settings.version_id` to the published version
(`src/api/queries/discover.ts`).

`GET /api/v2/auth/native/authorize` is a browser navigation, not an API call,
so it is not typed; the app builds that URL itself (`src/auth/nativeAuth.ts`).

## Client contract 1.4

The server's 1.4 work (elitea-platform PR #1139) is released in v4.11.0. The Chats list (elitea-mobile
issue #6) uses:

| Area | What |
|---|---|
| Rename | `updateConversation`: `PUT /elitea_core/conversation/prompt_lib/{project_id}/{conversation_id}` with `{name}` alone (`UpdateConversationRequest`). The server trims the name and answers 400 for a blank one, one longer than 256 characters (code points) or one with a control character (`unicode.IsControl`); the rename sheet sends a name that passes all three (`cleanConversationName`). The answer (`UpdatedConversation`) carries `id` as a string; the app does not read it. |
| Pin | `pinEntity` / `unpinEntity` on `/social/pin/prompt_lib/{project_id}/conversation/{id}` (a shared project pin), tagged `client` from 1.4 |
| Pinned flag | `ConversationSummary.is_pinned` (required from 1.4), also in the `changes_since` delta (a pin re-delivers the row without changing `updated_at`) |

The app calls rename and pin only when discovery says `client_contract` >= 1.4
(`useListActionsAvailable`, `src/features/chats/useChatListData.ts`); on a 1.3 server Pin and
Rename are hidden and Delete and search work as before. A 1.3 server omits `is_pinned`
although the 1.4 type says it is required, so the app reads it as `row.is_pinned === true`.

There is no server-side conversation search in 1.3 or the planned 1.4; the list's search is
the on-device FTS5 index (`src/db/search.ts`).

## Client contract 1.10

| Area | What |
|---|---|
| Archive | `archiveConversation` / `unarchiveConversation`: `PUT` / `DELETE /elitea_core/conversation_archive/prompt_lib/{project_id}/{conversation_id}`, a shared project archive like the pin. Queued in the action queue (`src/sync/conversationOps.ts`, kind `archive`). Offered with `models.chat.conversation.edit` (`permissionList`), as on the web. |
| Archived flag | `ConversationSummary.is_archived` (optional in `src/db/repo.ts`: a row saved from an older server has none). The Chats list and the offline store's reads leave archived rows out. |
| Archived chats | `listConversations` with `archived=only` (and `mine=true`), online only. |

The app's `changes_since` reads do not send `archived`, so the server answers them in the
pre-1.10 shape: an archived conversation is an `access_lost` tombstone and leaves the offline
store, and an unarchived one is a row again.

## Client contract 1.11

| Area | What |
|---|---|
| Fork | `forkConversation`: `POST /elitea_core/conversation_fork/prompt_lib/{project_id}/{conversation_id}` with `{message_id?, name?}`; 201 answers the new list row. "Fork" on a Chats row (no body: the whole history) and "Fork from here" on a settled message (`message_id`: the group's UUID). Never queued: it needs a connection. 409 `fork_point_unsettled` and `fork_not_supported` are told apart (`src/api/queries/forkConversation.ts`). |
| Forked from | `ConversationDetail.forked_from`: the thread shows "Forked from <name>" only when `name` is present (the reader can still see the source). |

## Client contract 1.12

| Area | What |
|---|---|
| Activity | `ConversationSummary.activity {state, since}`, `last_activity_at` and the caller's `unread` on list rows and their `changes_since` delta. The Chats row draws its glyph (running, needs you, finished unread, finished) and a bold unread title (`src/features/chats/activity.ts`); each section header counts the loaded rows that need the user (the sections are drawn on the device, so there is no server group count to start from). The offline store keeps the fields with the row (`row_json`). |
| Read markers | `markConversationRead`: `PUT /elitea_core/conversation_read/prompt_lib/{project_id}/{conversation_id}` with no body (read up to now). The thread sends it when it opens, on a new answer and on return to the foreground (`src/features/chat/useMarkConversationRead.ts`); the list row turns read at once and the stored row after the answer, since a read is never re-delivered by the delta. |

The app does not follow the project event stream, so `conversation_activity` events are not
read: a transition reaches the list with the `changes_since` delta and the list's refetch on
foreground or pull to refresh.

## Client contract 1.28

| Area | What |
|---|---|
| Create an agent | `generateApplicationDraftStream`: `POST /elitea_core/generate_application_draft_stream/prompt_lib/{project_id}` answers an event stream of `draft.token` frames, then one `draft.complete` (the validated draft) or one `draft.error {code, status, message}`; a refusal before it opens (400, 503) is plain JSON `{error, code}`. Not a `ResumableStream`: no event ids, a dropped stream is a failed draft (`src/features/agentBuilder/streamDraft.ts`, through the POST form of `src/api/sse/transport.ts`). Refine sends the last turns and the draft as edited (`conversation_history`, `current_draft`). |
| Save | `createApplication` with the reviewed draft as an agent with a `base` version (`agentCreateBody`, `@elitea/client-core/agent-builder`), then a chat with it opens. Only the Elitea branch: a phone has no folder for an `AGENTS.md`. Offered on New chat ("Create an agent") when the workspace speaks 1.28. |

## Client contract 1.44

| Area | What |
|---|---|
| Agent memory (ADR-0050 1b) | `listAgentMemory` (`GET /elitea_core/agent_memory/prompt_lib/{project_id}/{application_id}`, paged with `limit` 50 and `offset`; the server hides notes about other people from a non-manager), `deleteAgentMemoryEntry` (`DELETE .../{entry_id}`; offered on a note about the caller, or any note when the list says `can_delete`) and `setAgentMemoryOptOut` (`PUT /elitea_core/agent_memory_opt_out/prompt_lib/{project_id}/{application_id}` with `{opted_out}`). A refusal is `{error, code}` and the app shows `error` as written (`src/api/queries/agentMemory.ts`). The screen (`src/app/(app)/agent-memory/[id].tsx`) opens from the participant sheet's "What it remembers" on an agent and from a Discover agent, in the active project. Clear, read-one, edit, approve and the history stay web and desktop only and are not kept in the generated client. |

The app opens the screen only when discovery says `client_contract` >= 1.44 (`AGENT_MEMORY_CONTRACT`); on
an older server the entry points are hidden. A 404 on the list without a `code` (the router's
`{error: "not found"}`) reads as a server without the routes; the memory handler's own 404 carries `code`.
A delete answered 404 `not_found` drops the note: it is already gone. The screen pins the project it was
opened in; a project or workspace switch while it is open shows "moved" and reads nothing more.

## Client contract 1.45

| Area | What |
|---|---|
| IT support line (ADR-0052 W6.2) | `support_contact` in `NativeClientPolicy` (the token response's `client_policy`) and in `ClientPublicPolicy` (discovery): one line, at most 200 characters, empty for none. The app shows it as "IT support" in Settings › About and in About (`src/security/supportContact.ts`); the device's managed `support_contact` (`src/security/managedConfig.ts`) wins. Normalised and linked by `@elitea/client-core/support` (at most one `https:`, `mailto:` or `tel:` link). A server before 1.45 sends none, and the row is absent. |

## Client contract 1.46

| Area | What |
|---|---|
| Avatar packs (ADR-0050 decision 6, issue 1835) | `persona.avatar_pack` on a conversation participant carries the version's pack (an `AgentAvatarPackV1` object, read live by the participants read since #1619). The 1.38 lock types the property as a string, so the generated type says `string`: the app reads it as unknown JSON through `avatarPackOf` (`participantAvatarPack`, `src/features/chat/avatarPackMedia.ts`) and ignores anything that is not a valid pack. `getAgentMedia` (`GET /agent_media/{project_id}/{file}`, root-mounted, no credential, never version-gated) is kept for the media the pack names. |

The thread reads the pack only when discovery says `client_contract` >= 1.46 (`AVATAR_PACK_CONTRACT`); on an
older server it shows `meta.icon_meta` as before. Media is downloaded like Discover's icons (SEC-3): the
workspace origin only, no credential, redirects refused, a raster Content-Type, at most 2 MiB, and PNG,
JPEG or WebP bytes; only those bytes reach `<Image>` as a `data:` URI. This build draws a state's own still
(PNG, JPEG, static WebP) with no default motion. It cannot play an animated WebP (React Native's `Image`
does not animate WebP: Android builds with `expo.webp.animated=false`, iOS animates GIF only) or a video
(no video module; expo-video needs a new native build), so an animated WebP state shows the still and a
video state its poster, each with the default motion. An SVG is not drawn (the still, then the old icon).
Reduced motion shows the still only and downloads nothing else.

## Client contract 1.153

| Area | What |
|---|---|
| Inbound webhooks (ADR-0069, issues 4552, 4556) | The app does not change and has no webhook screen. The spec gains eleven operations under `/projects/{project_id}/inbound_webhooks` and the two public `/hooks/{webhook_id}` routes, with their schemas, and a 409 on `rotatePipelineInboundTrigger`. None of them is in the client subset, so the generated file changes only in the contract version it records. |

## Client contract 1.152

| Area | What |
|---|---|
| Chat templates, project LLM policy, pipeline definition errors (issues 4237, 4234, 4235, 4245) | The app does not change: it has no chat template screen, so a new chat there starts empty, as before. The spec gains four operations under `/elitea_core/chat_templates/prompt_lib/{project_id}`, `allow_project_own_llms` on `getRuntimeCapabilities` and `definition_errors` on a version answer. None of them is in the client subset, so the generated file changes only in the contract version it records. |

## Client contract 1.151

| Area | What |
|---|---|
| Skill and toolkit import conflicts (issues 4508, 4509) | The app does not change: it has no import dialog. The spec gains `checkSkillNames` and `checkToolkitImport`, optional import fields (`on_conflict`, `target_id`, `expected_base`, `expected_bases`, `use_existing_toolkit_id`) and the answers that go with them. None of them is in the client subset, so the generated file changes only in the contract version it records and in two descriptions that now say a message names five skills beside the five pinned ones. |

## Client contract 1.149

| Area | What |
|---|---|
| Evaluation suites and expected-path rules of a case (issues 4135, 4140, 4148) | The app does not change and has no evaluation screen. The spec gains `expected_path` on an evaluation case, `dimension_overrides` and `excluded_case_ids` on an evaluation suite, `suite_overrides` on a run snapshot and the `path` binding engine. None of those operations is in the client subset, so the generated file changes only in the contract version it records. |
| Credential governance mode, second approver of a delegation grant (issues 4133, 4134) | The app has no administration screen. On the delegations screen, a grant with `approve_blocked_reason` shows **Approve** and **Re-approve** disabled, with the reason. The spec gains the credential governance mode routes under `/console/credential_governance`, the console actions `credential_governance_mode_manage` and `credential_governance_mode_approve`, the agent definition digest read, and `second_approver_required` and `approve_blocked_reason` on a delegation grant. Only the delegation grant is in the client subset: its schema gains the two optional fields, and the lock follows. |
| Project monitoring of agents (issue 4129, ADR-0040 Amendment 1) | The app does not change and has no monitoring screen. The spec gains four operations under `/projects/{project_id}/agent_monitoring` (the Monitoring tab, watch an agent, stop watching it, and the project's consent) and their schemas. None of them is in the client subset, so the generated file changes only in the contract version it records. |
| Notice in the chat (issue 4131, ADR-0040 Amendment 1) | `getMonitoringNotice` answers `chat_history_scored`. While it is true, the chat shows one line: this project may score agent answers from chat history (`src/features/chat/MonitoringNotice.tsx`). A failed read, or a server before 1.149, shows no line. |
| Project monitoring of agents, runs (issue 4131, ADR-0040 Amendment 1) | The app has no monitoring screen. The spec gains three operations under `/projects/{project_id}/agent_monitoring/agents/{application_id}/runs` (run now, one run as figures, the masked reading of one turn) and their schemas. None of them is in the client subset, so the generated file changes only in the contract version it records. |

## Client contract 1.147

| Area | What |
|---|---|
| Project image model, run history filters, declared user search (issues 4233, 3941) | The app does not change. `getRuntimeCapabilities` takes an optional `project_id`; `userList` declares `search`; `listConversations` takes `trigger` (`chat_message`, `schedule`, `webhook`) and `version_id`, both optional, and answers 400 for any other value. Only `listConversations` is in the client subset, so the generated file gains those two parameters and the lock follows. The app has no run history screen. |

## Client contract 1.146

| Area | What |
|---|---|
| Resources of an `mcp` sign-in (ADR-0064, issue 4270) | For agent clients only; the app does not change. Descriptions only: `resource` of `authorizeNativeClient` and `exchangeNativeToken` is one of three addresses (`/mcp/console`, `/app/{project}/mcp`, `/llm`), compared in its canonical form; anything else is `invalid_target`. No field, operation or error is added. |

## Client contract 1.145

| Area | What |
|---|---|
| The `mcp` client kind (ADR-0064, issues 3811 and 3812) | For agent clients only; the app does not change. `exchangeNativeToken` takes an optional `resource` and answers an optional `scope`. New errors `invalid_target` (400) and `access_denied` (403), with an optional `code`. `authorizeNativeClient` takes `resource` and `scope`; `device_name` and `platform` are optional there, and still required for an `app` client. An `app` client that sends `resource` gets `invalid_target`. A device may have the revoke reason `setting_off`. |

## Client contract 1.144

| Area | What |
|---|---|
| Agent Evaluation verdict and run analytics (issues 4144 and 4145) | Web and the evaluation API only: the app has no Agent Evaluation screen, and the client subset and its lock are unchanged, so only the generated header moves. `EvalRun` gains `summary` (the verdict, its reasons and the case counts). The evaluation run analytics gain `by_user`, `tools`, `health` and `step_coverage`, `settlement` on the rows by model and by user, and `cache_read_tokens` and `cache_write_tokens` on every usage figure. |

## Client contract 1.143

| Area | What |
|---|---|
| Agent Evaluation run detail (issues 4142, 4147, 4149, 4154 and 4163) | Web and the evaluation API only: the app has no Agent Evaluation screen, and the client subset and its lock are unchanged, so only the generated header moves. The evaluation run analytics gain `settlement`, `agent_settlement` and `judge_settlement` (the billed cost and its state) on the run and on each case, and `by_agent` on each case. The result evidence gains `final_answer_ms`, and `evidence.trajectory.items[]` gains `agent_depth`, `agent`, `parent_seq` and `input`. |

## Client contract 1.142

| Area | What |
|---|---|
| Operations the Pi extension uses (ADR-0065, issue 4299) | 27 operations that the server already accepted from a native token get the `client` tag: human-in-the-loop interrupts, external waits and the MCP authorization challenge; the runs of a conversation; artifact buckets, objects and transfer grants; skill list, read, files, export, import, trust status, validate and publish. The lock grows and no earlier promise changes. The tag changes no permission. The app selects its operations by name (`client-operations.json`), so none of them enters its client. |
| Gateway id of a model (issue 4291) | `listConfigurationModels`, which the app reads, gains the optional `gateway_model_id` on `section=llm` items: the `id` that `GET /llm/v1/models` lists. The app does not read it. |

## Client contract 1.141

| Area | What |
|---|---|
| Agent Evaluation authoring (issues 4137, 4138 and 4139) | Web and the evaluation API only; the client subset and its lock are unchanged, so the app is untouched. New operations `importEvalDatasetCases` (CSV or JSON file, all or nothing), `listEvalCaseSources` and `addEvalDatasetCaseFromTurn` (a case from a chat turn or a run the caller may read), and `generateEvalDimensions` (dimension drafts, stored nowhere). |

## Client contract 1.139

| Area | What |
|---|---|
| Paged admin lists (issue 4198) | Admin surface only; the client subset and its lock are unchanged, so the app is untouched. `listAdminConnectorRequests` gains `limit` (default 200, at most 500) and `offset`, and its `total` is now the size of the filtered set; `ConnectorRequestList` gains `limit` and `offset`. The admin LLM gateway lists (models, usage, logs) are not in the contract and page by the same words. |

## Client contract 1.138

| Area | What |
|---|---|
| Waiting card for a run that waits for CI (ADR-0045 Amendment 1, issues 4122 and 4123) | Chat operations only, no `client`-tagged operation: the client subset and its lock are unchanged, so the app is untouched (mobile has no card renderer yet; an unknown card kind is a plain waiting card). New operations `listExternalWaits`, `checkExternalWait` (Check now, once a minute, 429 `Retry-After`) and `continueExternalWait` (Continue now, replayable), the live event `agent_external_wait_updated`, the response meta `external_wait_resumes`, and the trigger `target_kind` value `external_condition_recheck`. |

## Client contract 1.137

| Area | What |
|---|---|
| Agent Evaluation correctness (issues 4132, 4141, 4143, 4146, 4156, 4160, 4164 and 4165) | Web and the evaluation API only; the client subset and its lock are unchanged, so the app is untouched. `EvalRunSnapshot` gains `headline_rule`, `EvalRun` gains `limit_unchecked`, `ReleaseGateRegressedCase` gains `dimension_names`, the `EvalRunResult.verdict` description names `limit`, the `headline_score` description names the rule, and `startEvalRun` documents a 402 when the project budget is used up. |

## Client contract 1.136

| Area | What |
|---|---|
| Sunset removal of the legacy administration items (ADR-0059 R4.2, R4.7, R4.8, issues 2548, 2553 and 2554) | Admin surface only; the client subset and its lock are unchanged, so the app is untouched. The version moves so a deployment states that the removal shipped: `inherit` administration access on personal access tokens ended (the `admin_access` description, `inherit_ends_on` gone from the token responses and the access review), the legacy permission names `runtime.plugins` and `configuration.governance` were removed, and a dangerous administration action without a reason answers 400 `reason_required` (the `Elitea-Reason-Missing` header is gone; the reason header is required on the operations that have no body field for it). None of these is a native client operation. |

## Client contract 1.135

| Area | What |
|---|---|
| Wait for CI card (ADR-0045 Amendment 1, issues 4120 and 4121) | Web and the decision API only: an interrupt card's `kind` and `display.guardrail_type` gain `external_condition` (a run waiting for CI, decided by Main), and the decision error gains `interrupt_action_not_allowed`. The app shows an unknown card kind as a plain waiting card and decides no such card, so no operation it uses changes; the generated header moves. |

## Client contract 1.134

| Area | What |
|---|---|
| Skill menu frontmatter (issue 3895) | `Skill` gains `user_invocable` and `argument_hint` on `listSkills` and on the `items` of `listApplicationSkills`. The `~` picker, the `/skill` picker and the conversation sheet's skill list leave out a skill with `user_invocable: false` (the `/skill` picker keeps one that is pinned, so it can be unpinned) and show its `argument_hint` before the description (`fetchAgentSkills`, `fetchProjectSkills`, `skillSubtitle`). An older server sends neither field: every skill is offered with no hint. |

## Client contract 1.133

| Area | What |
|---|---|
| Pipeline schedule time zone and 5-minute floor (issue 3782) | Web only: `PipelineSchedule` and `PipelineScheduleUpdate` gain `timezone`, and `savePipelineSchedule` answers `PipelineScheduleRefusal`. The app has no schedule screen and uses neither operation, so no operation it uses changes; the generated header moves. |

## Client contract 1.132

| Area | What |
|---|---|
| Signal feed degraded frame, plain-text credential posture (issues 3760 and 3719) | Web only: the admin signal stream adds the `security_signal.degraded` event (`SecuritySignalStreamDegraded`) and the access posture adds the check id `plaintext_provider_credentials`. The app opens neither the stream nor the posture, so no operation it uses changes; the generated header moves. |

## Client contract 1.131

| Area | What |
|---|---|
| Zip export, share-link lifetime (issues 3748 and 3749) | Web only: `exportConversation` accepts `format=zip`, `ConversationSummary` adds `has_attachments`, `PlatformSettings` adds `share_link_max_lifetime`. The app shares a transcript as text and has no share dialog, so no operation it uses changes; the generated header moves. |

## Client contract 1.130

| Area | What |
|---|---|
| Added to a chat or a project (issues 3706 and 3707) | `Notification.meta` types the optional `actor` (`{id, name}`), `conversation_name`, `project_name`, `initiator_name` and `message`. The server writes `chat_user_added` and `user_was_added_to_some_project_as_teammate`; the inbox titles both, a `chat_user_added` row opens its conversation, and a project row is text. |

## Client contract 1.129

| Area | What |
|---|---|
| Version validator toolkit errors (issue 3721) | Web agent editor only: `VersionValidatorResponse` adds `toolkit_errors` (`VersionToolkitError`). No operation the app uses changes; the generated header moves. |

## Client contract 1.128

| Area | What |
|---|---|
| Security signal routes, responses and rule dry run (ADR-0058 E5.6d, E5.14c and E5.15, issues 2673, 2677 and 2417) | Admin only: the notification routes API (`listSecuritySignalRoutes`, `getSecuritySignalRoute`, `createSecuritySignalRoute`, `updateSecuritySignalRoute`, `deleteSecuritySignalRoute`), the rule dry run `dryRunSecuritySignalRule` and the console action `llm_policy_manage`. No operation the app uses changes; the generated header moves. |

## Client contract 1.127

| Area | What |
|---|---|
| Security signals live feed and sink backlog (ADR-0058 E5.12 and E4, issues 2414 and 3634) | Admin only: the new stream `streamSecuritySignals` (`GET /console/security_signals/stream`) and `backlog`, `lag_seconds` and `backlog_streams` on `AuditExportSink`. No operation the app uses changes; the generated header moves. |

## Client contract 1.126

| Area | What |
|---|---|
| Audit Trail event types (ADR-0058 E10.8, issue 3646) | Admin only: the new read `listAuditEventTypes` (`GET /console/audit/event_types`) and `400 audit.event_type_unknown` on the Audit Trail reads for an `event_type` outside it. No operation the app uses changes; the generated header moves. |

## Client contract 1.125

| Area | What |
|---|---|
| Security signal rules (ADR-0058 E5.13c, issue 2675) | Admin console only: the console action `security_signals_manage` and the required `group_key` and `severity` of `SecuritySignalRule`. No operation the app uses changes; the generated header moves. |

## Client contract 1.124

| Area | What |
|---|---|
| Re-identification (ADR-0058 E7.3, issue 2431) | Admin console only: the new operation `reidentifySecuritySignalSubject` and `legal_hold` in `AccessReasonCode`. No operation the app uses changes; the generated header moves. |

## Client contract 1.123

| Area | What |
|---|---|
| Suspension refusal notice (ADR-0058 E6.9, issue 3510) | `ChatExecutionError`, the refusal body of `sendChatMessage`, `continueChatExecution` and `regenerateChatMessage`, adds the optional `code`, `scope`, `scope_key`, `suspension_id` and `blocked_notice` (`BlockedNotice`). A start an active suspension refused (409 `execution_suspended`) carries `blocked_notice` with kind `suspended`; the app shows it as the turn's blocked notice instead of the body's `error` text. The app also reads `response_metadata.blocked_notice` of an `execution.failed` frame (issue 3504), and keeps the code-derived notice for a frame without one. |

## Client contract 1.122

| Area | What |
|---|---|
| Security signal drawer (ADR-0058 E5.4b issue 2669, E5.5b issue 2670) | Admin console only: four `AdminConsoleDocument.actions` (`security_signals_review`, `safety_suspend`, `runs_evidence_read`, `security_signals_reidentify`) and the description of `SecuritySignalEvidence.ref`. No operation the app uses changes; the generated header and that description move. |

## Client contract 1.121

| Area | What |
|---|---|
| Model-loaded project skills (ADR-0050 amendment 3, issue 3642) | `listConversationSkills` (`ConversationSkillList`) adds the required `model_skills`, the conversation's "Let the model use project skills"; the new `client` operation `updateConversationSkillSettings` (`PUT /elitea_core/conversation_skill_settings/prompt_lib/{project_id}/{conversation_id}`, `ConversationSkillSettings`) sets it. `ConversationMessage.metadata.invoked_skills` (`MessageInvokedSkill`) adds `loaded_by_model` and `skill_version_id` for a skill the model loaded from the skill catalogue. `VersionMeta.use_project_skills` is the agent version's "Use project skills". The app shows the setting in the Skills section of the participants sheet and labels a model-loaded skill's step "Skill used by the model". |

## Client contract 1.120

| Area | What |
|---|---|
| Export console action (ADR-0058 E5.10 issue 2412) | Admin console only: `AdminConsoleDocument.actions` adds `security_export_manage`, held with `security.export.manage`; the admin console shows the Security signals Export tab by it. Not a `client` operation: the generated client changes only in its contract header. |

## Client contract 1.119

| Area | What |
|---|---|
| Chain re-anchor in the verify routes (ADR-0058 E4.15b issue 2665) | Admin and run evidence only: `verifyAuditChain` (`AuditChainVerification`) and `verifyRunSteps` (`RunStepsVerification`) add the optional `acknowledged_breaks` (`ChainAcknowledgedBreak`: `break_sequence`, `acknowledged_at_sequence`, `link_id`, `key_id`), absent when there is none. Not `client` operations: the generated client changes only in its contract header. |

## Client contract 1.118

| Area | What |
|---|---|
| Project export sinks (ADR-0058 E4.13a issue 2400) | Project settings only: `listProjectAuditExportSinks`, `createProjectAuditExportSink`, `getProjectAuditExportSink`, `updateProjectAuditExportSink`, `deleteProjectAuditExportSink`, `testProjectAuditExportSink` and `getProjectAuditExportSettings`, with the `ProjectAuditExportSink*` and `ProjectAuditExportSettings` schemas; the admin sink `origin` adds `project` and the delivery state adds `project_sinks_disabled`. Not `client` operations: the generated client changes only in its contract header. Mobile has no export sink screen. |

## Client contract 1.117

| Area | What |
|---|---|
| Security signals console item (ADR-0058 E5.3 issue 2405) | Admin only: the `getAdminConsoleDocument` examples list the `security-signals` item of the Security area for the Global administrator, the Platform administrator and the Security auditor. No schema change. Not `client` operations: the generated client changes only in its contract header. |

## Client contract 1.116

| Area | What |
|---|---|
| Logs Ingestion API sink options (ADR-0058 E4.11 issue 2398) | Admin only: the description of the export sink `options` names `dataCollectionRuleId` and `entraTenantId` for a webhook target under `ingest.monitor.azure.com`. No schema change. Not `client` operations: the generated client changes only in its contract header. |

## Client contract 1.115

| Area | What |
|---|---|
| Evidence references (ADR-0058 E7.1b issue 2682) | Admin and project evidence routes only: `resolveProjectEvidenceReference` and `resolveCentralEvidenceReference`, with `AccessReasonCode`, `EvidenceReferenceResolveRequest` and `EvidenceReferenceContent`. Not `client` operations: the generated client changes only in its contract header. Mobile has no evidence screen. |

## Client contract 1.114

| Area | What |
|---|---|
| Last run outcome of a schedule and a trigger (issue 3552) | `last_run_status`, `last_run_error_code` and `last_run_conversation_uuid` on the pipeline schedule and inbound trigger reads. Not `client` operations: the generated client changes only in its contract header. Mobile has no schedule screen. |

## Client contract 1.113

| Area | What |
|---|---|
| Export sink health and re-drive (ADR-0058 E4.16 issue 2572) | Admin only: `redriveAuditExportSinkDeadLetters`, and the health fields and dead-letter counts on the sink read; the re-drive answer counts the dead letters it cannot send (`unserved`). Not `client` operations: the generated client changes only in its contract header. |
| Security signal posture (ADR-0058 E5.18 issue 2678) | Admin only: `getSecuritySignalPosture`. Not a `client` operation: the generated client changes only in its contract header. Mobile has no posture screen. |

## Client contract 1.112

| Area | What |
|---|---|
| Syslog and OAuth2 export sinks (ADR-0058 E4.5 issue 2392, E4.14 issue 2401) | Admin only: the sink `type` gains `syslog`, `framing` gains `octet_counting`, `auth_mode` gains `oauth2_client_credentials` and `tls`, and the write-only secrets object gains `oauth_client_secret`, `oauth_client_key` and `client_key` (also `clear_secrets` values). Not `client` operations: the generated client changes only in its contract header. |

## Client contract 1.111

| Area | What |
|---|---|
| Agent nesting in the list (issue 3542) | `listApplications` gains the optional `include_nesting_tiers` query parameter; with it, each row carries the read-only `agent_subtree_tiers` and `max_agent_nesting_tiers`. Without it the rows are unchanged. The mobile app does not send it. |

## Client contract 1.110

| Area | What |
|---|---|
| Splunk HEC export sinks (ADR-0058 E4.7 issue 2394) | Admin only: `auth_mode` gains `hec_token` and the write-only secrets object gains `hec_token` (also a `clear_secrets` value), for a `splunk_hec` sink. Not `client` operations: the generated client changes only in its contract header. |

## Client contract 1.109

| Area | What |
|---|---|
| Administrator export sinks (ADR-0058 E4.3b issue 2662) | Admin only: `listAuditExportSinks`, `createAuditExportSink`, `getAuditExportSink`, `updateAuditExportSink`, `deleteAuditExportSink`, `testAuditExportSink`, `backfillAuditExportSink` and `getAuditExportSinkSettings`. Not `client` operations: the generated client changes only in its contract header. |

## Client contract 1.108

| Area | What |
|---|---|
| Security signal content levels (ADR-0058 E7.1a issue 2429, E7.2a issue 2430) | The new `getProjectSecurityContent` and `setProjectSecurityContent` read and set a project's excerpt switch of the security signal export (project admin only). Not `client` operations: the generated client changes only in its contract header and types. |

## Client contract 1.107

| Area | What |
|---|---|
| Security signal responses (ADR-0058 E5.14a issue 2416, E5.14b issue 2676) | Admin only: `actOnSecuritySignal` takes `throttle_user` with optional `duration_seconds` and `requests_per_min`, `SecuritySignalReview` gains `response_id`, the rule override and update gain `responses`, and the new `listSecuritySignalResponses` and `endSecuritySignalResponse` list and end the responses. Not `client` operations: the generated client changes only in its contract header and types. |

## Client contract 1.106

| Area | What |
|---|---|
| Swarm Mode agents on the agent list (issue 3425) | `listApplications` rows gain the optional read-only `has_swarm`: the default version has Swarm Mode on, so the agent cannot be attached as a tool. The mobile app attaches no tools: nothing to change beyond the regenerated types. |

## Client contract 1.102

| Area | What |
|---|---|
| Trace id in error bodies (ADR-0058 E8.20, issue 2692) | `ErrorResponse` documents `support_ref` and `trace_id`, two optional strings the shared error writer already answers or now answers beside each other. The app reads the support reference from the `X-Elitea-Support-Ref` header and does not read either body field, so nothing changes in the app; the generated type gains the two optional fields. |

## Client contract 1.101

| Area | What |
|---|---|
| Audit Trail keyset paging (ADR-0058 E11.6b, issue 2714) | Admin read only: `listAuditSpans` gains `cursor` and `include_total`, and its page gains `next_cursor` and `total_capped`; `total` is capped at 10 000 and no longer required. Not a `client` operation: the generated client changes only in its contract header. |

## Client contract 1.100

| Area | What |
|---|---|
| Security signal triage (ADR-0058 E5.5a, issue 2407) | Two admin operations enter the spec (`reviewSecuritySignal`, `actOnSecuritySignal`). They are not `client` operations. The signal list and detail gain `triage_state` (`new`, `acknowledged`, `resolved` or `false_positive`), and the list's `triage_state` filter now applies. The app's signal screen does not show the state yet; the generated client changes in its contract header and the detail's new field. |

## Client contract 1.99

| Area | What |
|---|---|
| Security signal aggregates and references (ADR-0058 E5.2b, issue 2668) | Four admin and project reads enter the spec (the overview's counts and the blocked notice reference lookup). None is a `client` operation: the app uses none, and the generated client changes only in its contract header. The `security_signal` notification type (E5.6b, issue 2671) renders in the list like any type the app does not know: its type title and `meta.message`. |

## Client contract 1.98

| Area | What |
|---|---|
| Image host list (ADR-0058 E3.13, issue 2658) | `PlatformSettings` gains `markdown_image_mode` (`allowlist` or `open`) and `markdown_image_hosts`, the hosts the web and desktop clients load a markdown image from. The app does not read the platform settings route and never loads a remote image from an answer, whatever the list says (E3.11c, issue 2385), so nothing changes in the app. |

## Client contract 1.96

| Area | What |
|---|---|
| Security signal rules (ADR-0058 E5.13a, issue 2415) and the breaker's fifth rule (E3.10, issue 2382) | Three admin operations enter the spec (`listSecuritySignalRules`, `updateSecuritySignalRule`, `resetSecuritySignalRule`). They are not `client` operations. A breaker suspension's `rule` may be `guardrail_block_rate`, and its detail gains `blocked_runs`; the app shows no breaker detail. The generated client changes only in its contract header and the suspension description. |

## Client contract 1.91

| Area | What |
|---|---|
| Audit Trail erasure and default window (issues 2710 and 2486) | Admin reads only: `verifyAuditChain` gains `erased`, and `listAuditSpans`, `listAuditTraces` and `listProjectUserActivity` gain `date_from` / `date_to` (the window applied; 30 days when the request names no date). None is a `client` operation: the generated client changes only in its contract header. |

## Client contract 1.88

| Area | What |
|---|---|
| Guardrail verdicts (issue 2383) | The run view's verdict `detector_type` enum gains `exfil_url`, the gateway's output detector for URLs that carry data to a host outside a list. The app reads no verdict list, so nothing changes in the app; a client that parses verdicts must accept the new value. |

## Client contract 1.87

| Area | What |
|---|---|
| Security signal read API (ADR-0058 E5.2a, issue 2404) | `getSecuritySignal` and `getProjectSecuritySignal` are `client` operations and are declared in `contract/client-operations.json`: the read-only signal detail behind a notification's deep link (E5.16, issue 2418) reads them. `SecuritySignalDetail` names a person by a subject surrogate, never a user id. Generated only: no screen calls them yet. The two list operations are not `client` operations. |

## Client contract 1.85

| Area | What |
|---|---|
| User activity summary (ADR-0058 E10.4b, issue 2707) | One admin read enters the spec (`getUserActivitySummary`). It is not a `client` operation: the app uses none, and the generated client changes only in its contract header. |

## Client contract 1.80

| Area | What |
|---|---|
| Audit Trail export (ADR-0058 E5.17, issue 2419) | `exportAuditTrail` enters the spec. It is not a `client` operation: the app has no admin audit surface, and only the version line of the generated file changes (generated only, no UI). |

## Client contract 1.83

| Area | What |
|---|---|
| Client error reports (ADR-0058 E9.1b, issue 2697) | `reportClientError` (`POST /telemetry/client`) receives a report the shared scrubber of `libs/ts/client-core` produced; the server scrubs it again and refuses a forbidden kind. The mobile reporter (E9.5, issue 2462) declares it in `client-operations.json` and posts with the session's API client (`src/telemetry/reporter.ts`); the generated client gains the operation and the `ClientErrorReport` schemas, with no contract bump. |
| Desktop assembler key (ADR-0058 E9.10a, issue 2556) | Desktop only: an `ios` or `android` device is refused (`assembler_key_desktop_only`). Nothing changes for the app. |

## Client contract 1.79

| Area | What |
|---|---|
| Client telemetry policy (ADR-0058 E9.1a, issue 2458) | `ClientTelemetry` (`policy`, `level`), regenerated here: the token response's `client_policy.client_telemetry` is the entry for this device's kind (mobile on iOS and Android, taken from the platform the device declared at sign-in and recorded on its session), and the discovery document's `client_policy.client_telemetry` carries the `desktop` and `mobile` entries for the consent screen before sign-in. Nothing reads it yet: the mobile reporter and its Settings control are E9.5 and E9.7. A server before 1.79 sends neither. |
| Local turn outcome kinds (ADR-0058 E9.8a, issue 2465) | `LocalTurnCommitRequest.signal_contract` and the step records' `outcome_kind`, regenerated here. Desktop only: the app commits no local turn. |

## Client contract 1.77

| Area | What |
|---|---|
| Audit Trail heatmap time zone (ADR-0058 E10.7, issue 2479) | The two admin heatmap reads take an optional `tz`. Not `client` operations: the app uses none, and only the version line of the generated file changes (generated only, no UI). |

## Client contract 1.75

| Area | What |
|---|---|
| Platform notifications (ADR-0058 E11.5a, issue 2485) | `Notification.scope` (`platform` or `project`, regenerated here); `project_id` is `0` for a platform row. `notificationScope` (`src/api/queries/notifications.ts`) trusts a known `scope` and falls back to `project_id` for an unknown one or none. The notifications stream accepts a platform frame on any project's bell; the inbox renders the row like any other. A server before 1.75 never writes one. |

## Client contract 1.74

| Area | What |
|---|---|
| Audit Trail reads (ADR-0058 E10.5a, issue 2477) | Five admin reads enter the spec (`listAuditSpans`, `listAuditTraces`, `getAuditSpanHeatmap`, `getAuditTraceHeatmap`, `listProjectUserActivity`). They are not `client` operations: the app uses none, and only the version line of the generated file changes (generated only, no UI). |

## Client contract 1.72

| Area | What |
|---|---|
| Blocked notice (ADR-0058 E6.1a, issue 2421) | `BlockedNotice` (`kind`, `stage`, `policy`, `reference`, `retry_after`, `reported`) may arrive as `response_metadata.blocked_notice` on a failure frame (`error`, `llm_error`, `agent_exception`) or an `agent_tool_error`, and as `blocked_notices` on `listRunGuardrailNotices` (regenerated here). The app parses and words it with client-core (`parseBlockedNotice`, `blockedNoticeText`), showing the English source strings: it has no translation library. A server before 1.72 never sends it. |
| Blocked notice on mobile (ADR-0058 E6.6, issue 2426) | The app renders it (`src/features/chat/blockedNotice.ts`, `BlockedNoticeRows.tsx`): a failure frame's notice shows at once under the answer; when the turn ends the app reads `listRunGuardrailNotices` for a failure whose code maps to a notice kind (the web's table: `MODEL_REQUEST_REJECTED`, `MODEL_GUARDRAIL_BLOCKED`, `MODEL_UNAVAILABLE`, `MODEL_RATE_LIMITED`, the three budget codes, `CAP_REACHED`, `MODEL_ACCESS_DENIED`, `AUTHORIZATION_FAILED`), for a failure whose frame carried a notice, and for a finished answer, and a `blocked_notices` entry of the same kind replaces the frame's, adding the reference (selectable, with Copy reference). A stored failed answer with a mapped `meta.error_code` reads the route again for its `task_id`, once per run. `CAP_REACHED` (`execution.failed` `cap`, stored `meta.cap`) shows the `cap_reached` notice with the cap's name and says to ask an administrator; there is no override on mobile. An old `blocked` or `unavailable` notice shows as the guardrail notice of its stage, without the entry, the detector or the labels; `redacted` and `warned` are unchanged. Source strings only (no translation library). |

## Client contract 1.71

| Area | What |
|---|---|
| Guardrail verdicts (issue 2352) | The run view's verdict `detector_type` enum gains `injection_heuristic`, the gateway's built-in prompt-attack heuristic. The app reads no verdict list, so nothing changes in the app; a client that parses verdicts must accept the new value. |

## Client contract 1.70

| Area | What |
|---|---|
| Project instructions (issue 3130) | The commit's `local_work.project_instructions` record (`applied`, `files`) is desktop-only: the app never runs or commits a local turn, and has no "Respect AGENTS.md" switch. A viewed Local work turn whose folder held project instruction files shows a read-only marker, "AGENTS.md applied" or "AGENTS.md ignored", read from the answer meta's `local_work.project_instructions` object. A server before 1.70 stores no record, and the marker never shows. |

## Client contract 1.69

| Area | What |
|---|---|
| Full auto (ADR-0061 amendment, issue 3079) | `local_work.full_auto` in the client policy and the commit's `local_work.full_auto` record are desktop-only: the app never runs or commits a local turn. A viewed Local work turn that ran in Full auto shows a read-only "Full auto" marker, read from the answer meta's `local_work.full_auto` object. A server before 1.69 stores no record, and the marker never shows. |

## Client contract 1.68

| Area | What |
|---|---|
| Local hand-offs and consults (ADR-0061, #3063 #3065) | `handLocalFloor`, `skipLocalFloorHands`, `floor_turn.hand_id`, the start's `hand_off`, `LocalTurnFloorAgent.application_id` and the commit's `consults` are desktop-only: the app never runs a local turn. A viewed Local work thread shows the stored hand-off (cause `agent_mention`) and consult (cause `delegation`) messages as side talk with the existing classes (issue 3069). A server before 1.68 stores neither. |

## Client contract 1.67

| Area | What |
|---|---|
| Trusted folders (ADR-0061, #3059 #3060) | `local_work.folder_trust` in the client policy and `host_commands`, `trusted` and `execution: host` in the local turn commit report are desktop-only. The app needs nothing new: it never commits a local turn. The "Ran outside the sandbox" marker on a viewed Local work turn reads the answer meta's `local_work.ran_outside_sandbox` (issue 3069). A server before 1.67 sends neither. |

## Client contract 1.66

| Area | What |
|---|---|
| Agent activity (ADR-0061 decision 4a, #3068) | An `agent_state` frame may carry `activity`: `tool` (a sanitised tool name, at most 64 characters, never arguments) and `tool_kind` with `working`, `waiting_on` (`person` or `agent`) with `waiting`, and later `peer_participant_id` and `handoff_to`. A sub-agent's frames now move the caller to `waiting` on an agent instead of `working`, and a change of activity alone writes a frame. The app reads it through client-core; a build that does not shows the state alone. A server before 1.66 sends no `activity`. |

## Client contract 1.65

| Area | What |
|---|---|
| Toolkit list type filter (#2189) | `listToolkitInstances` takes a repeatable `type` query parameter (exact match on the stored type, combines with `mcp` and `query`, `total` is the filtered total). The app needs nothing new: it never sends it. A server before 1.65 ignores it. |

## Client contract 1.64

| Area | What |
|---|---|
| Publisher-trusted skills (skills epic 2169, #2184) | `trust` on a skill row and `getSkillTrust` carry `publisher_trusted` when `state` is `trusted` because an administrator trusts the publisher project (the Skill Publishing section's Trusted Skill Publishers), not because the project reviewed the text. The app needs nothing new: such a skill is `trusted`, so it carries no **Untrusted** badge. A server before 1.64 never sends it. |

## Client contract 1.63

| Area | What |
|---|---|
| Trust state in skill rows (skills epic 2169, #2245) | A `listSkills` row and a `getSkill` read carry `trust` (`foreign`, `state`: `not_required`, `trusted` or `untrusted`, and `publisher_project_id`): what the project trusts of the skill's current base text, so no client asks once per row. The skill picker and the Skills sheet mark a skill written in another project that the project has not trusted as **Untrusted**; a pinned one already said so through its pin. A server before 1.63 sends no `trust`, and nothing is marked. |

## Client contract 1.62

| Area | What |
|---|---|
| Delegation drift (delegation epic 2156, story S4) | A delegation grant answered by `listDelegationGrants`, `getDelegationGrant` and `approveDelegationGrant` can be `stale` and carries `drift` (`callee_version_id`, `digest`, `added`): what its callee holds now beyond the grant. `approveDelegationGrant` re-approves a stale grant (the old one becomes `superseded`); under the governed profile it answers 409 `DELEGATION_GOVERNED` with the new change request. Notifications `delegation_grant_stale` and `delegation_closure_grew` carry a `meta.message`. The app shows them in the inbox, and the agent's delegations screen shows what a stale grant's callee now also holds with a **Re-approve** action (a governed grant points to its change request on the web or desktop app). A server before 1.62 sends no `drift`. |

## Client contract 1.61

| Area | What |
|---|---|
| Nested agent of a desktop turn (delegation epic 2156, issue 2214) | `startLocalChildTurn` answers `delegation_notice` (a `DelegationNotice`) when it admitted the nested agent narrowed by its edge's grant, and its 403 `delegation_refused` carries one when the edge has no approved grant. Desktop only: the mobile app does not run a local agent loop, so nothing here changes on mobile. |

## Client contract 1.60

| Area | What |
|---|---|
| Delegation notices (delegation epic 2156, story S5, ADR-0044 amendment 1) | A run that refused or narrowed a delegation streams a `delegation_refused` or `delegation_narrowed` frame (`response_metadata.delegation_v1`), and the answer keeps the same list on `metadata.delegation_notices_v1` (`DelegationNotice`). The thread shows one plain-text card per notice under the answer's tool activity (`src/features/chat/DelegationNoticeCards.tsx`, `delegationNotices.ts`; parsing and folding are shared in `@elitea/client-core/stream`). "Review delegation" shows only when the server says the viewer may review (`can_review`); otherwise the card names the editors to ask. The frames never touch the answer's text or tool rows. A server before 1.60 sends none; no card is shown. |

## Client contract 1.59

| Area | What |
|---|---|
| Delegation grants reach the client (delegation epic 2156, story S3) | The five grant operations of 1.58 other than `proposeDelegationGrant` (`listDelegationGrants`, `getDelegationGrant`, `approveDelegationGrant`, `revokeDelegationGrant`, `previewDelegationGrant`) are now tagged `client`, and the preview answers `governed` (the governed profile is on: an attach records a change request another approver decides). The app has no agent editor, so it shows a read-only list of an agent's grants and a review screen that approves (all the approver holds access to) or revokes; under the governed profile it points to the web or desktop change request instead. A server before 1.59 has none of these. |

## Client contract 1.58

| Area | What |
|---|---|
| Delegation grants (delegation epic 2156, ADR-0044 amendment 1) | `listDelegationGrants`, `proposeDelegationGrant`, `getDelegationGrant`, `approveDelegationGrant`, `revokeDelegationGrant` and `previewDelegationGrant`. Attaching a sub-agent, an agent tool or a pipeline child to an agent creates a pending grant for that edge, listing what the callee holds. An editor of the caller approves it (all, or the items they hold access to); under the governed profile it is approved through a change request and the approve route answers 409 `DELEGATION_GOVERNED`. The app ships no screen for them yet (the review UI and the chat notice land in stories S3 and S5); a server before 1.58 has none. |

## Client contract 1.57

| Area | What |
|---|---|
| Skills pinned to a conversation (skills epic 2169, ADR-0050 amendment 1) | `listConversationSkills`, `pinConversationSkill` and `unpinConversationSkill`. A conversation holds up to five skills, each a project skill or a Marketplace skill listing version pinned by reference, applied to every run of the conversation whichever agent or model answers. The conversation details sheet shows them as a **Skills** section directly below **Participants**, never among them. A pin carries no skill text; a listing pin is always untrusted. A server before 1.57 has none; the section is left out. |

## Client contract 1.56

| Area | What |
|---|---|
| Workforce managers on the Marketplace (issue 1632, ADR-0051 M6) | `listAgentWorkforceProposals` with `kind=marketplace` answers the open hire proposals and drafted reports of the project (agent managers only; others get 403); `getAgentWorkforce` answers an agent's probation (`auto_hired_at`, `probation_reviewed_at`). The app shows both read-only (`src/api/queries/workforce.ts`): a Marketplace proposals screen and a Probation badge. Hiring and publishing stay on web and desktop. Text an agent wrote is untrusted and shown as plain text. A server before 1.56 has neither; they are left out. |

## Client contract 1.55

| Area | What |
|---|---|
| Listing feedback (issue 1631, ADR-0051 M5) | `searchMarketplaceListings` finds the listing of a public agent (`entity_id`); `getMarketplaceFeedback` answers its reviews and workforce reports, the rating distribution per version and the signals. The Discover agent sheet shows the rating, the signals and the newest items, read-only (`src/api/queries/marketplaceFeedback.ts`). No item carries a project id or name. A server before 1.55 has no feedback; the section is left out. |

## Client contract 1.54

| Area | What |
|---|---|
| Rename an artifact file (issue 2015) | `moveObject` — `POST /artifacts/objects/{projectID}/{bucket}:move` with `{from, to, overwrite?}` renames or moves a file inside a bucket; 409 when the target exists and `overwrite` is not set. The app has no artifacts screens, so nothing calls it yet. |

## Client contract 1.53

| Area | What |
|---|---|
| Messages for people alone (issue 1970) | A message that mentions people (`user_ids`, `is_mentioning_everyone`) and addresses no agent is stored and notifies them, and starts no turn: `sendChatMessage` answers 201 `ChatMessagePosted` with `turn_started` false and no `events_url`. The app renders the message and streams nothing (`src/features/chat/peopleMessage.ts`, `src/api/queries/sendMessage.ts`). A server before 1.53 started an agent turn for such a message. |

## Client contract 1.52

| Area | What |
|---|---|
| Name and description limits (issue 1968) | An entity name (agent, pipeline, toolkit, credential, token, folder, conversation, skill) is at most 128 characters and a description at most 2000, counted in characters. A longer one answers 400 with `field` and `max_length` next to `error` (`ErrorResponse`). The app shows a counter and blocks the save past the limit (`src/ui/textLimit.ts`); the limits come from `@elitea/client-core`. A server before 1.52 stored longer text. |

## Client contract 1.50

| Area | What |
|---|---|
| Nested sub-agent lanes (ADR-0050 decision 4, issue 1872) | At `subagents.max_depth` above 1 (up to 6) a `started` entry may carry `depth` (1 through 6, absent reads as 1) and, from depth 2, `parent_agent_id`. A stored `SubAgentLane` may carry `children` (`SubAgentLaneChild`, nested down to depth 6). The app has no tree view: a nested sub-agent's tool steps follow its parent's under a label built from both ("Owl · temporary › Hawk · temporary", `src/features/chat/subAgentLanes.ts`). A server before 1.50 sends none of these. |

## Client contract 1.49

| Area | What |
|---|---|
| Avatar pack typed (#1881) | `persona.avatar_pack_v1` is an `AgentAvatarPackV1` object, so the generated type is the pack. `persona.avatar_pack` stays the string 1.38 reserved and is deprecated; a 1.49 server never sends it, so a client built for 1.46 to 1.48, which reads only `avatar_pack`, loses the pack (and shows the old icon) until it is updated. The app reads `avatar_pack_v1`, then the object a 1.46 to 1.48 server sent as `avatar_pack` (`participantAvatarPack`), and validates either with `avatarPackOf`. |

Issue 1864: the app plays a state's own file. An image or an animated WebP is drawn with expo-image, which
animates WebP on both platforms; an MP4 or WebM loop plays muted and looping with expo-video, over its
poster until its first frame, with no controls, never taking the audio session, and not keeping the screen
on. Both modules need a new native build. Every file is still downloaded the SEC-3 way, now checked against
the type its extension names, and written to `<caches>/agent-media/<digest of origin>/<sha256>.<ext>`
(issue 1882): the view gets the file URI, a file already there is not downloaded again, and the folder is
deleted with its workspace. Reduced motion still downloads and shows only the still, drawn without playing.

## Client contract 1.48

| Area | What |
|---|---|
| Cloud sub-agent lane (ADR-0050 decision 4, #1823) | A cloud run's temporary sub-agents (`spawn_agent`) stream as `agent_subagent` frames on the answer's own `execution.node_event` stream: `response_metadata.subagent_v1` is one entry (`started` with `display_name`, `avatar`, `label`, `parent_call_id`; `tool_start`; `tool_end`; `text`; `finished` with `status`; `resumed`). The answer keeps the folded lanes as `metadata.subagents_v1` (`SubAgentLane`), so a reload shows them. The app folds both with `@elitea/client-core/stream` (`foldSubAgentEntry`, `parseSubAgentLanes`) and shows each child's tool calls, then its final answer, in the tool card under "<name> · temporary" (`src/features/chat/subAgentLanes.ts`); its in-between text is web and desktop only for now. A server before 1.48 sends neither, and nothing shows. |

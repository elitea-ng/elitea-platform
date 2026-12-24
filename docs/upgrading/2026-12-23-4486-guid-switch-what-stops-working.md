# The switch to GUIDs: what stops working and what each person must do (#4486, #4487, #4459)

> **Status of this note.** It states what the switch release does after all of its stories are in. The server parts (the `401` for old trigger addresses, the new webhook address, MCP addresses, SIEM schema version 2, SCIM values, the `426` for old clients, the empty audit pages of a project) belong to other stories of the same epic and are not in every build. Read this note again before it is sent, against the release notes of the build you install.

**What changes.** In one maintenance window, every project, chat, agent, pipeline, toolkit, MCP toolkit, skill, agent team and the versions of agents and skills get a GUID as their only identifier, inside and outside the platform. Before the window, numbers work. After it, **an old number works nowhere**: not in an address, an API call, a file or a setting. The API is client contract 2.0. A number gets the same answer as a GUID that does not exist, and no hint, redirect or alias is given.

**Who is affected.** Every administrator, and every person or system that holds an address, an id or a client of the platform. Send this note to all of them before the window is announced. The announcement needs the time of the rehearsal on a copy of your largest database (see [the runbook](/deployment/guid-switch-runbook)).

## What each person must do

| What | What stops working | What to do |
| --- | --- | --- |
| Addresses of pipeline triggers made before the webhook resource | The old address `/api/v2/pipeline_trigger/<project>/<token>` always answers `401`. Calls are refused, and their events are **lost and cannot be recovered**. Old triggers are not copied to a new address. | Before the window: create a webhook for each trigger, copy its address (`/api/v2/hooks/<GUID>`) into the calling system, and check that it works. The webhook list shows when each old address was last called. Webhooks made with the resource need no step. |
| MCP addresses, and tokens bound to them | The address with a project number answers like an unknown project. A token that was bound to it is no longer valid. | Enter the new address in each MCP client and sign in again. |
| Receivers of webhooks that the platform sends | The `project_id` in the event is a GUID, not a number. | Change the receiver to accept a GUID. |
| SIEM receivers | Events have schema version 2. Project, agent and other ids are GUIDs under the same names. | Read version 2. Change every rule and dashboard that filters on a project or agent number. An index that stored a number may need a new mapping. Older events keep their numbers. |
| SCIM and access reviews | The entitlement values contain the project and agent id, so every entitlement has a new value. | Read all entitlements again after the window. An access review shows new entries for old ones. |
| Python SDK and your own scripts | Calls with a number fail with `403` or `404`. A personal token gets no `426`, only these errors. | Update the SDK. Pass ids as strings. Read the new ids from the API. |
| CLI and Pi | The binding file holds a project number. | Update both, then choose the project again. |
| Desktop and mobile apps | An app accepts one contract version. The old version asks for the update or says it does not support the server. The new version starts with an empty local cache and no selected project. | Send local drafts before the window. Update the app on the day of the switch. The new mobile version is approved in both stores and released that day. |
| Bookmarks, links in mails and chats, chat links, tickets | A link with a number opens nothing. | Open the object from the app and save the new link. Use the mapping file (below) to find the new id of an old link. |
| Agent export files that hold numbers | They name objects by their old numbers. | Export again after the window. |
| Paused and running runs | Every open or paused run is ended by the switch with the reason `platform_upgrade`. A paused run is not resumed. Open approvals and waits end with it. | Finish runs before the window. After it, a person starts the ended run again: the chat shows "Run ended by an upgrade". |
| Rules of the security signals | The counters of the rules start from zero, because their keys were made of numbers. A rule that counts over a long time has fewer events to count at first. | Nothing to change. Expect a short period with fewer alerts of the counting rules. |
| Audit pages of a project | The pages start empty at the switch. Older events are not lost: they are in the platform-wide export, with their old numbers. | Use the platform-wide export for events before the switch. The mapping file (below) joins the old numbers in those events to the GUIDs. |
| Agent worker sessions | The sessions of the agent worker are deleted. | Nothing. The next turn builds the session again from the chat messages. |
| Database operators | The database is converted in place. The names of project schemas change from `p_7` to `p_` and 32 hexadecimal digits. | The schema of a project is `p_` and its GUID without hyphens. Look up a number in the mapping file. Update your own queries and monitors. |

## What the operator must do

The switch needs a maintenance window with **all servers stopped**, a snapshot of the main database **and** of the agent-state database, and the command `elitea-migrate switch -confirm-switch -mapping-file <path>`. The runbook has the steps with the exact commands for Helm and compose, the checks, when to stop, and the restore: [GUID switch runbook](/deployment/guid-switch-runbook).

- Before: run the preparation release; check `elitea-migrate -guid-status` ends with `0`; copy the stored objects (`STORAGE_GUID_COPIES: "copy"`, see "Prepare the object store for GUIDs" in the operations guide) and wait until `elitea-main storage-guid-copies` ends with `0`; rehearse on a copy and keep the time of each step; name the public project; tell the people above.
- After the run: keep the **mapping file** (old numbers, GUIDs, and its SHA-256 file) as long as the audit evidence. It lists every object of every project: store it like a backup. The numbers exist nowhere else after the run.
- The old storage objects, vector keys and budget counters stay for 14 days, as the way back. Delete them afterwards, not before.
- The way back before you reopen is the snapshot. After you reopen, only a restore, which loses what was written since.

Nothing in this note needs action until the switch release is announced.

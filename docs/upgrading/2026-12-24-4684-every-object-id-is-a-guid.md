# Client contract 2.0: users, messages and all other objects are GUIDs (#4684, #4685, ADR-0068 Amendment 3)

**What changed.** The first part of contract 2.0 gave projects, chats, agents and toolkits a GUID. Now every other object has one too:
users, participants, messages, folders, buckets, tags, configurations, datasets, runs, memories, notifications, listings, releases,
suspensions, legal holds, outbound webhooks and roles. The names of the fields are the same. The type is `string` with `format: uuid`.
Lists of ids (`users` of a bulk invite, `granted_projects`, `memories_saved`) hold GUIDs. A field with no object is `null` or absent,
never `0`: for example `configuration_id` of an HTTP action rule without a credential.
The `id` of a tool in an agent version is the GUID of the toolkit (the same as `tool_id`). Before, it was the number of the row that
joins the version and the toolkit; that number is no longer in the API.
Releases, change requests, proposals, Marketplace listings and administrator role changes keep their order: the latest release and the
newest listing are the same rows as before the upgrade.
A notification has one id, a GUID, and the push links of the web push messages carry it. The `id` of an event of the notification stream (`/notifications/events/...`) is not a notification id any more: it is the
position of the event in the stream, a number that a client sends back as `Last-Event-ID` or `cursor`, and the notification is in the
event data. The bell lists the same notifications in the same order as before the upgrade.
Buckets and stored objects, connector requests, requests of the moderation queue, the quota of a project, MCP servers and their tools,
suspensions, notification routes of security signals, their responses and reviews have GUIDs, in the API and in the audit
text of the actions that name them. A stored file keeps its key: no file is renamed or copied. A suspension, a connector request or a
review is found by its GUID only; the old number is accepted nowhere.

**One id per object.** An object has one id, and its name is `id`. The second id of the same object is gone from the answers:

- `uuid` of a chat, a message group, a message item, a canvas, a configuration, a model, a provider, a notification, an agent in a list,
  a personal token, a dataset, a dimension, a suite and an evaluation run; `uid` of a message. Read `id`.
- `canvas_uuid` of the canvas presence (read `entity_id`), `conversation_uuid` and `message_uuid` of `forked_from` (read
  `conversation_id` and `message_id`), `uuid` of a removal in a `changes_since` answer, and `conversation_uuid` of the live event
  `conversation_activity` and of the notifications about a workspace that comes back or expires (read `conversation_id`).

**A request names an object once.** An id that is in the address is not in the body any more:

- Send a message: no `project_id` and no `conversation_uuid`. Continue a paused run: the same, and the form for a paused pipeline
  refuses them.
- Regenerate an answer: no `project_id`, `message_id` and `stream_id`. `updated_items` names each item by `id`, not by `uuid`.
- Suspend an agent of a project, and remove a permission of a project: no `project_id`. The administrator routes keep it.
- Set the default version of an agent: no body. Update an agent: `version.application_id` is not needed.

**No placeholder in an address.** Three routes wanted an id that they did not use:

| Before | Now |
| --- | --- |
| `/api/v2/projects/project/default/{any GUID}` | `/api/v2/projects/project/default`. The filter `check_public_role` takes the public project from the query value `public_project_id`. |
| `/api/v2/secrets/secrets/administration/{any GUID}` | `/api/v2/secrets/secrets/administration` |
| `/api/v2/secrets/secret/administration/{any GUID}/{name}` | `/api/v2/secrets/secret/administration/{name}` |

The administration forms of "replace all secrets" and "hide a secret" are gone. They never worked: they answered `501` and `401`.

**Who is affected.** Everybody who calls the API with a user, message, configuration or other id, and everybody who uses the desktop app,
the mobile app, the command line or the Pi extension.

**What to do.** Read the ids again from the API and send them as text. Do not compare ids with `<` or `>` and do not sort by them: use the
time field or the order of the answer. In the administration pages, enter users by the GUID that the Users page shows.
To release a legal hold, type the 8 characters that the row shows, not the whole id. Install the newest
clients (2.0.2 or newer of the command line and of the Pi extension). In a script, read `id` where it read `uuid` or `uid`, and use the new addresses. What stays a number is in the page "Object ids and client contract 2.0".

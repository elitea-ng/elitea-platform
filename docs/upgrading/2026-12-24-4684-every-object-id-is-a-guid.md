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
A notification has one id, a GUID: `id` and `uuid` of a notification hold the same value, and the push links of the web push messages
carry it. The `id` of an event of the notification stream (`/notifications/events/...`) is not a notification id any more: it is the
position of the event in the stream, a number that a client sends back as `Last-Event-ID` or `cursor`, and the notification is in the
event data. The bell lists the same notifications in the same order as before the upgrade.
Buckets and stored objects, connector requests, requests of the moderation queue, the quota of a project, MCP servers and their tools,
suspensions, notification routes of security signals, their responses and reviews have GUIDs, in the API and in the audit
text of the actions that name them. A stored file keeps its key: no file is renamed or copied. A suspension, a connector request or a
review is found by its GUID only; the old number is accepted nowhere.

**Who is affected.** Everybody who calls the API with a user, message, configuration or other id, and everybody who uses the desktop app,
the mobile app, the command line or the Pi extension.

**What to do.** Read the ids again from the API and send them as text. Do not compare ids with `<` or `>` and do not sort by them: use the
time field or the order of the answer. In the administration pages, enter users by the GUID that the Users page shows.
To release a legal hold, type the 8 characters that the row shows, not the whole id. Install the 2.0.0
clients. What stays a number is in the page "Object ids and client contract 2.0".

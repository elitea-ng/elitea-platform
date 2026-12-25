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

**Who is affected.** Everybody who calls the API with a user, message, configuration or other id, and everybody who uses the desktop app,
the mobile app, the command line or the Pi extension.

**What to do.** Read the ids again from the API and send them as text. Do not compare ids with `<` or `>` and do not sort by them: use the
time field or the order of the answer. In the administration pages, enter users by the GUID that the Users page shows.
To release a legal hold, type the 8 characters that the row shows, not the whole id. Install the 2.0.0
clients. What stays a number is in the page "Object ids and client contract 2.0".

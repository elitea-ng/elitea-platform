# API: notifications when a user is added to a chat or a project (#3706, #3707)

**What changed.** elitea-main writes two notification types that only older
releases wrote before:

- `chat_user_added`: another user added the recipient to a conversation,
  through the participants of `createConversation` or through
  `addConversationParticipants`. One row per user who was not a participant
  before. The actor gets none.
- `user_was_added_to_some_project_as_teammate`: another user made the
  recipient a member of a project, through the project invite
  (`POST /admin/users/{mode}/{projectID}`) or a bulk invite pair that made
  them a member. A role added to an existing member and a membership given
  provisionally under an elevation write none. The global invite
  (`/admin/user_invite/administration`) names no project and writes none.

Both rows are written only for a member of the row's project. The meta keys
are documented on `Notification.meta` in `api/openapi/v2.yaml`: `actor`
(`{id, name}`), `conversation_id`, `conversation_name`, `project_id`,
`project_name`, `initiator_name` and `message`. The schema types `actor`,
`conversation_name`, `project_name`, `initiator_name` and `message`; all are
optional, so the change is additive.

**Who is affected.** API clients that list notifications see the two types.
The web, desktop and mobile clients render them. Web push sends neither, as
for mentions.

**What to do.** Nothing. No migration, no configuration.

# Object ids in the worker (ADR-0068)

Projects, chats, agents and pipelines (applications), their versions,
toolkits, skills, skill versions and agent teams are GUIDs. The worker holds
them as the typed ids of `libs/rust/object-ids` from the gRPC edge to the
database. Users, messages, participants, buckets, notifications and grants
stay numbers.

## Form

- Canonical text: lower case, with dashes. Anything else is refused like an
  unknown id. The all-zero GUID is never sent or accepted.
- "No object" is an absent field or an empty string, never `0` or the nil GUID.
- gRPC id fields are strings. JSON documents carry ids as JSON strings, never
  numbers: the application-version envelope, runtime-context answers, claims,
  and the frozen `application`, `version_details`, `tools[].id` and
  `settings.application_id` values.
- The gateway project header carries the GUID text.
- Events carry `project_id`, `chat_project_id` and `toolkit_id` as strings.
- Logs print ids with `%`. Ids are never a metric label.

## Database

Migration `0020_project_guid_columns.sql` of the agent state recreates
`resource_project_id`, `projection_project_id` and `project_id` as `uuid`.
It empties the tables first: sessions are deleted at the switch.

## Text that is hashed or signed

These places hash the GUID text (36 bytes, canonical). Go must write the same
text if it derives the same value.

- Thread ids and activation ids of the checkpointer (`fanout_children.rs`,
  `node_attempts.rs`). Worker only.
- The runtime identity of a sandbox job (`sandbox/ledger*.rs`).
- The run hash of a sandbox grant (`protocol/sandbox_grant.rs`).
- The saved agent definition digest (`agents/session.rs`).
- The manifest root of a code workspace (`sandbox/workspace.rs`).
- Delegation grant keys `toolkit:<guid>` (`protocol/delegation.rs`).
- The digests of scoped and parallel applications.

## Tool names

A provider accepts 64 characters in a tool name, and two GUIDs do not fit. A
saved application is offered as `elitea_agent_<key>`, and its nested toolset as
`elitea_nested_<key>`. The key is the first 12 bytes (24 hex characters) of
SHA-256 over `elitea.application-tool-key.v1\0`, the application GUID text and
the version GUID text.

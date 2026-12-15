# Chat export: `format=zip` with the conversation's attachments (#3748)

**What changed.** `GET /elitea_core/conversation_export/prompt_lib/{project_id}/{conversation_id}`
accepts `format=zip`. The answer (`application/zip`, streamed) holds
`transcript.json` (the `format=json` document, with each message's files under
`attachments`: `name`, `media_type`, `size`, `included`, `path`) and each file
at `attachments/<name>`. Only files in the conversation's own attachment space
that the caller may read are added; any other is listed with `included: false`.
A conversation with more than 200 files or more than 512 MiB of files is
refused with 413 `export_too_large` before anything is sent. `md`, `json` and
the error for an unknown format are unchanged (the message now names `zip`).

The conversation rows of the rail listing (`GET .../conversations/...` grouped
list) carry `has_attachments` (omitted when false). It is read in one extra
query per page of rows. Contract version: see the PR for the number taken.

**Who is affected.** API clients that export conversations; none have to change.
No migration, no setting. The mobile app is unchanged: it shares the transcript
as text.

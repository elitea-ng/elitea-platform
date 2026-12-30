# Indexes for the trigger run checks and the native sign-in sweeper (ADR-0078, #4877)

**What changed.** Three checks that run every minute or for every scheduled or webhook run read the conversations of a project by `source = 'pipeline_trigger'` and by the schedule or trigger that made them, and found no index. The sign-in sweeper for native clients looked for consumed refresh tokens and revoked devices without one. Two migrations add partial indexes, which hold only the rows these queries look for:

| Migration | Table | Index |
| --- | --- | --- |
| tenant 0286 (runs in every project schema that has the table) | `chat_conversations` | `chat_conversations_pipeline_schedule_idx` on `meta ->> 'schedule_id'` and `chat_conversations_pipeline_trigger_idx` on `meta ->> 'trigger_id'`, both `WHERE source = 'pipeline_trigger'` |
| tenant 0286 | `chat_message_group` | `chat_message_group_streaming_idx` on `conversation_id` `WHERE is_streaming` (the overlap check of a schedule looked for streaming rows with no index) |
| shared 0458 | `elitea_auth.native_refresh_tokens` | `native_refresh_tokens_consumed_idx` on `consumed_at` where it is set |
| shared 0458 | `elitea_auth.native_sessions` | `native_sessions_revoked_idx` on `revoked_at` where it is set |

The three checks now write the source as a literal in the SQL, so that the planner can match it to the index.

**How long it blocks.** A plain `CREATE INDEX` reads the whole table once and blocks writes to that table while it builds; reads are not blocked. The migrations run in one transaction, so they cannot use `CONCURRENTLY`. Each file asks for its lock for at most 5 seconds and fails the migration, which you can run again, if a long transaction holds the table. In a project schema the block is on `chat_conversations` and on `chat_message_group`: new messages and turns of that project wait while the indexes build (one table after the other). The build time grows with the number of conversations of the project; as a rough guide, expect seconds for a project with a million conversations and about a minute for ten million (an estimate, not a measurement; the build time of 100,000 conversations is logged by the migration test). The two native sign-in tables are small, and their indexes build in well under a second.

**Who is affected.** Every installation, at the upgrade. If a project holds a very large number of conversations, run the upgrade in a quiet hour.

**What to do.** Nothing. To avoid the block on a very large project, create the two indexes yourself first with `CREATE INDEX CONCURRENTLY IF NOT EXISTS` and the same names and definitions; the migration then finds them and does nothing.

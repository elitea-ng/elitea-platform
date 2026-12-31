# Indexes for the trigger run checks and the native sign-in sweeper (ADR-0078, #4877)

**What changed.** Three checks that run every minute or for every scheduled or webhook run read the conversations of a project by `source = 'pipeline_trigger'` and by the schedule or trigger that made them, and found no index. The sign-in sweeper for native clients looked for consumed refresh tokens and revoked devices without one. Three migrations add partial indexes, which hold only the rows these queries look for:

| Migration | Table | Index |
| --- | --- | --- |
| tenant 0286 (runs in every project schema that has the table) | `chat_conversations` | `chat_conversations_pipeline_schedule_idx` on `meta ->> 'schedule_id'` and `chat_conversations_pipeline_trigger_idx` on `meta ->> 'trigger_id'`, both `WHERE source = 'pipeline_trigger'` |
| tenant 0286 | `chat_message_group` | `chat_message_group_streaming_idx` on `conversation_id` `WHERE is_streaming` (the overlap check of a schedule looked for streaming rows with no index) |
| shared 0458 | `elitea_auth.native_refresh_tokens` | `native_refresh_tokens_consumed_idx` on `consumed_at` where it is set |
| shared 0459 (a file of its own, so the lock of one table is not held while the other index builds) | `elitea_auth.native_sessions` | `native_sessions_revoked_idx` on `revoked_at` where it is set |

The three checks now write the source as a literal in the SQL, so that the planner can match it to the index.

**How long it blocks.** A plain `CREATE INDEX` reads the whole table once and blocks writes to that table while it builds; reads are not blocked. The migrations run in one transaction per file, so they cannot use `CONCURRENTLY`. Each file asks for its lock for at most 5 seconds and fails the migration, which you can run again, if a long transaction holds the table. In a project schema the block is on `chat_message_group`, the larger table (it holds every answer of every conversation), and on `chat_conversations`: new messages and turns of that project wait while the indexes build, one table after the other. The time is set by the number of message groups of the project, not of conversations. The streaming index is partial and holds a handful of rows, but the build still reads the whole table; the build time on 100,000 message groups is logged by the migration test, and you should expect about ten times that for a million and a hundred times for ten million (an estimate, not a measurement at that size). The native sign-in tables are small, and their indexes build in well under a second.

An index that an interrupted `CREATE INDEX CONCURRENTLY` left INVALID is dropped and built again by these migrations, so it never stays unusable.

**Who is affected.** Every installation, at the upgrade. If a project holds a very large number of conversations, run the upgrade in a quiet hour.

**What to do.** Nothing. To avoid the block on a very large project, create the indexes yourself first with `CREATE INDEX CONCURRENTLY IF NOT EXISTS` and the same names and definitions; the migration then finds them and does nothing.

# Chat answers record their agent version, and two tables prepare monitoring of chat traffic

What changed: two tenant migrations run on upgrade (ADR-0040 Amendment 1, issue 4131). Migration 0264 adds the columns `answering_version_id` and `answering_release_id` to `chat_message_group`. From the upgrade on, the admission of a chat turn writes the agent version, and the release id for a published release, on the response of that turn. A regeneration writes them again. Migration 0265 adds the tables `monitoring_runs` and `monitoring_turn_results`. They are empty. Nothing reads real chats in this release: the consent, the platform switch and the routes do not exist yet.

Who is affected: operators. Every tenant schema gets the new columns and tables. Turns written before the upgrade keep empty columns and never count for monitoring.

What to do: nothing. Run the upgrade as usual. The migrations only add. Migration 0264 builds one index on `chat_message_group`, which blocks writes to that table for the time of the build. Upgrade a tenant with a very large chat history at a quiet time.

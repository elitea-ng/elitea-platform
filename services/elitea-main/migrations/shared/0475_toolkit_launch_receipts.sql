-- 0475_toolkit_launch_receipts.sql — a receipt of a delegated launch can name a
-- toolkit (ADR-0080, issue 5041).
--
-- 0440 allows the kinds agent and pipeline in an unnamed check of the column,
-- which PostgreSQL names execution_delegated_launches_kind_check. A toolkit that
-- a chat starts has a receipt of the kind toolkit, with ids derived from it.
--
-- LOCKS. Both ALTERs take ACCESS EXCLUSIVE on execution_delegated_launches until
-- this file commits. The new check allows every row that the old one allowed, so
-- VALIDATE only reads the table, a few hundred bytes for each launch.
-- lock_timeout bounds the wait, and the runner repeats a run that hit it.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

ALTER TABLE elitea_runtime.execution_delegated_launches
    DROP CONSTRAINT IF EXISTS execution_delegated_launches_kind_check;
ALTER TABLE elitea_runtime.execution_delegated_launches
    ADD CONSTRAINT execution_delegated_launches_kind_check
        CHECK (kind IN ('agent', 'pipeline', 'toolkit')) NOT VALID;
ALTER TABLE elitea_runtime.execution_delegated_launches
    VALIDATE CONSTRAINT execution_delegated_launches_kind_check;

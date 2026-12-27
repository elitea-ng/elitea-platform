-- 0440_execution_delegated_launches.sql — immutable Main-owned receipts for
-- dynamically admitted Orchestrator Stage 3 delegated launches (Track D1a).
--
-- Backs the distinct `orchestrator_launch` saved-child scope family without
-- weakening static `SavedChildEdge` validation for `agent_native`. Every row
-- records server-derived depth/ancestors, the atomically captured frozen
-- definition digest, pinned grant digest, operator/grant allowed purposes,
-- claim/lease binding, and canonical call lineage.
--
-- Column types use uuid directly for all ADR-0068 object identifiers so this
-- table adds zero numeric IDs and applies identically before and after the
-- GUID switch. There is no FK to execution_captured_definitions because that
-- table's pre-switch schema uses integer columns until guidswitch runs.
--
-- LOCKS. The foreign key to elitea_runtime.execution_jobs takes SHARE ROW
-- EXCLUSIVE on that table until this file commits. The new table is empty, so
-- the hold is milliseconds; lock_timeout bounds the wait so that a long
-- transaction on execution_jobs cannot queue the workers' writes behind this
-- file, and the runner repeats a run that hit it.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

CREATE TABLE IF NOT EXISTS elitea_runtime.execution_delegated_launches (
    execution_id          text        NOT NULL,
    generation            bigint      NOT NULL CHECK (generation > 0),
    launch_id             text        NOT NULL CHECK (launch_id ~ '^[0-9a-f]{64}$'),
    digest_sha256         text        NOT NULL CHECK (digest_sha256 ~ '^[0-9a-f]{64}$'),
    parent_launch_id      text        CHECK (parent_launch_id IS NULL OR parent_launch_id ~ '^[0-9a-f]{64}$'),
    resource_project_id   uuid        NOT NULL,
    projection_project_id uuid        NOT NULL,
    actor_id              uuid        NOT NULL,
    root_input_sha256     text        NOT NULL CHECK (root_input_sha256 ~ '^[0-9a-f]{64}$'),
    application_id        uuid        NOT NULL,
    version_id            uuid        NOT NULL,
    kind                  text        NOT NULL CHECK (kind IN ('agent', 'pipeline')),
    depth                 smallint    NOT NULL CHECK (depth BETWEEN 1 AND 6),
    ancestor_ids          uuid[]      NOT NULL DEFAULT '{}'::uuid[] CHECK (cardinality(ancestor_ids) <= 6),
    definition_sha256     text        NOT NULL CHECK (definition_sha256 ~ '^[0-9a-f]{64}$'),
    grant_digest          text        NOT NULL DEFAULT '' CHECK (grant_digest = '' OR grant_digest ~ '^[0-9a-f]{64}$'),
    allowed_purposes      text[]      NOT NULL DEFAULT '{}'::text[]
        CHECK (cardinality(allowed_purposes) <= 6
            AND allowed_purposes <@ ARRAY[
                'nested_http',
                'nested_db',
                'code_debug',
                'code_recovery',
                'code_workspace',
                'platform_broker'
            ]::text[]),
    budget_epoch          bigint      NOT NULL CHECK (budget_epoch >= 1),
    call_id               text        NOT NULL CHECK (octet_length(call_id) BETWEEN 1 AND 1024),
    batch_event_id        text        NOT NULL CHECK (octet_length(batch_event_id) BETWEEN 1 AND 1024),
    ordinal               integer     NOT NULL CHECK (ordinal BETWEEN 1 AND 64),
    arguments_sha256      text        NOT NULL CHECK (arguments_sha256 ~ '^[0-9a-f]{64}$'),
    state                 text        NOT NULL DEFAULT 'admitted' CHECK (state IN ('admitted', 'revoked')),
    admitted_claim_id     text        NOT NULL CHECK (octet_length(admitted_claim_id) BETWEEN 1 AND 256),
    admitted_lease_epoch  bigint      NOT NULL CHECK (admitted_lease_epoch >= 1),
    admitted_at           timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT execution_delegated_launches_no_self_parent
        CHECK (parent_launch_id IS NULL OR parent_launch_id <> launch_id),
    CONSTRAINT execution_delegated_launches_depth_ancestors
        CHECK ((parent_launch_id IS NULL AND depth = 1 AND cardinality(ancestor_ids) = 0)
            OR (parent_launch_id IS NOT NULL AND depth >= 2 AND cardinality(ancestor_ids) = depth - 1)),
    CONSTRAINT execution_delegated_launches_no_cycle
        CHECK (NOT (application_id = ANY (ancestor_ids))),
    PRIMARY KEY (execution_id, generation, launch_id),
    UNIQUE (execution_id, generation, launch_id, digest_sha256),
    UNIQUE (execution_id, generation, call_id, batch_event_id, ordinal),
    FOREIGN KEY (execution_id, generation)
        REFERENCES elitea_runtime.execution_jobs (execution_id, generation),
    FOREIGN KEY (execution_id, generation, parent_launch_id)
        REFERENCES elitea_runtime.execution_delegated_launches (execution_id, generation, launch_id)
);

CREATE INDEX IF NOT EXISTS execution_delegated_launches_parent_idx
    ON elitea_runtime.execution_delegated_launches (execution_id, generation, parent_launch_id)
    WHERE parent_launch_id IS NOT NULL;

CREATE OR REPLACE FUNCTION elitea_runtime.execution_delegated_launches_immutable()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF (to_jsonb(NEW) - 'state') IS DISTINCT FROM (to_jsonb(OLD) - 'state') THEN
        RAISE EXCEPTION 'execution_delegated_launches receipt columns are immutable'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.state = 'revoked' AND NEW.state <> 'revoked' THEN
        RAISE EXCEPTION 'revoked delegated launch receipts cannot be re-admitted'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS execution_delegated_launches_immutable_trg
    ON elitea_runtime.execution_delegated_launches;
CREATE TRIGGER execution_delegated_launches_immutable_trg
    BEFORE UPDATE ON elitea_runtime.execution_delegated_launches
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.execution_delegated_launches_immutable();

-- 0401_scheduled_evaluations.sql — the scheduled evaluation of an agent's
-- default version (issue 4162).
--
--   elitea_lifecycle.scheduled_evaluations
--       One row per agent that has a gate suite with a re-evaluation period.
--       It is the scheduler's memory and its claim, not evidence: nothing of
--       it is a gate, and no change request, certification or publish reads
--       it. The scores are ordinary runs of the tenant's eval_runs.
--
--       checked_at        when the scheduler last looked at the agent. A pass
--                         looks at the oldest first.
--       seen_*            the default version and the digest of its
--                         instructions and model as last seen, and since
--                         when. A new or changed version starts no run before
--                         it stays the same for the quiet period.
--       attempt           counts the attempts. A claim is an UPDATE that
--                         names the attempt it read, so of two replicas one
--                         wins. It also fences the writes that follow.
--       attempt_*         the last attempt: its registered reason code, its
--                         start and its end. Started and not ended = it holds
--                         one of the bounded slots.
--       refusal_code      the registered code of an attempt that started no
--                         run, NULL otherwise.
--       run_ids           the evaluation runs of the last attempt.
--                         A run also carries a uuid made from the attempt, so
--                         a run that a stopped process did not record is found.
--       scored_*          the version and digest that the last scheduled run
--                         measured.
--       suite_scores      for that version, when each suite was scored:
--                         {dataset id: time}. Each suite has its own period.
--
-- Ids are per tenant schema, so the key carries tenant_project_id. There is no
-- foreign key, as in 0203. No permission. Additive and idempotent. No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE TABLE IF NOT EXISTS elitea_lifecycle.scheduled_evaluations (
    tenant_project_id  bigint NOT NULL CHECK (tenant_project_id > 0),
    application_id     bigint NOT NULL CHECK (application_id > 0),
    checked_at         timestamptz,
    seen_version_id    bigint,
    seen_digest        bytea CHECK (seen_digest IS NULL OR length(seen_digest) = 32),
    seen_since         timestamptz,
    attempt            bigint NOT NULL DEFAULT 0 CHECK (attempt >= 0),
    attempt_reason     text,
    attempt_started_at timestamptz,
    attempt_ended_at   timestamptz,
    refusal_code       text,
    run_ids            bigint[] NOT NULL DEFAULT '{}',
    scored_version_id  bigint,
    scored_digest      bytea CHECK (scored_digest IS NULL OR length(scored_digest) = 32),
    suite_scores       jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(suite_scores) = 'object'),
    PRIMARY KEY (tenant_project_id, application_id),
    CONSTRAINT scheduled_evaluations_attempt_complete
        CHECK ((attempt = 0) = (attempt_started_at IS NULL)
               AND (attempt = 0) = (attempt_reason IS NULL)),
    CONSTRAINT scheduled_evaluations_refusal_ended
        CHECK (refusal_code IS NULL OR attempt_ended_at IS NOT NULL),
    CONSTRAINT scheduled_evaluations_scored_complete
        CHECK ((scored_version_id IS NULL) = (scored_digest IS NULL)
               AND (scored_version_id IS NULL) = (suite_scores = '{}'::jsonb))
);

CREATE INDEX IF NOT EXISTS scheduled_evaluations_open
    ON elitea_lifecycle.scheduled_evaluations (attempt_started_at)
    WHERE attempt_started_at IS NOT NULL AND attempt_ended_at IS NULL;

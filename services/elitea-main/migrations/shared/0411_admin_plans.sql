-- 0411_admin_plans.sql — the plan store of agentic administration (ADR-0064
-- section 5 "Plan, then apply" and "Plan retention", section 11 "Partial
-- applies", "Rate limits" and "Upgrade and rollback"; story M1.1, issue 3820).
--
-- Every change that an agent prepares for an administrator is a PLAN first and
-- is applied once. Admin handlers own their transactions and some call outside
-- systems, so a plan is a sequence of steps, not one transaction: these tables
-- make a lost apply safe to re-enter and keep what happened after the plan's
-- payload is gone.
--
--   elitea_auth.admin_plans
--       One row per plan, and the REDACTED PLAN RECORD that outlives it: the
--       person, the client and the grant it was made under, the steps with
--       their entries, dangers and `console_only` marks, the redacted diff,
--       the fingerprints of staged values, the state, the receipts' summary and
--       the outcome. No payload column and no value of any step's input is in
--       it, so it can be kept for as long as the audit rows that name its id
--       (centry.audit_events.plan_id).
--
--       standing_hash  hash of the person's standing administration set (roles
--                      and permissions, cut to the grant's scopes) when the
--                      plan was made. grant_hash is the same for the OAuth
--                      grant (the device session). Both are read again at
--                      show, at apply and before each step; a mismatch expires
--                      the plan. This check is the invalidation: no hook of a
--                      role change, a suspension or a revocation is needed.
--       fingerprint    the idempotency key of a plan tool: the same input on
--                      the same state by the same grant is the same plan, so
--                      one open plan holds a fingerprint (partial unique index).
--       lease_id, lease_until, apply_attempts, apply_started_at
--                      one apply at a time. A lease that ran out is taken over
--                      by the next apply, which skips every step with a
--                      receipt. apply_started_at is set once, when the plan
--                      first leaves `ready`; the applies-per-hour limit counts
--                      it.
--       outcome, outcome_code
--                      how the plan ended; the code is a registered fault code
--                      or a closed word, never the text of an error.
--       result         what the first apply answered (step, kind, state, the
--                      created or changed id): a second apply of an `applied`
--                      plan returns it and changes nothing.
--
--   elitea_auth.admin_plan_payloads
--       The step inputs, the per-step state hashes and the full diff of an
--       OPEN plan. Deleted when the plan is applied, fails, expires or is
--       discarded, in the same transaction that closes it; a plan that ran out
--       of time is closed by the next call that sees it, by every plan write,
--       and by the scheduler.
--
--   elitea_auth.admin_plan_receipts
--       One row per step that started: `started` before the step runs (written
--       under the lease, so two servers cannot both start a step), `committed`
--       with the created or changed id and the trace id of the step's audit
--       row once it committed, `failed` with a registered code when it did not.
--       A `started` receipt that is not finished by the lease that wrote it is
--       an outcome nobody knows (a crash between a committed step and its
--       receipt): the plan stops, `partially_applied`, and the step does not
--       run again. At most once, never twice.
--
-- A plan row is removed by the audit retention sweep of elitea-scheduler, and
-- only when no audit row names it and no active legal hold names its person.
-- The receipts go with it.
--
-- centry.audit_events.plan_id has no index of its own until this file (below,
-- on a table that is not large): the sweep asks, for each closed plan, whether
-- an audit row still names it.
--
-- Additive and idempotent. A downgrade leaves the tables unused. No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_auth;

CREATE TABLE IF NOT EXISTS elitea_auth.admin_plans (
    id               text        PRIMARY KEY CHECK (id ~ '^pl_[0-9a-f]{32}$'),
    person_id        bigint      NOT NULL CHECK (person_id > 0),
    client_id        text        NOT NULL CHECK (length(client_id) BETWEEN 1 AND 128),
    -- The auth_core__token anchor of the grant (the native device session), as
    -- text, and the scopes it was granted: what the standing set is cut to.
    token_id         text        NOT NULL CHECK (length(token_id) BETWEEN 1 AND 64),
    scopes           text[]      NOT NULL DEFAULT '{}',
    credential_kind  text        NOT NULL CHECK (credential_kind IN ('mcp', 'run')),
    tool             text        NOT NULL CHECK (length(tool) BETWEEN 1 AND 128),
    fingerprint      text        NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
    state            text        NOT NULL CHECK (state IN
        ('pending_slots', 'ready', 'applying', 'applied', 'partially_applied', 'failed', 'discarded', 'expired')),
    -- none | access | dangerous | critical: the confirmation the plan needs.
    level            text        NOT NULL CHECK (level IN ('none', 'access', 'dangerous', 'critical')),
    console_only     boolean     NOT NULL DEFAULT false,
    summary          text        NOT NULL DEFAULT '' CHECK (length(summary) <= 2000),
    steps            jsonb       NOT NULL CHECK (jsonb_typeof(steps) = 'array' AND jsonb_array_length(steps) BETWEEN 1 AND 50),
    redacted_diff    jsonb       NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(redacted_diff) = 'array'),
    fingerprints     jsonb       NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(fingerprints) = 'object'),
    standing_hash    text        NOT NULL CHECK (standing_hash ~ '^[0-9a-f]{64}$'),
    grant_hash       text        NOT NULL CHECK (grant_hash ~ '^[0-9a-f]{64}$'),
    created_at       timestamptz NOT NULL DEFAULT now(),
    expires_at       timestamptz NOT NULL,
    lease_id         uuid,
    lease_until      timestamptz,
    apply_attempts   integer     NOT NULL DEFAULT 0 CHECK (apply_attempts >= 0),
    apply_started_at timestamptz,
    closed_at        timestamptz,
    outcome          text        CHECK (outcome IN ('applied', 'partially_applied', 'failed', 'discarded', 'expired')),
    outcome_code     text        CHECK (outcome_code IS NULL OR length(outcome_code) <= 128),
    result           jsonb       CHECK (result IS NULL OR jsonb_typeof(result) = 'object'),
    CONSTRAINT admin_plans_expiry_after_creation CHECK (expires_at > created_at),
    CONSTRAINT admin_plans_lease_pair CHECK ((lease_id IS NULL) = (lease_until IS NULL)),
    -- A closed plan has an outcome that is its state, and an open one has none.
    CONSTRAINT admin_plans_closed_consistent CHECK (
        (state IN ('pending_slots', 'ready', 'applying') AND closed_at IS NULL AND outcome IS NULL)
        OR (state NOT IN ('pending_slots', 'ready', 'applying') AND closed_at IS NOT NULL AND outcome = state)),
    -- Only an applying plan holds a lease.
    CONSTRAINT admin_plans_lease_only_while_applying CHECK (state = 'applying' OR lease_id IS NULL)
);

-- One open plan for one fingerprint of one person and client: the idempotency
-- of the plan tools, enforced by the database and not only by a read before
-- the insert.
CREATE UNIQUE INDEX IF NOT EXISTS admin_plans_open_fingerprint_uq
    ON elitea_auth.admin_plans (person_id, client_id, fingerprint)
    WHERE state IN ('pending_slots', 'ready', 'applying');

-- The caps and the plans-per-hour limit count by person.
CREATE INDEX IF NOT EXISTS admin_plans_person_created_idx
    ON elitea_auth.admin_plans (person_id, client_id, created_at DESC);
CREATE INDEX IF NOT EXISTS admin_plans_person_applied_idx
    ON elitea_auth.admin_plans (person_id, client_id, apply_started_at DESC)
    WHERE apply_started_at IS NOT NULL;
-- The open plans: the deployment cap, the kill switch and the expiry sweep.
CREATE INDEX IF NOT EXISTS admin_plans_open_idx
    ON elitea_auth.admin_plans (expires_at)
    WHERE state IN ('pending_slots', 'ready', 'applying');
-- The retention sweep reads the closed plans, oldest first.
CREATE INDEX IF NOT EXISTS admin_plans_closed_idx
    ON elitea_auth.admin_plans (closed_at)
    WHERE closed_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS elitea_auth.admin_plan_payloads (
    plan_id text   PRIMARY KEY REFERENCES elitea_auth.admin_plans (id) ON DELETE CASCADE,
    -- [{index, params, state_hash, depends_on_earlier}]
    steps   jsonb  NOT NULL CHECK (jsonb_typeof(steps) = 'array'),
    -- The diff as the person reads it on the plan page. A field of a secret is
    -- never a value here: its fingerprint stands for it.
    diff    jsonb  NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(diff) = 'array')
);

CREATE TABLE IF NOT EXISTS elitea_auth.admin_plan_receipts (
    plan_id      text        NOT NULL REFERENCES elitea_auth.admin_plans (id) ON DELETE CASCADE,
    step_index   integer     NOT NULL CHECK (step_index >= 0),
    status       text        NOT NULL CHECK (status IN ('started', 'committed', 'failed')),
    -- The lease the step started under.
    lease_id     uuid        NOT NULL,
    -- The id the step created or changed, "" when it names none.
    created_id   text        NOT NULL DEFAULT '' CHECK (length(created_id) <= 128),
    -- The trace id of the step's audit row (centry.audit_events.trace_id).
    audit_ref    text        NOT NULL DEFAULT '' CHECK (length(audit_ref) <= 64),
    error_code   text        NOT NULL DEFAULT '' CHECK (length(error_code) <= 128),
    started_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz,
    PRIMARY KEY (plan_id, step_index),
    CONSTRAINT admin_plan_receipts_finished CHECK ((status = 'started') = (finished_at IS NULL))
);

-- centry.audit_events.plan_id names a plan on every row an agent's plan step
-- or plan call wrote (shared 0399). The partial index is small: most rows have
-- none. But a plain CREATE INDEX reads the whole table under a SHARE lock that
-- blocks every audit insert for the scan, and the audit recorder drops events
-- when its queue fills, so on a large table it is not built here (the ledgered
-- runner applies a file in one transaction: CONCURRENTLY is impossible; see
-- 0206 and 0365). Below 256 MB the build takes seconds and is made, with
-- lock_timeout bounding the wait for the writers that hold the table. Above it
-- the file only says so: the retention sweep of elitea-scheduler deletes no plan
-- record while the index is missing (it would have to scan the audit table for
-- each record) and says so in its log, and an operator builds it, outside any
-- transaction and without blocking a write:
--
--   CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_plan_id_idx
--       ON centry.audit_events (plan_id) WHERE plan_id IS NOT NULL;
--
-- A plan record is kept longer than its audit rows meanwhile, never shorter.
DO $$
BEGIN
IF to_regclass('centry.audit_events') IS NULL THEN
    RAISE NOTICE '0411: centry.audit_events absent, no plan_id index';
    RETURN;
END IF;
IF NOT EXISTS (SELECT 1 FROM information_schema.columns
                WHERE table_schema = 'centry' AND table_name = 'audit_events' AND column_name = 'plan_id') THEN
    RAISE NOTICE '0411: centry.audit_events has no plan_id column, no index';
    RETURN;
END IF;
IF to_regclass('centry.audit_events_plan_id_idx') IS NOT NULL THEN
    RETURN;
END IF;
IF pg_total_relation_size('centry.audit_events') > 268435456 THEN
    RAISE WARNING '0411: centry.audit_events is large; the plan_id index is not built here. Build it with CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_plan_id_idx ON centry.audit_events (plan_id) WHERE plan_id IS NOT NULL; plan records are not deleted until it exists';
    RETURN;
END IF;
PERFORM set_config('lock_timeout', '10s', true);
CREATE INDEX IF NOT EXISTS audit_events_plan_id_idx
    ON centry.audit_events (plan_id) WHERE plan_id IS NOT NULL;
END
$$;

COMMENT ON TABLE elitea_auth.admin_plans IS
    'ADR-0064 M1.1: a plan of agentic administration and, once closed, its redacted record. No input value of any step.';
COMMENT ON TABLE elitea_auth.admin_plan_payloads IS
    'ADR-0064 M1.1: the inputs of an open plan. Deleted in the transaction that closes the plan.';
COMMENT ON TABLE elitea_auth.admin_plan_receipts IS
    'ADR-0064 M1.1: one row per step that started. A started row that nobody finished is an unknown outcome: the step is not run again.';

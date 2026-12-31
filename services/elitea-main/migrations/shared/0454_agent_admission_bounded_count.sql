-- 0454_agent_admission_bounded_count.sql — the admission guard counts up to the
-- limit and stops (ADR-0074, issue 4840).
--
-- guard_agent_admission_reservation() (shared/0126) counts every active job of
-- the capability and every unmaterialized reservation on each start, while it
-- holds the capability's policy row. At a limit of 4096 that is up to 8192 index
-- entries read per start, one start at a time. The decision only needs to know
-- whether the two counts together reach the limit, so each count now reads at
-- most `persisted_max` rows (a LIMIT inside the subquery): one count reaching
-- the limit already decides, and the sum of two counts that each stop at the
-- limit reaches the limit exactly when the true sum does. A start below the limit
-- reads the same rows as before; a start at the limit reads at most
-- 2 x limit rows instead of everything.
--
-- Nothing else changes: the lock on the policy row is taken first, the replay
-- fast path returns before the cap is read, E9650, E9651 and E9652 are raised
-- under the same conditions, and both counts stay in ONE statement (see the
-- comment in the function: two statements would let the materialize commit
-- fall between them and admit one start over the limit).
--
-- LOCKS. CREATE OR REPLACE FUNCTION takes no lock on the reservations table
-- and no ACCESS EXCLUSIVE lock at all; the trigger keeps pointing at the
-- function by name. lock_timeout bounds the catalogue lock the replace takes
-- on the function row. The statement finishes in milliseconds.

SET LOCAL lock_timeout = '10s';

CREATE OR REPLACE FUNCTION elitea_runtime.guard_agent_admission_reservation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    persisted_max bigint;
    slot_count    bigint;
BEGIN
    -- Serialize on the capability policy row. Take the lock BEFORE the replay
    -- check so a same-key retry sees every reservation that committed while it
    -- waited; without this a retry racing the original at a full cap would fall
    -- through to the cap check and surface as a false E9652.
    SELECT max_outstanding
    INTO persisted_max
    FROM elitea_runtime.execution_admission_policies
    WHERE capability_id = NEW.capability_id
    FOR UPDATE;

    IF persisted_max IS NULL THEN
        RAISE EXCEPTION 'agent admission policy missing for capability %', NEW.capability_id
            USING ERRCODE = 'E9650';
    END IF;

    -- Replay fast path: an identical (capability, scope, key) reservation is
    -- already present. Skip the guard; the caller's ON CONFLICT DO NOTHING
    -- drops this row and the start re-enters the materialize path.
    IF EXISTS (
        SELECT 1
        FROM elitea_runtime.agent_admission_reservations
        WHERE capability_id = NEW.capability_id
          AND idempotency_scope = NEW.idempotency_scope
          AND idempotency_key = NEW.idempotency_key
    ) THEN
        RETURN NEW;
    END IF;

    -- Fail closed when the persisted ceiling differs from the configured one.
    IF persisted_max <> NEW.configured_max THEN
        RAISE EXCEPTION 'agent admission policy mismatch: persisted % configured %',
            persisted_max, NEW.configured_max
            USING ERRCODE = 'E9651';
    END IF;

    -- Cap: durable active executions plus unmaterialized reservations, each
    -- counted up to the limit only (see the header). Both counts MUST run in
    -- one statement. This function is VOLATILE, so under READ COMMITTED every
    -- statement takes its own snapshot; materialize commits without the policy
    -- lock and flips a reservation to materialized in the same commit that
    -- inserts the job. With two statements that commit can land between them
    -- and the in-flight start is counted zero times (job not yet visible,
    -- reservation already materialized), admitting one start over the cap.
    -- One statement sees the commit either fully or not at all.
    SELECT (
        SELECT count(*) FROM (
            SELECT 1
            FROM elitea_runtime.execution_jobs
            WHERE capability_id = NEW.capability_id
              AND state IN ('PENDING', 'DISPATCHED', 'CLAIMED', 'RUNNING', 'SETTLING')
            LIMIT persisted_max
        ) AS active_jobs
    ) + (
        SELECT count(*) FROM (
            SELECT 1
            FROM elitea_runtime.agent_admission_reservations
            WHERE capability_id = NEW.capability_id
              AND materialized_at IS NULL
            LIMIT persisted_max
        ) AS open_reservations
    )
    INTO slot_count;

    IF slot_count >= persisted_max THEN
        RAISE EXCEPTION 'agent admission capacity exhausted for capability %', NEW.capability_id
            USING ERRCODE = 'E9652';
    END IF;

    RETURN NEW;
END;
$$;

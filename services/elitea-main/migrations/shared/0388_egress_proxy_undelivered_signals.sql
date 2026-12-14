-- 0388_egress_proxy_undelivered_signals.sql — the egress proxy's per-process
-- count of refusal signals it could not deliver to elitea-main, so that Main
-- raises platform.signal_dropped for them once (ADR-0058 section 3, issue
-- 3648; the pattern of 0307 for the gateway).
--
-- Each proxy process reports, over EgressAuditService.ReportUndeliveredSignals
-- on Main's private mTLS control listener, its CUMULATIVE count per signal
-- type of the signals it could not deliver: a full queue, a ReportSignals
-- call that failed every attempt, a queue shutdown could not drain. The
-- process id is the pod name and a random suffix minted at process start,
-- so a restarted container is a new row and a count never goes down within
-- one row.
--
-- The Main replica that receives a report, in one transaction: upserts the
-- row (undelivered_count only moves up), locks it, raises one
-- platform.signal_dropped per type with the count since observed_count,
-- labelled with the type and never the process id, and writes observed_count.
-- The event id is derived from the process, the type and the new cumulative
-- count, so another Main replica, a retried report or a restart of Main
-- raises nothing twice (ingest is idempotent on the event id). A row not
-- reported for a day is deleted once fully observed; the proxy reports at
-- least hourly, and a row it has to create again starts at the counts Main
-- last acknowledged to it.
--
-- New table only, primary key only. No permission. Idempotent. No
-- BEGIN/COMMIT: the ledgered runner wraps each file.
CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.egress_proxy_undelivered_signals (
    process_id        text        NOT NULL CHECK (length(process_id) BETWEEN 1 AND 128),
    signal_type       text        NOT NULL CHECK (length(signal_type) BETWEEN 1 AND 128),
    undelivered_count bigint      NOT NULL CHECK (undelivered_count >= 0),
    observed_count    bigint      NOT NULL DEFAULT 0 CHECK (observed_count >= 0),
    updated_at        timestamptz NOT NULL,
    PRIMARY KEY (process_id, signal_type)
);

COMMENT ON TABLE elitea_runtime.egress_proxy_undelivered_signals IS
    'ADR-0058 #3648: per egress proxy process and signal type, the cumulative count of refusal signals never delivered to elitea-main; observed_count is what Main has raised as platform.signal_dropped.';

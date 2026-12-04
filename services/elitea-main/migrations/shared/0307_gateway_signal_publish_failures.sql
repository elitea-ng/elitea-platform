-- 0307_gateway_signal_publish_failures.sql — the gateway's per-replica count
-- of security signals it could not publish, so that elitea-main can raise
-- platform.signal_dropped for the gateway signal types that have no table
-- backstop (ADR-0058 section 4, story E1.10c, issue 2651).
--
-- Each gateway replica upserts one row per signal type on a timer with its
-- CUMULATIVE count of signals of that type that were never published: a
-- publish the stream refused or that failed, and a signal dropped before it
-- (a full buffer, a stop, a signal that failed its grammar). The replica id
-- names one process (the pod name and a random suffix minted at start), so a
-- restart is a new row and a count never goes down within one row unless a
-- replica id is reused.
--
-- elitea-main reads the table on one replica at a time (an advisory lock),
-- raises one platform.signal_dropped per type with the count since its last
-- observation for content.provider_refusal, access.authn_failed and
-- egress.host_refused only, and writes that observation into the row
-- (observed_count, episode): the gateway's upsert never touches those two
-- columns of an existing row. A row not updated for a day is deleted by
-- elitea-main once fully observed; a replica that writes again creates it
-- with observed_count at the count of its last successful write.
--
-- A table and not the gateway status route: GovernanceStatus answers from one
-- random pod of a Service, the counter is per replica; a table keyed by
-- replica sums correctly and survives a restart of elitea-main.
--
-- New table only, primary key only, no index on any other table.
-- No BEGIN/COMMIT: the ledgered runner wraps each file.
CREATE TABLE IF NOT EXISTS gateway.security_signal_publish_failures (
    replica_id     text        NOT NULL CHECK (length(replica_id) BETWEEN 1 AND 128),
    signal_type    text        NOT NULL CHECK (length(signal_type) BETWEEN 1 AND 128),
    failed_count   bigint      NOT NULL CHECK (failed_count >= 0),
    updated_at     timestamptz NOT NULL,
    observed_count bigint      NOT NULL DEFAULT 0 CHECK (observed_count >= 0),
    episode        integer     NOT NULL DEFAULT 1 CHECK (episode >= 1),
    PRIMARY KEY (replica_id, signal_type)
);

COMMENT ON TABLE gateway.security_signal_publish_failures IS
    'ADR-0058 E1.10c: per gateway replica and signal type, the cumulative count of security signals never published (gateway upsert); observed_count and episode are elitea-main''s last observation for platform.signal_dropped.';

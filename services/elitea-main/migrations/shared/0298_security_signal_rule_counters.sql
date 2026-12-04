-- 0298_security_signal_rule_counters.sql — the rule counters and the rule
-- fires of the security signal rule evaluator (ADR-0058 decisions 4 and 5,
-- story E1.14a, issue 2355).
--
--   elitea_runtime.security_signal_counters
--       One row per (rule, group, member): a rule counts DISTINCT members
--       (runs, projects, targets), never signals, so ten signals of one run
--       are one row. group_key is the hex SHA-256 of the canonical group key
--       (a subject or target surrogate, an author surrogate, a provenance,
--       a keyed content digest, a keyed client key digest or none): it is
--       bounded and names no person in clear. member_id is a run id or a
--       project id. project_id is the owning project of the member's newest
--       signal (0 is the platform partition), so a derived signal knows
--       whether its members span projects. first_seen and last_seen are
--       Main's ingest clock; event_id is the member's newest contributing
--       signal. Replicas share the rows through INSERT ... ON CONFLICT: no
--       count lives in memory.
--
--   elitea_runtime.security_signal_rule_fires
--       One row per (rule, fire group, aligned window start): the key that
--       makes a rule write its derived signal at most once per group per
--       window. derived_event_id is the derived signal's event id (stored
--       once through ingest); contributing_event_ids lists at most 20 of the
--       signals that made it fire. The newest fire of a group also marks
--       which members it consumed: the next fire needs members seen after it.
--
-- Pruning: rules.Prune deletes counter rows and fires older than the longest
-- rule window (7 days); the window sweeper (E0.5b) calls it. Both tables
-- hold ids, digests and surrogates only. No permission.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_counters (
    rule_id    text NOT NULL CHECK (length(rule_id) BETWEEN 1 AND 128),
    group_key  text NOT NULL CHECK (group_key ~ '^[0-9a-f]{64}$'),
    member_id  text NOT NULL CHECK (length(member_id) BETWEEN 1 AND 128),
    project_id bigint NOT NULL CHECK (project_id >= 0),
    first_seen timestamptz NOT NULL,
    last_seen  timestamptz NOT NULL,
    event_id   uuid NOT NULL,
    PRIMARY KEY (rule_id, group_key, member_id)
);

-- The count of a group: its members seen inside the window.
CREATE INDEX IF NOT EXISTS security_signal_counters_group_seen_idx
    ON elitea_runtime.security_signal_counters (rule_id, group_key, last_seen);

-- Pruning reads by age.
CREATE INDEX IF NOT EXISTS security_signal_counters_last_seen_idx
    ON elitea_runtime.security_signal_counters (last_seen);

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_rule_fires (
    rule_id                text NOT NULL CHECK (length(rule_id) BETWEEN 1 AND 128),
    group_key              text NOT NULL CHECK (group_key ~ '^[0-9a-f]{64}$'),
    window_start           timestamptz NOT NULL,
    fired_at               timestamptz NOT NULL,
    member_count           integer NOT NULL CHECK (member_count >= 1),
    derived_event_id       uuid NOT NULL UNIQUE,
    contributing_event_ids uuid[] NOT NULL CHECK (cardinality(contributing_event_ids) BETWEEN 1 AND 20),
    PRIMARY KEY (rule_id, group_key, window_start)
);

-- The newest fire of a group (member consumption) and pruning by age.
CREATE INDEX IF NOT EXISTS security_signal_rule_fires_group_fired_idx
    ON elitea_runtime.security_signal_rule_fires (rule_id, group_key, fired_at);

CREATE INDEX IF NOT EXISTS security_signal_rule_fires_fired_idx
    ON elitea_runtime.security_signal_rule_fires (fired_at);

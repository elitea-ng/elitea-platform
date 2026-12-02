-- 0296_security_signal_coalescing.sql — the coalescing windows of the
-- security signal ledger and the notice reference index (ADR-0058 decision 4
-- and decision 10, story E0.5a, issue 2329).
--
--   elitea_runtime.security_signal_windows
--       One row per window of a window key: the first signal of a key in a
--       window is written to the ledger (security_signals) and opens this
--       row; every later signal of the key in the window only updates it
--       (count, last_seen, the folded lists) and writes no ledger row.
--       Windows are fixed and aligned on the epoch clock (UTC):
--       [window_start, window_end), so a one-day window is a UTC calendar
--       day. The window key is the signal's dedup key, or a keyed digest of
--       the type, the owning partition and the subject surrogate for a type
--       whose registry key is "subject". Neither can be reversed by trying
--       user ids. count is the number of later signals (the first is the
--       ledger row first_event_id); the folded lists hold at most 20 ids
--       each, the count goes on. closed_at and summary_signal_id are written
--       by the window sweeper (E0.5b) when it writes the summary signal.
--       client_key_level is the level of the client key in the key
--       ('lower': the address or /64, 'upper': the /24 or /48), written by
--       request-path aggregation (E0.6b); empty until then.
--
--   elitea_runtime.security_signal_references
--       The index from a blocked notice reference (a random 128-bit value,
--       never the event id) to its ledger signal or to its window, so the
--       reference of a folded signal still resolves. Two ids and a time: no
--       column can hold a user id or an address. It follows the
--       security_signal retention: a deleted ledger row or window removes its
--       references (ON DELETE CASCADE).
--
-- Retention of windows and references (E0.7a1) and their deletion with a
-- project (E0.16a) are later stories. No permission.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_windows (
    id                      bigserial PRIMARY KEY,
    window_key              text NOT NULL CHECK (length(window_key) BETWEEN 1 AND 128),
    window_start            timestamptz NOT NULL,
    window_end              timestamptz NOT NULL,
    partition               text NOT NULL CHECK (partition ~ '^(0|[1-9][0-9]{0,18})$'),
    project_id              bigint NOT NULL CHECK (project_id >= 0),
    signal_type             text NOT NULL CHECK (length(signal_type) BETWEEN 1 AND 128),
    first_event_id          uuid NOT NULL,
    first_seen              timestamptz NOT NULL,
    last_seen               timestamptz NOT NULL,
    count                   bigint NOT NULL DEFAULT 0 CHECK (count >= 0),
    folded_event_ids        uuid[] NOT NULL DEFAULT '{}' CHECK (cardinality(folded_event_ids) <= 20),
    folded_run_ids          text[] NOT NULL DEFAULT '{}' CHECK (cardinality(folded_run_ids) <= 20),
    folded_conversation_ids uuid[] NOT NULL DEFAULT '{}' CHECK (cardinality(folded_conversation_ids) <= 20),
    client_key_level        text CHECK (client_key_level IN ('lower', 'upper')),
    closed_at               timestamptz,
    summary_signal_id       bigint REFERENCES elitea_runtime.security_signals (id) ON DELETE SET NULL,
    created_at              timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at              timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT security_signal_windows_span CHECK (window_end > window_start),
    CONSTRAINT security_signal_windows_partition_is_project CHECK (partition = project_id::text),
    CONSTRAINT security_signal_windows_key_start UNIQUE (window_key, window_start)
);

-- The sweeper (E0.5b) reads the open windows that have ended.
CREATE INDEX IF NOT EXISTS security_signal_windows_open_end_idx
    ON elitea_runtime.security_signal_windows (window_end)
    WHERE closed_at IS NULL;

-- Project deletion (E0.16a) removes a partition's windows.
CREATE INDEX IF NOT EXISTS security_signal_windows_partition_idx
    ON elitea_runtime.security_signal_windows (partition);

CREATE INDEX IF NOT EXISTS security_signal_windows_summary_idx
    ON elitea_runtime.security_signal_windows (summary_signal_id)
    WHERE summary_signal_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_references (
    reference  uuid PRIMARY KEY,
    signal_id  bigint REFERENCES elitea_runtime.security_signals (id) ON DELETE CASCADE,
    window_id  bigint REFERENCES elitea_runtime.security_signal_windows (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL,
    CONSTRAINT security_signal_references_one_target CHECK ((signal_id IS NULL) <> (window_id IS NULL))
);

-- The cascades from a deleted ledger row or window use these.
CREATE INDEX IF NOT EXISTS security_signal_references_signal_idx
    ON elitea_runtime.security_signal_references (signal_id)
    WHERE signal_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS security_signal_references_window_idx
    ON elitea_runtime.security_signal_references (window_id)
    WHERE window_id IS NOT NULL;

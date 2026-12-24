-- 0415_inventory_refresh_sources.sql — the Inventory auto-refresh poller
-- (issue 4213, epic 4209).
--
-- A source of an Inventory toolkit whose `source_configs` entry says
-- `auto_refresh: true` is polled outbound for the head of its branch, and one
-- ingestion is admitted when the branch moved past the commit the graph holds.
-- Nothing is written here for a source that never turned it on, and the
-- default is off.
--
--   inventory_refresh_sources   one row per (Inventory toolkit, source) that
--                               has auto_refresh on. The row is the poller's
--                               memory between passes and between replicas:
--                               the branch head and ETag it last read, the
--                               run it admitted and when, how many runs of
--                               one head it tried, the last outcome (a
--                               registered fault code or one word), and the
--                               claim lease of the pass that works on it.
--   inventory_refresh_scan      one row: when the projects were last scanned
--                               for sources switched on, the project the
--                               round goes on after, and the claim of the
--                               replica that works on it.
--   inventory_refresh_grants    who confirmed a source and what they
--                               confirmed: the person the refresh runs as, a
--                               digest of the scope they saved and a digest
--                               of where the source toolkit reads from. Only
--                               the toolkit handler writes it, from the
--                               authenticated principal; no client field
--                               reaches it.
--
-- Ids are canonical decimal text, as the tenant schemas number them per
-- project. No token, no credential and no repository content is stored: the
-- credential is resolved again, for the person, at each run. The rate budget
-- of the credential is the one the CI poller keeps
-- (external_condition_rate_budgets). Idempotent; no BEGIN/COMMIT (the
-- ledgered runner wraps the file).

CREATE TABLE IF NOT EXISTS elitea_runtime.inventory_refresh_sources (
    project_id     TEXT NOT NULL CHECK (project_id ~ '^[1-9][0-9]{0,9}$'),
    toolkit_id     TEXT NOT NULL CHECK (toolkit_id ~ '^[1-9][0-9]{0,9}$'),
    source_id      TEXT NOT NULL CHECK (source_id ~ '^[1-9][0-9]{0,9}$'),
    -- The branch head last read, and the ETag the read came with.
    head_sha       TEXT NOT NULL DEFAULT '' CHECK (head_sha = '' OR head_sha ~ '^[0-9a-f]{40}$'),
    etag           TEXT NOT NULL DEFAULT '' CHECK (octet_length(etag) <= 256),
    -- A run is owed for head_sha as far as the poller knows.
    pending        BOOLEAN NOT NULL DEFAULT FALSE,
    -- A head a refusal was recorded for: not run again until the branch moves.
    blocked_head   TEXT NOT NULL DEFAULT '' CHECK (blocked_head = '' OR blocked_head ~ '^[0-9a-f]{40}$'),
    -- The run this poller admitted and has not seen end.
    invocation_id  TEXT NOT NULL DEFAULT '' CHECK (octet_length(invocation_id) <= 128),
    admitted_head  TEXT NOT NULL DEFAULT '' CHECK (admitted_head = '' OR admitted_head ~ '^[0-9a-f]{40}$'),
    admitted_at    TIMESTAMPTZ,
    attempts       INTEGER NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 1000),
    next_poll_at   TIMESTAMPTZ NOT NULL,
    last_polled_at TIMESTAMPTZ,
    -- A registered fault code (inventory.refresh_*) or up_to_date, running,
    -- admitted. Never the text of an error.
    outcome        TEXT NOT NULL DEFAULT '' CHECK (outcome ~ '^[a-z][a-z0-9_.]{0,63}$' OR outcome = ''),
    outcome_at     TIMESTAMPTZ,
    -- When the graph was first seen held by a run, and when the toolkit's row
    -- was last told the decision.
    busy_since     TIMESTAMPTZ,
    noted_at       TIMESTAMPTZ,
    -- The claim lease of one pass (compare-and-set claim).
    leased_until   TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (project_id, toolkit_id, source_id)
);

-- The poller claims due sources oldest first.
CREATE INDEX IF NOT EXISTS inventory_refresh_sources_due
    ON elitea_runtime.inventory_refresh_sources (next_poll_at);

CREATE TABLE IF NOT EXISTS elitea_runtime.inventory_refresh_scan (
    singleton         BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    last_scan_at      TIMESTAMPTZ NOT NULL,
    -- The project the round goes on after; '0' is no round in progress.
    cursor_project_id TEXT NOT NULL DEFAULT '0' CHECK (cursor_project_id ~ '^(0|[1-9][0-9]{0,9})$'),
    -- The claim of the replica that works on the round.
    scan_leased_until TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS elitea_runtime.inventory_refresh_grants (
    project_id         TEXT NOT NULL CHECK (project_id ~ '^[1-9][0-9]{0,9}$'),
    toolkit_id         TEXT NOT NULL CHECK (toolkit_id ~ '^[1-9][0-9]{0,9}$'),
    source_id          TEXT NOT NULL CHECK (source_id ~ '^[1-9][0-9]{0,9}$'),
    -- The person who switched it on, as the server saw them.
    actor_user_id      TEXT NOT NULL CHECK (actor_user_id ~ '^[1-9][0-9]{0,9}$'),
    scope_hash         TEXT NOT NULL CHECK (scope_hash ~ '^[0-9a-f]{64}$'),
    source_fingerprint TEXT NOT NULL DEFAULT '' CHECK (source_fingerprint = '' OR source_fingerprint ~ '^[0-9a-f]{64}$'),
    enabled_at         TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (project_id, toolkit_id, source_id)
);

COMMENT ON TABLE elitea_runtime.inventory_refresh_sources IS
    'The Inventory auto-refresh poller''s memory per source (issue 4213): branch head, ETag, the run it admitted and the last outcome. No credential, no token, no repository content.';
COMMENT ON TABLE elitea_runtime.inventory_refresh_grants IS
    'Who confirmed an Inventory source for automatic refresh and the digests of what they confirmed (issue 4213). Written only by the toolkit handler; never from a client field.';
COMMENT ON TABLE elitea_runtime.inventory_refresh_scan IS
    'When the projects were last scanned for Inventory sources with auto_refresh on; one row.';

-- 0305_audit_export_sink_records.sql — export sinks as records, and the
-- export cursor keyed by (stream, sink_id, partition_key) (ADR-0058 decision
-- 6 "The cursor changes first", issue #2482, E11.2a).
--
--   audit_export_install      one row, written once by this migration:
--                             fresh is elitea_runtime.is_fresh_install() as
--                             the migration found it: no account other than
--                             the untouched bootstrap seed account. The
--                             bootstrap schema
--                             (internal/infra/db/migrations/001_initial.sql)
--                             inserts that account (id 1, dev@elitea.ai) on
--                             every new database before the shared history
--                             runs, so "no user at all" is never true on a
--                             real fresh install; the seed account alone
--                             still counts as fresh. A sink row seeded later
--                             (by the relay at start, or for a dead-letter
--                             name) reads its seeded_fresh from this row, so
--                             the fact is the migration's, not the moment of
--                             the insert. E0.8b (#2633) reads seeded_fresh
--                             for the default of an environment sink's signal
--                             switch (on for a fresh install, off for an
--                             upgrade).
--   audit_export_sinks        one row per sink. The two implicit environment
--                             sinks (otlp, webhook) are operator sinks; they
--                             are seeded here from the cursor rows that
--                             exist, and on a database with no cursor row
--                             by the relay when it starts. A dead-letter
--                             name with no cursor row (a sink removed before
--                             this migration, and the pseudo-sink "decode"
--                             of undecodable security outbox records) gets a
--                             disabled operator row, so every dead letter
--                             names a sink record. delivery_seq_next is the
--                             sink's one delivery_seq counter (used by
--                             E11.2b, #2711). Administrator and project
--                             sinks, secrets, filters and formats are added
--                             to this table by E4.1 and E4.3; they do not
--                             create it.
--   audit_export_cursors      reshaped: sink_id (foreign key to the sink
--                             record, ON DELETE CASCADE, so deleting a sink
--                             removes its positions and no longer holds
--                             retention back), partition_key ('' for every
--                             stream today; per-partition positions are
--                             E11.2b) and delivery_seq (the delivery_seq of
--                             the last delivered event; not a counter). The
--                             key becomes (stream, sink_id, partition_key)
--                             and the free-text sink column is dropped.
--                             Every existing row keeps its position
--                             (last_txid, last_id), so nothing is
--                             re-exported.
--
-- A replica of the previous release still running during a rolling upgrade
-- fails its relay pass (it names the dropped column) and retries; it neither
-- skips nor loses a row, and the run step retention of that release deletes
-- nothing while its statement fails. The scheduler's audit sweep reads only
-- columns that both forms have.
--
-- Data-preserving and idempotent: a second apply finds the sink column gone
-- and seeds nothing twice. No BEGIN/COMMIT: the ledgered runner wraps the
-- file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_export_install (
    singleton   boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    fresh       boolean NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- The one definition of "fresh install" (ADR-0058 decision 1: the same as for
-- the baseline guardrail row of E1.12, which calls this function): every
-- account is the untouched bootstrap seed account of 001_initial.sql, or
-- there is no account (or no account table). "Untouched" is the test 0111
-- uses before it revokes that account's roles: id 1, e-mail still
-- dev@elitea.ai, never signed in (last_login NULL) and no identity-provider
-- link. A first sign-in through single sign-on creates a second account, or
-- links a provider to this one; an operator who renamed or used the seed
-- account adopted it. Each of those makes the database an upgrade. The
-- function reads the current state: callers record its answer once, at
-- migration time, as audit_export_install does.
--
-- Not every database the shared history runs on has the full bootstrap
-- account table (test templates build smaller ones), so the function names
-- only the columns that exist, through dynamic SQL:
--   no account table                  -> true (no account at all);
--   no email column                   -> true only when there is no row (an
--                                        account that cannot be the seed is
--                                        real use);
--   no last_login column              -> that test is left out (no sign-in
--                                        can have been recorded);
--   no provider-link table or column  -> that test is left out (no link can
--                                        exist).
CREATE OR REPLACE FUNCTION elitea_runtime.is_fresh_install() RETURNS boolean
    LANGUAGE plpgsql STABLE
AS $fn$
DECLARE
    seed   text;
    result boolean;
BEGIN
    IF to_regclass('public.auth_core__user') IS NULL THEN
        RETURN true;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.columns
                    WHERE table_schema = 'public' AND table_name = 'auth_core__user'
                      AND column_name = 'email') THEN
        EXECUTE 'SELECT NOT EXISTS (SELECT 1 FROM public.auth_core__user)' INTO result;
        RETURN result;
    END IF;
    seed := 'account.id = 1 AND account.email = ''dev@elitea.ai''';
    IF EXISTS (SELECT 1 FROM information_schema.columns
                WHERE table_schema = 'public' AND table_name = 'auth_core__user'
                  AND column_name = 'last_login') THEN
        seed := seed || ' AND account.last_login IS NULL';
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns
                WHERE table_schema = 'public' AND table_name = 'auth_core__user_provider'
                  AND column_name = 'user_id') THEN
        seed := seed || ' AND NOT EXISTS (SELECT 1 FROM public.auth_core__user_provider AS link'
                     || ' WHERE link.user_id = account.id)';
    END IF;
    EXECUTE 'SELECT NOT EXISTS (SELECT 1 FROM public.auth_core__user AS account WHERE NOT ('
            || seed || '))' INTO result;
    RETURN result;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.is_fresh_install() IS
    'True when every account is the untouched bootstrap seed account (id 1, dev@elitea.ai, never signed in, no provider link) or there is none: the one definition of a fresh install (ADR-0058 decision 1; migration 0305, issue 2482).';

INSERT INTO elitea_runtime.audit_export_install (singleton, fresh)
VALUES (true, elitea_runtime.is_fresh_install())
ON CONFLICT (singleton) DO NOTHING;

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_export_sinks (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name              text NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9_]{1,64}$'),
    -- Each environment sink is named after its type (otlp, webhook);
    -- internal is the "decode" label of undecodable security outbox
    -- records, not a path out of the deployment (the relay's sinkType
    -- keeps the same mapping). E4.1 and E4.3 add types.
    type              text NOT NULL CHECK (type IN ('otlp', 'webhook', 'internal')),
    origin            text NOT NULL CHECK (origin IN ('operator', 'administrator', 'project')),
    project_id        bigint,
    enabled           boolean NOT NULL DEFAULT true,
    delivery_seq_next bigint NOT NULL DEFAULT 0 CHECK (delivery_seq_next >= 0),
    -- The install fact of audit_export_install for a seeded row; NULL for a
    -- sink an administrator or a project creates (E4.1, E4.13).
    seeded_fresh      boolean,
    created_at        timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at        timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK ((origin = 'project') = (project_id IS NOT NULL))
);

ALTER TABLE elitea_runtime.audit_export_cursors
    ADD COLUMN IF NOT EXISTS sink_id uuid
        REFERENCES elitea_runtime.audit_export_sinks (id) ON DELETE CASCADE;
ALTER TABLE elitea_runtime.audit_export_cursors
    ADD COLUMN IF NOT EXISTS partition_key text NOT NULL DEFAULT '';
ALTER TABLE elitea_runtime.audit_export_cursors
    ADD COLUMN IF NOT EXISTS delivery_seq bigint NOT NULL DEFAULT 0 CHECK (delivery_seq >= 0);

DO $$
BEGIN
IF NOT EXISTS (
    SELECT 1 FROM information_schema.columns
     WHERE table_schema = 'elitea_runtime' AND table_name = 'audit_export_cursors'
       AND column_name = 'sink'
) THEN
    RETURN; -- already reshaped
END IF;

-- Every sink that has a position is a configured environment sink.
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled, seeded_fresh)
SELECT DISTINCT c.sink,
       CASE c.sink WHEN 'otlp' THEN 'otlp' WHEN 'decode' THEN 'internal' ELSE 'webhook' END,
       'operator', true, i.fresh
  FROM elitea_runtime.audit_export_cursors AS c
 CROSS JOIN elitea_runtime.audit_export_install AS i
ON CONFLICT (name) DO NOTHING;

UPDATE elitea_runtime.audit_export_cursors AS c
   SET sink_id = s.id
  FROM elitea_runtime.audit_export_sinks AS s
 WHERE s.name = c.sink AND c.sink_id IS NULL;

ALTER TABLE elitea_runtime.audit_export_cursors ALTER COLUMN sink_id SET NOT NULL;
ALTER TABLE elitea_runtime.audit_export_cursors DROP CONSTRAINT audit_export_cursors_pkey;
ALTER TABLE elitea_runtime.audit_export_cursors
    ADD CONSTRAINT audit_export_cursors_pkey PRIMARY KEY (stream, sink_id, partition_key);
ALTER TABLE elitea_runtime.audit_export_cursors DROP COLUMN sink;
END
$$;

-- A dead-letter name with no sink record: a sink removed before this
-- migration, or the pseudo-sink "decode". Disabled, so nothing is sent to it;
-- kept, so the operator evidence keeps naming a record. E11.3 (#2483) and
-- E4.16 (#2572) decide when such rows go.
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled, seeded_fresh)
SELECT DISTINCT d.sink,
       CASE d.sink WHEN 'otlp' THEN 'otlp' WHEN 'decode' THEN 'internal' ELSE 'webhook' END,
       'operator', false, i.fresh
  FROM elitea_runtime.audit_export_dead_letters AS d
 CROSS JOIN elitea_runtime.audit_export_install AS i
 WHERE d.sink ~ '^[a-z0-9_]{1,64}$'
ON CONFLICT (name) DO NOTHING;

-- A dead-letter name that is not a valid sink name cannot have a record (the
-- name CHECK). Only a hand edit writes one: the relay refuses such names and
-- "decode" is valid. Such rows are left as they are and counted here, so the
-- upgrade log says so; the documentation names the exception.
DO $$
DECLARE
    unnamed bigint;
BEGIN
    SELECT count(*) INTO unnamed
      FROM elitea_runtime.audit_export_dead_letters AS d
     WHERE NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_sinks AS s WHERE s.name = d.sink);
    IF unnamed > 0 THEN
        RAISE NOTICE '0305: % dead letter(s) name no valid sink and have no sink record', unnamed;
    END IF;
END
$$;

-- 0435_object_guid_columns.sql — a GUID for every other object, an internal
-- order for the tables that are read in the order of their number, and the
-- lookup number of a token (ADR-0068, epic 4672, issue 4673).
--
-- Shared 0407 and tenant 0266 did this for projects, teams, chats, agents,
-- versions, toolkits and skills. This file does it for the objects that
-- the switch to GUIDs will move next: people, roles, scopes, tokens, SCIM
-- clients and bindings, attestations, legal holds, releases, listings, buckets,
-- rules, templates, links and so on (the list is in the DO block below; tenant
-- 0274 does the project tables). Nothing reads any new column yet.
--
-- uuid
--     A random UUID version 4, unique, never null and kept for life. The
--     DEFAULT gives one to every insert that does not name the column, so a
--     server of the previous release, a seed or a fixture keeps working
--     unchanged. A table that has no such column gets it with one ADD COLUMN
--     with a volatile default: PostgreSQL writes the table once, fires no
--     trigger and stores a GUID in every row, so a row that is sealed, frozen
--     or append-only keeps every old byte, and no row is ever without a GUID.
--     centry.notifications has the column already: it only gets what it lacks
--     (the unique index).
--
-- seq
--     "Internal order, not an id, never sent." For every table whose code
--     orders, pages or picks the latest or the first row by its number. An
--     old row has its old number in seq, a new row takes the next value of a
--     sequence that starts after the highest, so the order of the rows does
--     not change when the number is replaced by a GUID. The column is made as a
--     STORED generated column of id and the expression is dropped at once, so
--     PostgreSQL writes the table once, with no UPDATE and no trigger (the
--     sync triggers of notifications would otherwise stamp every row).
--
-- auth_core__token
--     guid        the GUID of every token, one for a row that has none. A row
--                 with the old text column uuid takes that GUID (so a personal
--                 access token keeps the id its API shows); a row with uuid NULL
--                 (a native device session anchor) gets a new one. The text
--                 column uuid is NOT changed: NULL there means "not a personal
--                 access token", and the list of tokens filters on it.
--     lookup_no   the number inside elitea_pat_<digits>_<secret>. It is the old
--                 id for every row, and a BEFORE INSERT trigger keeps it equal
--                 to id for a row that a server of the previous release inserts
--                 before the switch. When id is no number any more, the trigger
--                 takes the next value of a sequence that stays above every
--                 lookup number. Nothing else writes the column.
--
-- LOCKS. Each ALTER holds ACCESS EXCLUSIVE on its table until this file
-- commits, and ADD COLUMN with a volatile default and the stored generated
-- column write the table once. Most tables hold up to thousands of rows. The
-- big ones are elitea_storage.objects and (in tenant 0274) the message tables
-- and trace steps. The unique indexes read the table once more. lock_timeout
-- bounds each wait and the runner repeats a run that hit it. A table of more
-- than 32 MB that has the column already (notifications) gets CHECK
-- (uuid IS NOT NULL) NOT VALID in place of NOT NULL, which reads nothing.
--
-- IDEMPOTENT, and guarded on each table: a database without a table, or whose
-- id is no number any more, has nothing to alter. No permission. No
-- BEGIN/COMMIT: the ledgered runner wraps the file in one transaction.

SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    v_table   text;
    v_rel     regclass;
    v_schema  name;
    v_name    name;
    v_type    regtype;
    v_notnull boolean;
    v_default boolean;
    v_unique  boolean;
    v_isuuid  boolean;
    v_twice   boolean;
    v_max     bigint;
    v_seq     text;
BEGIN
    -- ── the GUID of every object that has none ─────────────────────────────
    FOREACH v_table IN ARRAY ARRAY[
        'public.auth_core__user', 'public.auth_core__role', 'public.auth_core__project_role',
        'public.auth_core__scope', 'public.auth_core__group',
        'elitea_auth.scim_clients', 'elitea_auth.scim_group_bindings',
        'elitea_auth.native_authorizations', 'elitea_auth.identity_providers',
        'elitea_auth.admin_role_grants',
        'elitea_lifecycle.attestations', 'elitea_lifecycle.application_releases',
        'elitea_lifecycle.version_revisions', 'elitea_lifecycle.release_gates',
        'elitea_lifecycle.change_requests', 'elitea_lifecycle.change_request_approvals',
        'elitea_lifecycle.agent_proposals', 'elitea_lifecycle.agent_workforce_proposals',
        'elitea_lifecycle.agent_automatic_actions', 'elitea_lifecycle.monitoring_consents',
        'elitea_marketplace.listings', 'elitea_marketplace.listing_feedback',
        'elitea_marketplace.listing_feedback_events',
        'elitea_mcp.registered_servers', 'elitea_mcp.registered_tools', 'elitea_mcp.prebuilt_servers',
        'elitea_runtime.agent_heartbeats', 'elitea_runtime.execution_suspensions',
        'elitea_runtime.db_action_rules', 'elitea_runtime.http_action_rules',
        'elitea_runtime.run_cap_overrides', 'elitea_runtime.legal_holds',
        'elitea_runtime.retention_policy', 'elitea_runtime.security_signal_notification_routes',
        'elitea_runtime.security_signal_responses', 'elitea_runtime.security_signal_reviews',
        'elitea_chat.chat_templates', 'elitea_chat.shared_chat_links',
        'elitea_storage.buckets', 'elitea_storage.objects',
        'centry.connector_requests', 'centry.moderation_state', 'centry.project_group',
        'centry.social_pins', 'centry.social_feedbacks',
        -- Has the column: it gets only what it lacks.
        'centry.notifications'
    ] LOOP
        v_rel := to_regclass(v_table);
        CONTINUE WHEN v_rel IS NULL;
        SELECT n.nspname, c.relname INTO v_schema, v_name
          FROM pg_class AS c JOIN pg_namespace AS n ON n.oid = c.relnamespace WHERE c.oid = v_rel;
        SELECT a.atttypid::regtype INTO v_type FROM pg_attribute AS a
         WHERE a.attrelid = v_rel AND a.attname = 'id' AND a.attnum > 0 AND NOT a.attisdropped;
        CONTINUE WHEN v_type IS NULL OR v_type NOT IN ('smallint'::regtype, 'integer'::regtype, 'bigint'::regtype);

        IF NOT EXISTS (SELECT 1 FROM pg_attribute
                        WHERE attrelid = v_rel AND attname = 'uuid' AND attnum > 0 AND NOT attisdropped) THEN
            EXECUTE format('ALTER TABLE %s ADD COLUMN uuid uuid NOT NULL DEFAULT gen_random_uuid()', v_rel);
            EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS %I ON %s (uuid)', v_name || '_uuid_key', v_rel);
            CONTINUE;
        END IF;

        -- The column is there: make it complete, as tenant 0266 does.
        SELECT a.attnotnull, a.atthasdef, a.atttypid::regtype = 'uuid'::regtype INTO v_notnull, v_default, v_isuuid
          FROM pg_attribute AS a WHERE a.attrelid = v_rel AND a.attname = 'uuid' AND NOT a.attisdropped;
        CONTINUE WHEN NOT v_isuuid;  -- not a uuid column: not this file's business
        SELECT EXISTS (SELECT 1 FROM pg_index AS i
                         JOIN pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
                        WHERE i.indrelid = v_rel AND i.indisunique AND i.indisvalid AND i.indnkeyatts = 1
                          AND i.indpred IS NULL AND a.attname = 'uuid') INTO v_unique;
        CONTINUE WHEN v_notnull AND v_default AND v_unique;

        IF NOT v_notnull THEN
            EXECUTE format('UPDATE %s SET uuid = gen_random_uuid() WHERE uuid IS NULL', v_rel);
        END IF;
        EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE', v_rel);
        IF NOT v_default THEN
            EXECUTE format('ALTER TABLE %s ALTER COLUMN uuid SET DEFAULT gen_random_uuid()', v_rel);
        END IF;
        IF NOT v_notnull THEN
            EXECUTE format('UPDATE %s SET uuid = gen_random_uuid() WHERE uuid IS NULL', v_rel);
            IF pg_relation_size(v_rel) <= 32 * 1024 * 1024 THEN
                EXECUTE format('ALTER TABLE %s ALTER COLUMN uuid SET NOT NULL', v_rel);
            ELSIF NOT EXISTS (SELECT 1 FROM pg_constraint
                               WHERE conrelid = v_rel AND conname = v_name || '_uuid_present') THEN
                EXECUTE format('ALTER TABLE %s ADD CONSTRAINT %I CHECK (uuid IS NOT NULL) NOT VALID',
                               v_rel, v_name || '_uuid_present');
            END IF;
        END IF;
        IF NOT v_unique THEN
            -- A GUID that two rows share cannot be indexed: leave it for a
            -- person to settle, and do not fail the upgrade on it.
            EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s GROUP BY uuid HAVING count(*) > 1)', v_rel) INTO v_twice;
            IF NOT v_twice THEN
                EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS %I ON %s (uuid)', v_name || '_uuid_key', v_rel);
            END IF;
        END IF;
    END LOOP;

    -- ── the internal order ─────────────────────────────────────────────────
    FOREACH v_table IN ARRAY ARRAY[
        'public.auth_core__user', 'public.auth_core__role', 'public.auth_core__project_role',
        'public.auth_core__token',
        'elitea_auth.scim_clients', 'elitea_auth.scim_group_bindings', 'elitea_auth.admin_role_grants',
        'elitea_lifecycle.attestations', 'elitea_lifecycle.application_releases',
        'elitea_lifecycle.version_revisions', 'elitea_lifecycle.release_gates',
        'elitea_lifecycle.change_requests', 'elitea_lifecycle.change_request_approvals',
        'elitea_lifecycle.agent_proposals', 'elitea_lifecycle.agent_workforce_proposals',
        'elitea_lifecycle.agent_automatic_actions', 'elitea_lifecycle.monitoring_consents',
        'elitea_marketplace.listings', 'elitea_marketplace.listing_feedback',
        'elitea_mcp.registered_servers', 'elitea_mcp.registered_tools',
        'elitea_runtime.agent_heartbeats', 'elitea_runtime.execution_suspensions',
        'elitea_runtime.legal_holds', 'elitea_runtime.security_signal_responses',
        'elitea_runtime.security_signal_reviews',
        'elitea_storage.buckets',
        'centry.connector_requests', 'centry.project_group', 'centry.social_pins', 'centry.notifications'
    ] LOOP
        v_rel := to_regclass(v_table);
        CONTINUE WHEN v_rel IS NULL;
        SELECT n.nspname, c.relname INTO v_schema, v_name
          FROM pg_class AS c JOIN pg_namespace AS n ON n.oid = c.relnamespace WHERE c.oid = v_rel;
        SELECT a.atttypid::regtype INTO v_type FROM pg_attribute AS a
         WHERE a.attrelid = v_rel AND a.attname = 'id' AND a.attnum > 0 AND NOT a.attisdropped;
        CONTINUE WHEN v_type IS NULL OR v_type NOT IN ('smallint'::regtype, 'integer'::regtype, 'bigint'::regtype);
        CONTINUE WHEN EXISTS (SELECT 1 FROM pg_attribute
                               WHERE attrelid = v_rel AND attname = 'seq' AND attnum > 0 AND NOT attisdropped);

        EXECUTE format('ALTER TABLE %s ADD COLUMN seq bigint GENERATED ALWAYS AS (id::bigint) STORED NOT NULL', v_rel);
        EXECUTE format('ALTER TABLE %s ALTER COLUMN seq DROP EXPRESSION', v_rel);
        v_seq := format('%I.%I', v_schema, v_name || '_seq_seq');
        EXECUTE format('CREATE SEQUENCE IF NOT EXISTS %s AS bigint OWNED BY %I.%I.seq', v_seq, v_schema, v_name);
        EXECUTE format('SELECT max(seq) FROM %s', v_rel) INTO v_max;
        IF v_max IS NULL THEN
            PERFORM setval(v_seq::regclass, 1, false);
        ELSE
            PERFORM setval(v_seq::regclass, v_max, true);
        END IF;
        EXECUTE format('ALTER TABLE %s ALTER COLUMN seq SET DEFAULT nextval(%L::regclass)', v_rel, v_seq);
        EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS %I ON %s (seq)', v_name || '_seq_key', v_rel);
        EXECUTE format('COMMENT ON COLUMN %s.seq IS %L', v_rel,
                       'Internal order, not an id, never sent. The number the row had before the switch to GUIDs; a new row takes the next value. Order and "latest" read it, with the time of the row first.');
    END LOOP;
END
$$;

-- ── tokens ──────────────────────────────────────────────────────────────────

CREATE OR REPLACE FUNCTION elitea_runtime.auth_token_object_keys() RETURNS trigger
LANGUAGE plpgsql AS $fn$
DECLARE
    v_id text;
BEGIN
    -- The GUID of a personal access token is the GUID its text column holds.
    IF NEW.uuid IS NOT NULL AND NEW.uuid ~ '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$' THEN
        NEW.guid := lower(NEW.uuid)::uuid;
    END IF;
    -- The lookup number is the old id until id is a GUID, then the next number
    -- of a sequence that is kept above every lookup number.
    v_id := to_jsonb(NEW) ->> 'id';
    IF v_id ~ '^[0-9]{1,18}$' THEN
        NEW.lookup_no := v_id::bigint;
        IF NEW.lookup_no >= (SELECT last_value FROM public.auth_core__token_lookup_no_seq) THEN
            PERFORM setval('public.auth_core__token_lookup_no_seq', NEW.lookup_no, true);
        END IF;
    ELSE
        NEW.lookup_no := nextval('public.auth_core__token_lookup_no_seq');
    END IF;
    RETURN NEW;
END
$fn$;

DO $$
DECLARE
    v_guid_re constant text := '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$';
    v_max     bigint;
BEGIN
    IF to_regclass('public.auth_core__token') IS NULL THEN
        RETURN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'public.auth_core__token'::regclass
                    AND attname = 'id' AND atttypid = 'integer'::regtype AND NOT attisdropped) THEN
        RETURN;
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'public.auth_core__token'::regclass
                    AND attname = 'guid' AND attnum > 0 AND NOT attisdropped) THEN
        ALTER TABLE public.auth_core__token ADD COLUMN guid uuid;
        -- The GUID of the text column where it holds one (the first row of two
        -- that differ only in case), a new one for every other row.
        UPDATE public.auth_core__token AS t
           SET guid = CASE WHEN ranked.rn = 1 AND ranked.uuid ~ v_guid_re THEN lower(ranked.uuid)::uuid
                           ELSE gen_random_uuid() END
          FROM (SELECT id, uuid, row_number() OVER (PARTITION BY lower(uuid) ORDER BY id) AS rn
                  FROM public.auth_core__token) AS ranked
         WHERE ranked.id = t.id AND t.guid IS NULL;
        ALTER TABLE public.auth_core__token ALTER COLUMN guid SET DEFAULT gen_random_uuid();
        ALTER TABLE public.auth_core__token ALTER COLUMN guid SET NOT NULL;
        CREATE UNIQUE INDEX IF NOT EXISTS auth_core__token_guid_key ON public.auth_core__token (guid);
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'public.auth_core__token'::regclass
                    AND attname = 'lookup_no' AND attnum > 0 AND NOT attisdropped) THEN
        ALTER TABLE public.auth_core__token
            ADD COLUMN lookup_no bigint GENERATED ALWAYS AS (id::bigint) STORED NOT NULL;
        ALTER TABLE public.auth_core__token ALTER COLUMN lookup_no DROP EXPRESSION;
        CREATE SEQUENCE IF NOT EXISTS public.auth_core__token_lookup_no_seq AS bigint
            OWNED BY public.auth_core__token.lookup_no;
        SELECT max(lookup_no) INTO v_max FROM public.auth_core__token;
        IF v_max IS NULL THEN
            PERFORM setval('public.auth_core__token_lookup_no_seq', 1, false);
        ELSE
            PERFORM setval('public.auth_core__token_lookup_no_seq', v_max, true);
        END IF;
        CREATE UNIQUE INDEX IF NOT EXISTS auth_core__token_lookup_no_key ON public.auth_core__token (lookup_no);
        COMMENT ON COLUMN public.auth_core__token.lookup_no IS
            'The number inside elitea_pat_<digits>_<secret>: an opaque handle, not an id. The old id for every row; a trigger keeps it equal to id until id is a GUID.';
    END IF;

    DROP TRIGGER IF EXISTS auth_token_object_keys ON public.auth_core__token;
    CREATE TRIGGER auth_token_object_keys BEFORE INSERT ON public.auth_core__token
        FOR EACH ROW EXECUTE FUNCTION elitea_runtime.auth_token_object_keys();
    COMMENT ON COLUMN public.auth_core__token.guid IS
        'The GUID of the token. A personal access token has the GUID its text column uuid holds; a native device anchor row (uuid NULL, not a personal access token) has one of its own. The text column uuid is not changed.';
END
$$;

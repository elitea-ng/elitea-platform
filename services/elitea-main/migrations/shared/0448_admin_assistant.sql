-- 0448_admin_assistant.sql — the admin assistant's hidden project and the
-- execution grant of one of its turns (ADR-0064 section 4; issue 3829).
--
-- TWO TABLES.
--
--   elitea_auth.admin_assistant_project   the ONE hidden project the assistant's
--     threads and traces live in (singleton row, written in the transaction that
--     inserts the project row, so a project is never an ordinary one, not even
--     for a moment; ready_at is set when provisioning ended, and a row without
--     it is a half-made project that the next start removes). A project named here has no
--     member but its own system identity, is opened by nobody (the
--     administrator branch of the project gate does not admit it either), and
--     is left out of every listing, count, export and per-project figure that
--     enumerates projects (internal/infra/db/assistantproject).
--
--   elitea_auth.admin_assistant_grants    the read-only execution grant of one
--     turn: the turn, the person, the browser session the panel was opened
--     from, the DIGEST of the credential (never the credential), an end that is
--     at most 15 minutes after the start, and the revocation. A grant is never
--     extended: a longer conversation takes a new turn and so a new grant.
--
-- REVOCATION IS IN THE SAME TRANSACTION AS THE EVENT. The events that end a
-- grant are written by many code paths, so the revocation is a trigger on the
-- row the event writes, not a call each path has to remember:
--
--   browser session revoked or removed        -> session_end   (that session)
--   elevation started                         -> elevation_start (that person)
--   central or project role of a person moved -> role_change   (that person)
--   account suspended or removed              -> role_change   (that person)
--   `enabled` or `assistant_enabled` written  -> switch_off    (every grant)
--
-- Panel close is the one trigger the server learns from the client and is
-- revoked by the close route. The 15-minute end is the backstop for an event
-- that no row records; `enabled` and `assistant_enabled` are also read live at
-- every call. Triggers read the changed row as jsonb so they hold whatever
-- type the id columns have at the time (the ledgered corpus and a GUID-switched
-- database differ), and they are created only for tables that exist.
--
-- A MEMBER CANNOT BE ADDED to the hidden project, by any path: a trigger on
-- both membership tables refuses it, except for the project's own system
-- identity that every project is provisioned with. That account is named by
-- its id (system_user_id on the marker row, written by the provisioning step
-- that creates it), not by its address.
--
-- THE TRIGGERS COMPARE IN THE TYPE OF THE COLUMN they look up (a uuid column
-- against a uuid, a bigint against a bigint), so the partial indexes on the
-- grants are used. The value of the changed row arrives as text, because the
-- id columns of the row differ in type (a database before the switch to GUIDs
-- holds numbers); a text that is not of the column's shape names nothing. The
-- functions run with search_path = pg_catalog and name every object by schema.
--
-- No foreign key on person_id: the shared corpus also runs where auth_core does
-- not exist; the rows of a deleted person are removed by assistantgrant.EraseUsers.
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

CREATE SCHEMA IF NOT EXISTS elitea_auth;

-- THE PROJECT COLUMN is the GUID of the project: before the switch to GUIDs that
-- is centry.project.uuid, after it centry.project.id. The DO block reads from the
-- catalog which column holds the GUID and gives the new column its type (the
-- pattern of shared 0439); the switch moves the foreign key.
DO $$
DECLARE
    guid_column name;
    guid_type   text;
BEGIN
    SELECT attname, format_type(atttypid, atttypmod)
      INTO guid_column, guid_type
      FROM pg_attribute
     WHERE attrelid = 'centry.project'::regclass
       AND attname IN ('uuid', 'id')
       AND atttypid = 'uuid'::regtype
       AND NOT attisdropped
     ORDER BY attname = 'uuid' DESC
     LIMIT 1;
    IF guid_column IS NULL THEN
        RAISE EXCEPTION '0448: centry.project has no GUID column (shared 0407 adds it)';
    END IF;

    EXECUTE format($table$
CREATE TABLE IF NOT EXISTS elitea_auth.admin_assistant_project (
    singleton    boolean     PRIMARY KEY DEFAULT true,
    project_guid %1$s        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    ready_at     timestamptz,
    system_user_id uuid,
    CONSTRAINT admin_assistant_project_singleton CHECK (singleton),
    CONSTRAINT admin_assistant_project_project_guid_key UNIQUE (project_guid),
    CONSTRAINT admin_assistant_project_project_guid_fkey FOREIGN KEY (project_guid)
        REFERENCES centry.project (%2$I) ON DELETE CASCADE
)$table$, guid_type, guid_column);
END
$$;

CREATE TABLE IF NOT EXISTS elitea_auth.admin_assistant_grants (
    id                  uuid        PRIMARY KEY,
    turn_id             uuid        NOT NULL UNIQUE,
    person_id           uuid        NOT NULL,
    browser_session_ref bigint      NOT NULL,
    digest              text        NOT NULL UNIQUE,
    created_at          timestamptz NOT NULL,
    expires_at          timestamptz NOT NULL,
    revoked_at          timestamptz,
    revoked_reason      text,
    CONSTRAINT admin_assistant_grants_digest_shape CHECK (digest ~ '^[0-9a-f]{64}$'),
    CONSTRAINT admin_assistant_grants_session_present CHECK (browser_session_ref > 0),
    CONSTRAINT admin_assistant_grants_fifteen_minutes
        CHECK (expires_at > created_at AND expires_at <= created_at + interval '15 minutes'),
    CONSTRAINT admin_assistant_grants_revocation_shape
        CHECK ((revoked_at IS NULL) = (revoked_reason IS NULL)),
    CONSTRAINT admin_assistant_grants_reason_known
        CHECK (revoked_reason IS NULL OR revoked_reason IN
               ('panel_close', 'session_end', 'elevation_start', 'role_change', 'switch_off', 'ended'))
);

CREATE INDEX IF NOT EXISTS admin_assistant_grants_person_idx
    ON elitea_auth.admin_assistant_grants (person_id) WHERE revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS admin_assistant_grants_session_idx
    ON elitea_auth.admin_assistant_grants (browser_session_ref) WHERE revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS admin_assistant_grants_expiry_idx
    ON elitea_auth.admin_assistant_grants (expires_at);

-- The revocation trigger. TG_ARGV: [0] the reason, [1] what the row names
-- (person, session or all), [2] the column that holds it. An UPDATE revokes
-- for the value before AND after, so the person a row is taken from loses the
-- grant too. The values are compared as the type of the grants' column.
CREATE OR REPLACE FUNCTION elitea_auth.admin_assistant_revoke() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $$
DECLARE
    uuid_shape constant text := '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
    named text[] := ARRAY[]::text[];
BEGIN
    IF TG_ARGV[1] = 'all' THEN
        UPDATE elitea_auth.admin_assistant_grants
           SET revoked_at = now(), revoked_reason = TG_ARGV[0]
         WHERE revoked_at IS NULL;
    ELSE
        IF TG_OP IN ('DELETE', 'UPDATE') THEN
            named := named || (to_jsonb(OLD) ->> TG_ARGV[2]);
        END IF;
        IF TG_OP IN ('INSERT', 'UPDATE') THEN
            named := named || (to_jsonb(NEW) ->> TG_ARGV[2]);
        END IF;
        IF TG_ARGV[1] = 'session' THEN
            UPDATE elitea_auth.admin_assistant_grants
               SET revoked_at = now(), revoked_reason = TG_ARGV[0]
             WHERE revoked_at IS NULL
               AND browser_session_ref = ANY (
                   SELECT CASE WHEN value ~ '^[0-9]{1,18}$' THEN value::bigint END FROM unnest(named) AS value);
        ELSE
            UPDATE elitea_auth.admin_assistant_grants
               SET revoked_at = now(), revoked_reason = TG_ARGV[0]
             WHERE revoked_at IS NULL
               AND person_id = ANY (
                   SELECT CASE WHEN value ~* uuid_shape THEN value::uuid END FROM unnest(named) AS value);
        END IF;
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END
$$;

-- The refusal of a member. TG_ARGV: [0] the project column, [1] the user column.
-- The one account that may be a member is the one the marker row names.
CREATE OR REPLACE FUNCTION elitea_auth.admin_assistant_refuse_member() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $$
DECLARE
    uuid_shape constant text := '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
    project_text text := to_jsonb(NEW) ->> TG_ARGV[0];
    member_text  text := to_jsonb(NEW) ->> TG_ARGV[1];
    own_account  uuid;
BEGIN
    -- A project that is not named by a GUID is not the hidden one (a database
    -- before the switch holds numbers, and the assistant has no project there).
    IF project_text IS NULL OR project_text !~* uuid_shape THEN
        RETURN NEW;
    END IF;
    SELECT hidden.system_user_id INTO own_account
      FROM elitea_auth.admin_assistant_project AS hidden
     WHERE hidden.project_guid = project_text::uuid;
    IF NOT FOUND THEN
        RETURN NEW;
    END IF;
    IF own_account IS NOT NULL AND member_text ~* uuid_shape AND member_text::uuid = own_account THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'the admin assistant project has no members'
        USING ERRCODE = 'check_violation';
END
$$;

DO $install$
BEGIN
    IF to_regclass('public.auth_core__user_role') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS admin_assistant_role_change ON public.auth_core__user_role;
        CREATE TRIGGER admin_assistant_role_change
            AFTER INSERT OR UPDATE OR DELETE ON public.auth_core__user_role
            FOR EACH ROW EXECUTE FUNCTION elitea_auth.admin_assistant_revoke('role_change', 'person', 'user_id');
    END IF;
    IF to_regclass('public.auth_core__project_user_role') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS admin_assistant_role_change ON public.auth_core__project_user_role;
        CREATE TRIGGER admin_assistant_role_change
            AFTER INSERT OR UPDATE OR DELETE ON public.auth_core__project_user_role
            FOR EACH ROW EXECUTE FUNCTION elitea_auth.admin_assistant_revoke('role_change', 'person', 'user_id');
        DROP TRIGGER IF EXISTS admin_assistant_no_member ON public.auth_core__project_user_role;
        CREATE TRIGGER admin_assistant_no_member
            BEFORE INSERT OR UPDATE ON public.auth_core__project_user_role
            FOR EACH ROW EXECUTE FUNCTION elitea_auth.admin_assistant_refuse_member('project_id', 'user_id');
    END IF;
    IF to_regclass('public.auth_core__user') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS admin_assistant_account_change ON public.auth_core__user;
        CREATE TRIGGER admin_assistant_account_change
            AFTER UPDATE OF suspended OR DELETE ON public.auth_core__user
            FOR EACH ROW EXECUTE FUNCTION elitea_auth.admin_assistant_revoke('role_change', 'person', 'id');
    END IF;
    IF to_regclass('elitea_auth.admin_elevations') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS admin_assistant_elevation_start ON elitea_auth.admin_elevations;
        CREATE TRIGGER admin_assistant_elevation_start
            AFTER INSERT OR UPDATE OF started_at ON elitea_auth.admin_elevations
            FOR EACH ROW WHEN (NEW.started_at IS NOT NULL)
            EXECUTE FUNCTION elitea_auth.admin_assistant_revoke('elevation_start', 'person', 'user_id');
    END IF;
    IF to_regclass('elitea_auth.admin_provisional_grants') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS admin_assistant_no_member ON elitea_auth.admin_provisional_grants;
        CREATE TRIGGER admin_assistant_no_member
            BEFORE INSERT OR UPDATE ON elitea_auth.admin_provisional_grants
            FOR EACH ROW WHEN (NEW.kind = 'membership')
            EXECUTE FUNCTION elitea_auth.admin_assistant_refuse_member('project_id', 'user_id');
    END IF;
    IF to_regclass('elitea_auth.browser_sessions') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS admin_assistant_session_end ON elitea_auth.browser_sessions;
        CREATE TRIGGER admin_assistant_session_end
            AFTER UPDATE OF revoked_at ON elitea_auth.browser_sessions
            FOR EACH ROW WHEN (NEW.revoked_at IS NOT NULL)
            EXECUTE FUNCTION elitea_auth.admin_assistant_revoke('session_end', 'session', 'ref');
        DROP TRIGGER IF EXISTS admin_assistant_session_removed ON elitea_auth.browser_sessions;
        CREATE TRIGGER admin_assistant_session_removed
            AFTER DELETE ON elitea_auth.browser_sessions
            FOR EACH ROW EXECUTE FUNCTION elitea_auth.admin_assistant_revoke('session_end', 'session', 'ref');
    END IF;
    IF to_regclass('centry.platform_config') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS admin_assistant_switch ON centry.platform_config;
        CREATE TRIGGER admin_assistant_switch
            AFTER INSERT OR UPDATE ON centry.platform_config
            FOR EACH ROW WHEN (NEW.section = 'agentic_administration' AND NEW.key IN ('enabled', 'assistant_enabled'))
            EXECUTE FUNCTION elitea_auth.admin_assistant_revoke('switch_off', 'all', '');
        DROP TRIGGER IF EXISTS admin_assistant_switch_removed ON centry.platform_config;
        CREATE TRIGGER admin_assistant_switch_removed
            AFTER DELETE ON centry.platform_config
            FOR EACH ROW WHEN (OLD.section = 'agentic_administration' AND OLD.key IN ('enabled', 'assistant_enabled'))
            EXECUTE FUNCTION elitea_auth.admin_assistant_revoke('switch_off', 'all', '');
    END IF;
END
$install$;

COMMENT ON TABLE elitea_auth.admin_assistant_project IS
    'ADR-0064 section 4: the one hidden project of the admin assistant. No member, opened by nobody, left out of every project listing and export.';
COMMENT ON TABLE elitea_auth.admin_assistant_grants IS
    'ADR-0064 section 4: the read-only execution grant of one assistant turn. Digest only, at most 15 minutes, revoked in the transaction of the event that ends it.';

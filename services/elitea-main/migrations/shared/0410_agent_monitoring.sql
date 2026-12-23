-- 0410_agent_monitoring.sql — the consent record, the watch list and the four
-- permissions of project monitoring (ADR-0040 Amendment 1, story 1; issue 4129).
--
--   elitea_lifecycle.monitoring_consents
--       The project's consent to score agent answers from chat history
--       (A1.2). Append-only: a row is never changed or deleted, the newest row
--       of a project is its state, and no row means not granted. Granting and
--       revoking are each one row. `decided_by` is the user who decided;
--       `note` is a short free text the administrator may add (at most 500
--       characters), never chat content.
--
--   elitea_lifecycle.monitored_agents
--       The agents a project watches (A1.6, A1.10), at most 25 per project.
--       The cap is not a CHECK: it is counted under a project lock in the
--       transaction that adds a row (internal/infra/db/repos/monitoring_watch.go),
--       because a platform value below 25 may lower it. `mode` is live,
--       history or hybrid; the platform default is live. `updated_by` is the
--       user who last saved the row, the actor of the model calls of a
--       monitoring run (A1.8). `not_evaluated_reason` is the registered reason
--       a run could not be made (A1.6), written by the run starter; NULL when
--       there is none. The scores of a watched agent are in the tenant's
--       monitoring_runs; nothing here holds chat content.
--
-- Ids are per tenant schema, so both tables carry tenant_project_id and no
-- foreign key, as in 0203.
--
-- PERMISSIONS, all with the prefix models.applications.evaluation.monitoring.
-- and granted in `default` mode like 0116 (the check that binds is
-- router_permission_grant_gate_test.go):
--   read     admin, editor   the Monitoring tab: the list, status, score, trend
--   manage   admin           pick and remove watched agents, set the mode
--   consent  admin           grant and revoke the consent
--   analyze  admin           Analyze with AI on real traffic (story 5, not built
--                            here; seeded so that the role table is complete)
-- A viewer holds none of them. Additive and idempotent. No BEGIN/COMMIT: the
-- ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_lifecycle;

CREATE TABLE IF NOT EXISTS elitea_lifecycle.monitoring_consents (
    id                 bigserial PRIMARY KEY,
    tenant_project_id  bigint NOT NULL CHECK (tenant_project_id > 0),
    state              text NOT NULL CHECK (state IN ('granted', 'revoked')),
    decided_by         bigint NOT NULL CHECK (decided_by > 0),
    decided_at         timestamptz NOT NULL DEFAULT clock_timestamp(),
    note               text CHECK (note IS NULL OR char_length(note) <= 500)
);

CREATE INDEX IF NOT EXISTS monitoring_consents_project_idx
    ON elitea_lifecycle.monitoring_consents (tenant_project_id, id DESC);

CREATE OR REPLACE FUNCTION elitea_lifecycle.monitoring_consents_append_only()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE'
       AND current_setting('elitea.monitoring_consent_delete', true) = 'project:' || OLD.tenant_project_id::text THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'elitea_lifecycle.monitoring_consents is append-only (rows go only with their project)';
END
$$;

DROP TRIGGER IF EXISTS monitoring_consents_append_only ON elitea_lifecycle.monitoring_consents;
CREATE TRIGGER monitoring_consents_append_only
    BEFORE UPDATE OR DELETE ON elitea_lifecycle.monitoring_consents
    FOR EACH ROW EXECUTE FUNCTION elitea_lifecycle.monitoring_consents_append_only();

CREATE TABLE IF NOT EXISTS elitea_lifecycle.monitored_agents (
    tenant_project_id     bigint NOT NULL CHECK (tenant_project_id > 0),
    application_id        bigint NOT NULL CHECK (application_id > 0),
    mode                  text NOT NULL DEFAULT 'live' CHECK (mode IN ('live', 'history', 'hybrid')),
    added_by              bigint CHECK (added_by IS NULL OR added_by > 0),
    added_at              timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_by            bigint CHECK (updated_by IS NULL OR updated_by > 0),
    updated_at            timestamptz NOT NULL DEFAULT clock_timestamp(),
    not_evaluated_reason  text CHECK (not_evaluated_reason IS NULL OR not_evaluated_reason IN (
                              'consent_missing', 'platform_disabled', 'history_too_thin', 'daily_cap',
                              'no_live_source', 'actor_lost_access', 'never_run')),
    -- When the reason was recorded: a run that finishes with a score clears only
    -- a reason that is older than its own start.
    not_evaluated_at      timestamptz,
    PRIMARY KEY (tenant_project_id, application_id)
);

DO $$
BEGIN

IF to_regclass('public.auth_core__role') IS NULL
   OR to_regclass('public.auth_core__role_permission') IS NULL THEN
    RAISE NOTICE '0410: auth_core tables absent, nothing to grant';
    RETURN;
END IF;

INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT role.id, grant_row.permission
FROM public.auth_core__role AS role
CROSS JOIN (VALUES
    ('models.applications.evaluation.monitoring.read')
) AS grant_row(permission)
WHERE role.mode = 'default' AND role.name IN ('admin', 'editor')
ON CONFLICT (role_id, permission) DO NOTHING;

INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT role.id, grant_row.permission
FROM public.auth_core__role AS role
CROSS JOIN (VALUES
    ('models.applications.evaluation.monitoring.manage'),
    ('models.applications.evaluation.monitoring.consent'),
    ('models.applications.evaluation.monitoring.analyze')
) AS grant_row(permission)
WHERE role.mode = 'default' AND role.name = 'admin'
ON CONFLICT (role_id, permission) DO NOTHING;

IF to_regclass('public.auth_core__project_role') IS NULL
   OR to_regclass('public.auth_core__project_role_permission') IS NULL THEN
    RAISE NOTICE '0410: no per-project permission tables, central grants are the whole story here';
    RETURN;
END IF;

INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission)
SELECT DISTINCT overridden.project_id, overridden.role_id, grant_row.permission
FROM (
    SELECT DISTINCT project_id, role_id
    FROM public.auth_core__project_role_permission
    WHERE role_id IS NOT NULL
) AS overridden
JOIN public.auth_core__project_role AS project_role
  ON project_role.id = overridden.role_id
 AND project_role.project_id = overridden.project_id
CROSS JOIN (VALUES
    ('models.applications.evaluation.monitoring.read', ARRAY['admin', 'editor']),
    ('models.applications.evaluation.monitoring.manage', ARRAY['admin']),
    ('models.applications.evaluation.monitoring.consent', ARRAY['admin']),
    ('models.applications.evaluation.monitoring.analyze', ARRAY['admin'])
) AS grant_row(permission, roles)
WHERE project_role.name = ANY (grant_row.roles)
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

END
$$;

-- 0438_webhook_manage_permission.sql — the permission to see and manage every
-- webhook of a project (ADR-0069 decision 12; story 5 of epic 4546, issue 4554).
--
-- PERMISSION models.applications.webhooks.manage
--   List every webhook of the project and filter by owner, pause another
--   member's webhook, change the owner of a webhook, resume a suspended
--   webhook, set the limits of a webhook above the platform default, and
--   cancel a request to change an owner. It does not let the holder change the
--   name, the filters or the secret of a webhook that is not theirs, and it
--   does not let them revoke it.
--
-- Granted in `default` mode, as 0410 does, to the project role `admin`. A
-- project role that was saved with its own permission list (a row in
-- auth_core__project_role_permission) gets the same grant for `admin`, so the
-- administrator of such a project does not lose it. The check that binds is
-- router_permission_grant_gate_test.go.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

DO $$
BEGIN

IF to_regclass('public.auth_core__role') IS NULL
   OR to_regclass('public.auth_core__role_permission') IS NULL THEN
    RAISE NOTICE '0438: auth_core tables absent, nothing to grant';
    RETURN;
END IF;

INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT role.id, grant_row.permission
FROM public.auth_core__role AS role
CROSS JOIN (VALUES
    ('models.applications.webhooks.manage')
) AS grant_row(permission)
WHERE role.mode = 'default' AND role.name = 'admin'
ON CONFLICT (role_id, permission) DO NOTHING;

IF to_regclass('public.auth_core__project_role') IS NULL
   OR to_regclass('public.auth_core__project_role_permission') IS NULL THEN
    RAISE NOTICE '0438: no per-project permission tables, central grants are the whole story here';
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
    ('models.applications.webhooks.manage', ARRAY['admin'])
) AS grant_row(permission, roles)
WHERE project_role.name = ANY (grant_row.roles)
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

END
$$;

-- 0397_legacy_permission_names_removal.sql — the removal of the two legacy
-- permission names on the sunset date (ADR-0059 decision 2, story R4.7, issue
-- #2553; the sunset was brought forward by the amendment of 2026-12-20).
--
-- runtime.plugins and configuration.governance each gated more than ten
-- unrelated subjects. Every gate has accepted a narrow name beside them since
-- R0.3 to R0.6 and R0.15, and since R0.14a no role could newly receive either.
-- From this release no gate names them and the registry does not list them.
--
-- WHAT IT DOES. For every administration-mode role that holds a legacy name it
-- grants the full narrow set that narrowed that name, then deletes the legacy
-- grant, in every role (an inert legacy grant in a project-mode role is
-- deleted without a replacement). A holder of both names gets the union. It
-- covers the seeded administrator roles, the legacy editor, viewer and system
-- roles, and custom roles alike. A holder keeps every route it could reach
-- before. It can gain routes: the full set of a name is wider than what the
-- name alone reached (a holder of runtime.plugins alone did not reach the
-- gateway policy or agent governance routes, which also took
-- configuration.governance or a narrow name), and that widening is what the
-- ADR calls "the full narrow set". The upgrade note of #2553 says so.
--
-- DELETES ON PURPOSE. "Delete nothing" is the rule of the three seeding
-- migrations (0261, 0263, 0279); this is the removal ADR-0059 decision 4
-- names for stories R4.2, R4.5 and R4.7. It is idempotent: a second run finds
-- no legacy grant and writes nothing.
--
-- THE SET IS WRITTEN OUT HERE because a migration cannot call Go. The test
-- internal/adminaccess/retired_test.go holds these two lists to the Go table
-- adminaccess.LegacyReplacement, so the two cannot drift. Names added to the
-- registry later are not part of the replacement: a grant of a name that
-- narrowed nothing at the removal is no part of "what the legacy name meant".
--
-- GUARD. The shared corpus also runs on databases without the auth_core
-- tables; there the file raises a notice and returns. No BEGIN/COMMIT: the
-- ledgered runner wraps the file. Do not edit 0060, 0082 or 001_initial.sql:
-- they are history and name the legacy strings on purpose.

DO $$
BEGIN
    IF to_regclass('public.auth_core__role') IS NULL
       OR to_regclass('public.auth_core__role_permission') IS NULL THEN
        RAISE NOTICE '0397: auth_core tables absent, nothing to replace';
        RETURN;
    END IF;

    INSERT INTO public.auth_core__role_permission (role_id, permission)
    SELECT DISTINCT held.role_id, replacement.permission
    FROM public.auth_core__role_permission AS held
    JOIN public.auth_core__role AS role ON role.id = held.role_id
    JOIN (VALUES
        ('configuration.governance', 'agents.governance.manage'),
        ('configuration.governance', 'agents.governance.view'),
        ('configuration.governance', 'llm.alerts.manage'),
        ('configuration.governance', 'llm.catalogue.manage'),
        ('configuration.governance', 'llm.catalogue.view'),
        ('configuration.governance', 'llm.guardrails.manage'),
        ('configuration.governance', 'llm.policy.manage'),
        ('configuration.governance', 'llm.policy.view'),
        ('configuration.governance', 'llm.usage.view'),
        ('runtime.plugins', 'agents.governance.manage'),
        ('runtime.plugins', 'agents.governance.view'),
        ('runtime.plugins', 'entitlements.export.manage'),
        ('runtime.plugins', 'identity.sso.settings.manage'),
        ('runtime.plugins', 'identity.sso.view'),
        ('runtime.plugins', 'llm.guardrails.manage'),
        ('runtime.plugins', 'llm.policy.manage'),
        ('runtime.plugins', 'llm.policy.view'),
        ('runtime.plugins', 'mcp.catalogue.manage'),
        ('runtime.plugins', 'platform.config.manage'),
        ('runtime.plugins', 'platform.config.view'),
        ('runtime.plugins', 'platform.email.manage'),
        ('runtime.plugins', 'platform.maintenance.manage'),
        ('runtime.plugins', 'platform.operations.manage'),
        ('runtime.plugins', 'platform.operations.view')
    ) AS replacement (legacy, permission) ON replacement.legacy = held.permission
    WHERE role.mode = 'administration'
    ON CONFLICT (role_id, permission) DO NOTHING;

    DELETE FROM public.auth_core__role_permission
    WHERE permission IN ('runtime.plugins', 'configuration.governance');
END
$$;

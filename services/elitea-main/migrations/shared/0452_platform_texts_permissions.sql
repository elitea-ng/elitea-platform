-- 0452_platform_texts_permissions.sql — the platform texts pair: platform.texts.view
-- and platform.texts.manage, granted to both administrator roles.
--
-- THE SUBJECT. Two kinds of configuration row of the public project act on the
-- whole platform: the AI instructions (type service_prompt) and the display
-- settings (type environment_settings). Until now a write of either needed only
-- the right to change configurations in that project
-- (configurations.configuration.update). From this version every write of the two
-- types, on every route that writes configuration rows, needs
-- platform.texts.manage in the administration mode, and the console page that
-- edits them (Console > Platform texts) opens on platform.texts.view or .manage.
-- The reads of every project are unchanged.
--
-- WHO HOLDS IT. The rule of 0261 and 0279 for a new administration-mode
-- permission: both administrator roles, super_admin and admin. No narrow role
-- (LLM manager, project administrator, security auditor, emergency access) and
-- no legacy role gets either name; a deployment gives them to a custom
-- administration role. Nobody is assigned a role here.
--
-- NO DATA IS MOVED. The rows stay where they are, in the configuration table of
-- the public project (and of any project that holds one of the two types).
--
-- FRESH INSTALL AND UPGRADE. On a fresh install the administration roles exist
-- before this file runs (0060 and 0263 create them), so the grants are written
-- in the same run; on an upgrade the same statement adds the two rows to roles
-- that exist. A database without the auth_core tables (the shared corpus also
-- runs there) raises a notice and returns. A custom role that already holds the
-- names is untouched.
--
-- Additive and idempotent: delete nothing, update nothing. No BEGIN/COMMIT: the
-- ledgered runner wraps the file.

DO $$
BEGIN
    IF to_regclass('public.auth_core__role') IS NULL
       OR to_regclass('public.auth_core__role_permission') IS NULL THEN
        RAISE NOTICE '0452: auth_core tables absent, nothing to grant';
        RETURN;
    END IF;

    INSERT INTO public.auth_core__role_permission (role_id, permission)
    SELECT role.id, grant_name.permission
    FROM public.auth_core__role AS role
    CROSS JOIN (VALUES ('platform.texts.view'), ('platform.texts.manage')) AS grant_name (permission)
    WHERE role.mode = 'administration' AND role.name IN ('super_admin', 'admin')
    ON CONFLICT (role_id, permission) DO NOTHING;
END
$$;

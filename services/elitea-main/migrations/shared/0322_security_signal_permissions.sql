-- 0322_security_signal_permissions.sql — the six permissions of the security
-- signal ledger and the Security auditor's part of them (ADR-0058 decision 8,
-- story E5.1, issue #2403).
--
-- THE PERMISSIONS (explicit rows, no wildcard; rule 1 of decision 8):
--
--   security.signals.view          read signals of every project and of the
--                                  platform partition
--   security.signals.project.view  read signals of one project
--   security.signals.review        change the triage state, run a response
--   security.signals.manage        edit rules, severities, the baseline row
--                                  and notification routes
--   security.export.manage         create, edit, test and delete sinks
--   security.signals.reidentify    resolve a pseudonym, with a stated reason
--
-- WHO HOLDS WHAT:
--
--   super_admin, admin             the first five (rule 2), in the
--   (administration mode)          `administration` mode, whatever the
--                                  seed record says
--   admin (default mode)           security.signals.project.view, and the
--                                  `admin` role of every project with saved
--                                  overrides (such a project no longer
--                                  inherits the central role; legacyrbac,
--                                  shared 0090), as 0205 did for
--                                  runs.evidence.read
--   security_auditor               security.signals.view,
--   (administration mode)          security.signals.project.view,
--                                  runs.evidence.read (rule 3; shared 0263,
--                                  ADR-0059 R0.7, gives it its other three)
--
-- No role of any kind gets security.signals.reidentify, super_admin included
-- (rule 4): only a super_admin can add it, to a custom administration role
-- (the role policy, internal/adminaccess/policy.go). No other built-in role
-- gets review, manage or export.manage (rule 6). Nothing is seeded to the
-- `developer` mode.
--
-- security_auditor, three cases, so that this file and 0263 give the same
-- role in either order (in a release 0263 always runs first; the tests run
-- both orders):
--   absent                  insert it, its seed row and the three grants;
--   present with a seed row 0263 created it: add the three grants;
--   present without one     a custom role of the deployment (ADR-0059
--                           decision 4): no grant, no seed row, not built-in;
--                           a notice says so.
-- The five administrator grants are written in every case.
--
-- THE SEED TABLE. elitea_auth.admin_role_seeds is created IF NOT EXISTS with
-- the definition of 0263, character for character (a test compares the two
-- statements and the two resulting tables). The id sequence of
-- auth_core__role is advanced to the largest id first, as 0263 does, so the
-- insert cannot collide with the explicit ids of 001_initial.sql.
--
-- NOBODY IS ASSIGNED A ROLE HERE. DELETE NOTHING, UPDATE NOTHING. Applying the
-- file twice writes nothing the second time. Each INSERT spells its mode as a
-- literal: the router grant gate reads the grants per `mode = '...'`.
--
-- GUARD. The shared corpus also runs on databases without the auth_core
-- tables; there the file raises a notice and returns. No BEGIN/COMMIT: the
-- ledgered runner wraps the file.

DO $$
DECLARE
    role_sequence text;
    largest_id    integer;
    sequence_last bigint;
    found_role    integer;
    has_seed      boolean;
    -- The seed row's seeded_by, declared here so that no grant statement
    -- below carries a dotted literal that is not a permission.
    this_file     constant text := '0322_security_signal_permissions.sql';
BEGIN
    IF to_regclass('public.auth_core__role') IS NULL
       OR to_regclass('public.auth_core__role_permission') IS NULL THEN
        RAISE NOTICE '0322: auth_core tables absent, no security permission to grant';
        RETURN;
    END IF;

    -- 1. The id sequence, advanced to the largest id (as 0263).
    role_sequence := pg_get_serial_sequence('public.auth_core__role', 'id');
    SELECT max(id) INTO largest_id FROM public.auth_core__role;
    IF role_sequence IS NOT NULL AND largest_id IS NOT NULL THEN
        EXECUTE format('SELECT last_value FROM %s', role_sequence) INTO sequence_last;
        IF largest_id >= sequence_last THEN
            PERFORM setval(role_sequence, largest_id, true);
        END IF;
    END IF;

    -- 2. The seed table, as 0263 defines it.
    CREATE SCHEMA IF NOT EXISTS elitea_auth;
    CREATE TABLE IF NOT EXISTS elitea_auth.admin_role_seeds (
        role_id   integer     PRIMARY KEY
                  REFERENCES public.auth_core__role (id) ON DELETE CASCADE,
        name      varchar(64) NOT NULL,
        mode      varchar(64) NOT NULL,
        marker    text        NOT NULL
                  CHECK (marker IN ('declared', 'as_found', 'unassignable')),
        seeded_by text        NOT NULL,
        seeded_at timestamptz NOT NULL DEFAULT now()
    );

    -- 3. The five administrator grants, in every case.
    INSERT INTO public.auth_core__role_permission (role_id, permission)
    SELECT role.id, granted.permission
    FROM public.auth_core__role AS role
    CROSS JOIN (VALUES
        ('security.signals.view'),
        ('security.signals.project.view'),
        ('security.signals.review'),
        ('security.signals.manage'),
        ('security.export.manage')
    ) AS granted(permission)
    WHERE role.mode = 'administration' AND role.name IN ('super_admin', 'admin')
    ON CONFLICT (role_id, permission) DO NOTHING;

    -- 4. The project permission on the central default-mode admin role.
    INSERT INTO public.auth_core__role_permission (role_id, permission)
    SELECT role.id, 'security.signals.project.view'
    FROM public.auth_core__role AS role
    WHERE role.mode = 'default' AND role.name = 'admin'
    ON CONFLICT (role_id, permission) DO NOTHING;

    -- 5. The Security auditor, three cases.
    SELECT id INTO found_role FROM public.auth_core__role
    WHERE mode = 'administration' AND name = 'security_auditor';
    IF found_role IS NULL THEN
        INSERT INTO public.auth_core__role (name, mode)
        VALUES ('security_auditor', 'administration')
        RETURNING id INTO found_role;
        INSERT INTO elitea_auth.admin_role_seeds (role_id, name, mode, marker, seeded_by)
        VALUES (found_role, 'security_auditor', 'administration', 'declared', this_file);
        has_seed := true;
    ELSE
        SELECT EXISTS (SELECT 1 FROM elitea_auth.admin_role_seeds WHERE role_id = found_role)
        INTO has_seed;
    END IF;

    IF has_seed THEN
        INSERT INTO public.auth_core__role_permission (role_id, permission)
        SELECT role.id, granted.permission
        FROM public.auth_core__role AS role
        CROSS JOIN (VALUES
            ('security.signals.view'),
            ('security.signals.project.view'),
            ('runs.evidence.read')
        ) AS granted(permission)
        WHERE role.mode = 'administration' AND role.id = found_role
        ON CONFLICT (role_id, permission) DO NOTHING;
    ELSE
        RAISE NOTICE '0322: the administration role security_auditor already exists and is not built-in; it is left unchanged and gets no grant';
    END IF;

    -- 6. legacyrbac reads the central grants only for a caller with no
    -- per-project rows (shared 0090). A project whose matrix was saved gets
    -- the project permission on its `admin` role here, as 0205 does.
    IF to_regclass('public.auth_core__project_role') IS NULL
       OR to_regclass('public.auth_core__project_role_permission') IS NULL THEN
        RETURN;
    END IF;

    INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission)
    SELECT DISTINCT saved.project_id, saved.role_id, 'security.signals.project.view'
    FROM (
        SELECT DISTINCT project_id, role_id
        FROM public.auth_core__project_role_permission
        WHERE role_id IS NOT NULL
    ) AS saved
    JOIN public.auth_core__project_role AS project_role
      ON project_role.id = saved.role_id
     AND project_role.project_id = saved.project_id
    WHERE project_role.name = 'admin'
    ON CONFLICT (project_id, role_id, permission) DO NOTHING;
END
$$;

-- 0291_scim_administration_role_bindings.sql — a SCIM group binding can name an
-- administration role as well as a project role (issue #2550, ADR-0059 R4.4a).
--
-- THE GAP. elitea_auth.scim_group_bindings (shared 0098) names one project
-- and one project role per group: `project_id` is NOT NULL. A deployment that
-- manages people in an identity provider wants its LLM managers and auditors to
-- come from a directory group, and an administration role has no project.
--
-- THE CHANGE. A `mode` column says what the binding gives:
--
--   project         the existing meaning: `role_name` is a role of the project
--                   `project_id` names (auth_core__project_role).
--   administration  `role_name` is a central administration role
--                   (auth_core__role, mode `administration`), and `project_id`
--                   is NULL.
--
-- A CHECK keeps the two shapes apart. Every existing row is a project binding:
-- the column default is `project`, and no other value is written here. A
-- project binding keeps its project, its role, its members and its id.
--
-- WHAT THE COLUMN DOES NOT SAY. Which administration roles a group may give is
-- decided at the write, not here: only a role with a seed row in
-- elitea_auth.admin_role_seeds marked `declared`, other than `super_admin` and
-- `admin` (internal/scimdirectory/admin_roles.go). The seed table belongs to
-- 0263 and may be absent on a database that runs this corpus alone, so no
-- foreign key or trigger reads it.
--
-- THE LEDGER. elitea_auth.scim_group_members keeps one row per (binding,
-- user). For an administration binding its `role_id` is the auth_core__role id
-- of the bound role. The row is what marks the person's assignment of that
-- role as managed by the binding: the assignment routes refuse to remove it,
-- and the answer names the binding. No column is added to
-- auth_core__user_role (ADR-0059 decision 8).
--
-- IDEMPOTENT throughout. No BEGIN/COMMIT: the ledgered runner executes each
-- file inside one transaction with its ledger row (migrate/runner.go apply).

ALTER TABLE elitea_auth.scim_group_bindings
    ADD COLUMN IF NOT EXISTS mode text NOT NULL DEFAULT 'project';

ALTER TABLE elitea_auth.scim_group_bindings
    ALTER COLUMN project_id DROP NOT NULL;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'scim_group_bindings_mode_shape'
          AND conrelid = 'elitea_auth.scim_group_bindings'::regclass
    ) THEN
        ALTER TABLE elitea_auth.scim_group_bindings
            ADD CONSTRAINT scim_group_bindings_mode_shape CHECK (
                (mode = 'project' AND project_id IS NOT NULL)
                OR (mode = 'administration' AND project_id IS NULL)
            );
    END IF;
END
$$;

COMMENT ON COLUMN elitea_auth.scim_group_bindings.mode IS
    'project: role_name is a role of project_id. administration: role_name is a '
    'central administration role and project_id is NULL (ADR-0059 R4.4a).';

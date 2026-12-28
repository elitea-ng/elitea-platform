-- The marker of the console assistant's hidden project (shared migration 0448),
-- for a test database that holds only the baseline projections. Every
-- enumeration of projects reads it, so a test that lists projects needs it
-- even when it seeds no hidden project.
CREATE SCHEMA IF NOT EXISTS elitea_auth;

CREATE TABLE IF NOT EXISTS elitea_auth.admin_assistant_project (
    singleton   boolean     PRIMARY KEY DEFAULT true CHECK (singleton),
    project_guid uuid       NOT NULL REFERENCES centry.project (id) ON DELETE CASCADE,
    ready_at    timestamptz,
    system_user_id uuid,
    created_at  timestamptz NOT NULL DEFAULT now()
);

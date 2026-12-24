-- 0418_inbound_webhook_directory.sql: which project owns an inbound webhook
-- (ADR-0069 decision 3; story 1 of epic 4546).
--
-- The address of a webhook is /api/v2/hooks/{webhookID}. It names no project,
-- so the route needs a place that says which tenant schema to read. This is
-- that place: one row per webhook, written in the same transaction as the
-- webhook row of the tenant schema (tenant 0272, inbound_webhooks). Nothing
-- else writes it.
--
--   webhook_id   the id of the webhook, a random version 4 uuid. The address.
--   project_id   the project that owns it. A number until the switch to
--                GUIDs (issue 4476), then converted with the other project
--                columns.
--
-- There is no foreign key to centry.project: a delete of a project removes
-- these rows in its own step (projectprovisioning, projectOwnedDeletes), as it
-- does for the other project-owned rows of elitea_runtime that carry no key.
--
-- No permission is added.

CREATE TABLE IF NOT EXISTS elitea_runtime.inbound_webhook_directory (
    webhook_id uuid        PRIMARY KEY,
    project_id bigint      NOT NULL CHECK (project_id > 0),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS inbound_webhook_directory_project_idx
    ON elitea_runtime.inbound_webhook_directory (project_id);

-- 0347_client_telemetry_recent.sql — the recent window of client error
-- reports (ADR-0058 §12 Client telemetry, issue #2698 E9.1c).
--
--   elitea_runtime.client_telemetry_recent   the newest accepted client error
--                             reports, for the admin console's Client health
--                             card (E9.12). Every field is the server's
--                             scrubbed value (POST /api/v2/telemetry/client);
--                             the stack and the breadcrumbs are not kept here.
--     received_at        when Main accepted the report.
--     client_kind        web, desktop or mobile: from the credential, never
--                        from the report.
--     app_version, platform, error_class, message, route_template,
--     support_reference  the scrubbed fields, within the route's bounds.
--     user_id            the person who sent it. It is the only personal
--                        data here: the account delete clears the person's
--                        rows in its own transaction (decision 7), through
--                        the index on user_id. No foreign key: the account
--                        table belongs to the bootstrap schema.
--
-- The window is bounded on every insert (repos.ClientTelemetryRecent): at
-- most 5 000 rows and 7 days, the oldest deleted first. A Postgres table,
-- not memory, so every Main replica reads the same window and the account
-- delete reaches it. No permission (the read route is E9.12's).
CREATE TABLE IF NOT EXISTS elitea_runtime.client_telemetry_recent (
    id                bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    received_at       timestamptz NOT NULL DEFAULT now(),
    client_kind       text        NOT NULL CHECK (client_kind IN ('web', 'desktop', 'mobile')),
    app_version       text        NOT NULL CHECK (octet_length(app_version) <= 64),
    platform          text        NOT NULL CHECK (octet_length(platform) <= 32),
    error_class       text        NOT NULL CHECK (octet_length(error_class) <= 128),
    message           text        NOT NULL CHECK (octet_length(message) <= 1024),
    route_template    text        CHECK (route_template IS NULL OR octet_length(route_template) <= 256),
    support_reference text        CHECK (support_reference IS NULL OR support_reference ~ '^[0-9a-f]{32}$'),
    user_id           bigint      NOT NULL CHECK (user_id > 0)
);

CREATE INDEX IF NOT EXISTS client_telemetry_recent_user_id
    ON elitea_runtime.client_telemetry_recent (user_id);

-- The trim on insert reads the window newest first and deletes by age.
CREATE INDEX IF NOT EXISTS client_telemetry_recent_received_at
    ON elitea_runtime.client_telemetry_recent (received_at, id);

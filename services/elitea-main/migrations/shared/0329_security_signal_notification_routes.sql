-- 0329_security_signal_notification_routes.sql — the notification routes of
-- the security signal ledger, their delivery ledger and their rate counters,
-- and the default route (ADR-0058 decision 9 and decision 8 rule 8, story
-- E5.6a, issue 2408).
--
--   elitea_runtime.security_signal_notification_routes
--       One row per route: which signals (a severity threshold, a minimum
--       confidence, optional categories and projects, whether floor-type and
--       derived signals are always eligible) reach whom (the recipients) on
--       which channels, with a rate cap per recipient per hour. The
--       recipients are ONE of:
--         permission  the holders of a central permission (administration-
--                     mode roles that grant it), recipient_permission;
--         roles       the holders of named administration-mode roles,
--                     recipient_roles;
--         users       named user ids, recipient_user_ids.
--       recipient_user_ids is the ONLY column of the three tables' routes row
--       that can hold a user id: there is no created_by or updated_by
--       column (a route change is audited by the admin audit middleware of
--       the routes API, E5.6d). Deleting a user removes the id from every
--       route (internal/securitysignal/notify, the account delete).
--
--   elitea_runtime.security_signal_notification_deliveries
--       One row per (route, signal, recipient, channel): the idempotency key
--       of one delivery. The delivery poller (E5.6b) claims a delivery with
--       INSERT ... ON CONFLICT DO NOTHING on the primary key, so two replicas,
--       or one after a restart, never send the same notification twice.
--       state is sent, suppressed (over the rate cap), pending_digest (the
--       email_digest channel, E5.7) or digested. signal_event_id is the
--       ledger row's event_id; no foreign key, because the ledger's retention
--       deletes rows on its own schedule.
--
--   elitea_runtime.security_signal_notification_counters
--       Per (route, recipient, hour, class): how many notifications were sent
--       and suppressed, and whether the one "more signals, open the console"
--       notice was sent. class 'floor' counts floor-type signals and
--       'standard' everything else, so floor types are counted against their
--       own cap (decision 9). hour_start is a whole UTC hour.
--
-- THE DEFAULT ROUTE (decision 9): `high` and `critical` signals of `medium`
-- confidence or above, every floor-type signal and every derived signal, to
-- the holders of the central view permission named below, on the bell and
-- email channels, at most 20 per recipient per hour. By rule 2 of decision 8
-- the holders include the platform administrators, so a deployment with no
-- Security auditor still has recipients. It is seeded here, in the migration
-- that creates the table, never from application start-up; a partial unique
-- index allows one default route, and a rerun adds none. A `high` signal of
-- `low` confidence matches no default route.
--
-- No permission, no grant. Idempotent. No BEGIN/COMMIT: the ledgered runner
-- wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_notification_routes (
    id                    bigserial PRIMARY KEY,
    name                  text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 128),
    enabled               boolean NOT NULL DEFAULT true,
    min_severity          text NOT NULL
                          CHECK (min_severity IN ('info', 'low', 'medium', 'high', 'critical')),
    min_confidence        text NOT NULL
                          CHECK (min_confidence IN ('low', 'medium', 'high')),
    -- Empty is every category.
    categories            text[] NOT NULL DEFAULT '{}'
                          CHECK (cardinality(categories) <= 32),
    -- Empty is every project and the platform partition (0).
    project_ids           bigint[] NOT NULL DEFAULT '{}'
                          CHECK (cardinality(project_ids) <= 256),
    include_floor_types   boolean NOT NULL DEFAULT true,
    include_derived       boolean NOT NULL DEFAULT true,
    recipient_kind        text NOT NULL CHECK (recipient_kind IN ('permission', 'roles', 'users')),
    recipient_permission  text CHECK (recipient_permission IS NULL OR length(recipient_permission) BETWEEN 1 AND 128),
    recipient_roles       text[] NOT NULL DEFAULT '{}' CHECK (cardinality(recipient_roles) <= 32),
    recipient_user_ids    bigint[] NOT NULL DEFAULT '{}' CHECK (cardinality(recipient_user_ids) <= 256),
    -- mobile_push is reserved for ADR-0046 delivery: the store refuses it until then.
    channels              text[] NOT NULL
                          CHECK (cardinality(channels) BETWEEN 1 AND 5
                                 AND channels <@ ARRAY['bell', 'email', 'email_digest', 'web_push', 'mobile_push']::text[]),
    rate_cap_per_hour     integer NOT NULL DEFAULT 20 CHECK (rate_cap_per_hour BETWEEN 1 AND 1000),
    is_default            boolean NOT NULL DEFAULT false,
    created_at            timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at            timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- The recipients are one of the three kinds, and only that kind's
    -- column is set (an emptied list is allowed: such a route reaches
    -- nobody until it is edited, E5.6d).
    CONSTRAINT security_signal_notification_routes_recipients CHECK (
        (recipient_kind = 'permission' AND recipient_permission IS NOT NULL
             AND cardinality(recipient_roles) = 0 AND cardinality(recipient_user_ids) = 0)
     OR (recipient_kind = 'roles' AND recipient_permission IS NULL
             AND cardinality(recipient_user_ids) = 0)
     OR (recipient_kind = 'users' AND recipient_permission IS NULL
             AND cardinality(recipient_roles) = 0)
    )
);

-- At most one default route.
CREATE UNIQUE INDEX IF NOT EXISTS security_signal_notification_routes_one_default
    ON elitea_runtime.security_signal_notification_routes (is_default)
    WHERE is_default;

-- The account delete finds the routes that name a user.
CREATE INDEX IF NOT EXISTS security_signal_notification_routes_user_ids
    ON elitea_runtime.security_signal_notification_routes USING gin (recipient_user_ids);

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_notification_deliveries (
    route_id           bigint NOT NULL
                       REFERENCES elitea_runtime.security_signal_notification_routes (id) ON DELETE CASCADE,
    signal_event_id    uuid NOT NULL,
    recipient_user_id  bigint NOT NULL CHECK (recipient_user_id > 0),
    channel            text NOT NULL
                       CHECK (channel IN ('bell', 'email', 'email_digest', 'web_push', 'mobile_push')),
    state              text NOT NULL
                       CHECK (state IN ('sent', 'suppressed', 'pending_digest', 'digested')),
    created_at         timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at         timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT security_signal_notification_deliveries_pkey
        PRIMARY KEY (route_id, signal_event_id, recipient_user_id, channel)
);

-- The account delete and the digest (E5.7) read a recipient's rows.
CREATE INDEX IF NOT EXISTS security_signal_notification_deliveries_recipient
    ON elitea_runtime.security_signal_notification_deliveries (recipient_user_id, state);

-- Retention of the delivery ledger reads by age.
CREATE INDEX IF NOT EXISTS security_signal_notification_deliveries_created
    ON elitea_runtime.security_signal_notification_deliveries (created_at);

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_notification_counters (
    route_id           bigint NOT NULL
                       REFERENCES elitea_runtime.security_signal_notification_routes (id) ON DELETE CASCADE,
    recipient_user_id  bigint NOT NULL CHECK (recipient_user_id > 0),
    hour_start         timestamptz NOT NULL
                       CHECK (extract(epoch FROM hour_start) % 3600 = 0),
    class              text NOT NULL CHECK (class IN ('floor', 'standard')),
    sent               integer NOT NULL DEFAULT 0 CHECK (sent >= 0),
    suppressed         integer NOT NULL DEFAULT 0 CHECK (suppressed >= 0),
    more_notice_sent   boolean NOT NULL DEFAULT false,
    CONSTRAINT security_signal_notification_counters_pkey
        PRIMARY KEY (route_id, recipient_user_id, hour_start, class)
);

CREATE INDEX IF NOT EXISTS security_signal_notification_counters_recipient
    ON elitea_runtime.security_signal_notification_counters (recipient_user_id);

CREATE INDEX IF NOT EXISTS security_signal_notification_counters_hour
    ON elitea_runtime.security_signal_notification_counters (hour_start);

-- The default route, once. The partial unique index above makes a second
-- default impossible; the NOT EXISTS makes a rerun write nothing.
INSERT INTO elitea_runtime.security_signal_notification_routes (
    name, enabled, min_severity, min_confidence, categories, project_ids,
    include_floor_types, include_derived, recipient_kind, recipient_permission,
    channels, rate_cap_per_hour, is_default)
SELECT 'Default security route', true, 'high', 'medium', '{}', '{}',
       true, true, 'permission', 'security.signals.view',
       ARRAY['bell', 'email']::text[], 20, true
WHERE NOT EXISTS (
    SELECT 1 FROM elitea_runtime.security_signal_notification_routes WHERE is_default
);

-- The security signal read API (E5.2a, issue 2404) lists the whole ledger
-- newest first with a keyset cursor on (occurred_at, id) when no project is
-- named. The ledger's indexes all lead with a filter column, so without this
-- one every unfiltered page would sort the whole ledger.
-- A corpus without the ledger (0294) skips the index, as 0323 skips its
-- column.
DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signals') IS NULL THEN
        RAISE NOTICE '0329: security_signals absent, no read API index to add';
        RETURN;
    END IF;
    CREATE INDEX IF NOT EXISTS security_signals_time_id
        ON elitea_runtime.security_signals (occurred_at DESC, id DESC);
END
$$;

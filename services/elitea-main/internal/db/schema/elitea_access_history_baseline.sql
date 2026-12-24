-- SQLC compiler input for the two tables the Access history reads beside the
-- role grants (admin_access_history.sql; ADR-0059 R3.17, issue 2621).
--
-- This file is NOT a runtime migration and MUST NOT be executed by service
-- startup. The target-schema authorities are
-- migrations/shared/0269_admin_elevations.sql (with 0280) for the elevation
-- ledger, and internal/infra/db/migrations/001_initial.sql (with shared 0268)
-- for the admin audit trail. Only the columns the history reads are declared.

CREATE TABLE elitea_auth.admin_elevations (
    id                  uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id             uuid        NOT NULL,
    browser_session_ref bigint      NOT NULL,
    level               text,
    path                text        NOT NULL,
    reason_code         text        NOT NULL,
    reason              text        NOT NULL,
    ticket              text,
    requester_user_id   uuid        NOT NULL,
    approver_user_id    uuid,
    requested_at        timestamptz NOT NULL,
    decision            text,
    decided_at          timestamptz,
    started_at          timestamptz,
    expires_at          timestamptz,
    ended_at            timestamptz,
    end_reason          text,
    review_state        text,
    duration_minutes    integer,
    denial_reason_code  text
);

CREATE TABLE centry.audit_events (
    id               bigserial     PRIMARY KEY,
    timestamp        timestamptz   NOT NULL DEFAULT now(),
    -- The number stays: a sealed row is never changed. A row written after the switch
    -- (shared 0432 and its follow-up) has user_guid and no number.
    user_id          integer,
    user_guid        uuid,
    user_email       varchar(256),
    project_id       integer,
    project_guid     uuid,
    action           varchar(512)  NOT NULL,
    http_method      varchar(10),
    http_route       varchar(512),
    status_code      smallint,
    elevation_id     uuid,
    credential_kind  text,
    central_override boolean,
    reason_code      text,
    actor_label      varchar(256),
    entity_type      varchar(32),
    acting_roles     text[]
);

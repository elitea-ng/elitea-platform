-- 0404_credential_governance_mode.sql — the credential governance runtime
-- mode Off / Audit only / Enforce (ADR-0039 Amendment 2, story 1, epic #4224).
--
--   credential_governance_changes  the history of the mode, and the one
--                                  pending request. Every change of the
--                                  mode or of the revision the deployment
--                                  runs is a row: who proposed it, who
--                                  confirmed it, why, and the boot
--                                  generation it was made under.
--   credential_governance_state    one row: the stored mode and the revision
--                                  the last change named. A constraint
--                                  trigger makes it impossible to move the
--                                  mode without an applied history row of
--                                  the same transaction.
--   credential_would_deny          the aggregate of what Enforce would have
--                                  refused, written by the Audit only
--                                  evaluation (a later story). It follows
--                                  the security_audit retention class.
--
-- The tables stay EMPTY with ELITEA_ENTERPRISE_CREDENTIAL_GOVERNANCE_ENABLED
-- off: no code reads or writes them then. A missing or unreadable state row
-- is read as Enforce with the boot revision, so an upgrade changes nothing.
--
-- Two permissions, models.credential_governance.mode.manage (propose,
-- cancel) and models.credential_governance.mode.approve (confirm, decline),
-- are granted to super_admin and admin in the administration mode, as 0195
-- granted retention.manage. No project role carries them. A new central
-- permission needs its own seeding migration, so this file writes them.
--
-- Additive only; no change to an existing table. Idempotent throughout. No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE TABLE IF NOT EXISTS elitea_runtime.credential_governance_changes (
    id                            uuid PRIMARY KEY,
    -- Orders the applied changes: the state row names the newest one.
    seq                           bigint GENERATED ALWAYS AS IDENTITY,
    -- NULL for the seed row of a first boot.
    from_mode                     text NULL CHECK (from_mode IN ('off', 'audit', 'enforce')),
    to_mode                       text NOT NULL CHECK (to_mode IN ('off', 'audit', 'enforce')),
    from_revision_id              text NULL REFERENCES elitea_identity.credential_policy_revisions (id),
    to_revision_id                text NOT NULL REFERENCES elitea_identity.credential_policy_revisions (id),
    -- Free text, kept here and never in an audit event (the event carries
    -- its SHA-256 and this row's id).
    change_note                   text NOT NULL CHECK (char_length(change_note) BETWEEN 10 AND 1000),
    proposed_by                   text NOT NULL CHECK (length(proposed_by) BETWEEN 1 AND 256),
    confirmed_by                  text NULL CHECK (confirmed_by IS NULL OR length(confirmed_by) BETWEEN 1 AND 256),
    source                        text NOT NULL CHECK (source IN ('console', 'boot')),
    state                         text NOT NULL CHECK (state IN ('pending', 'applied', 'declined', 'expired', 'cancelled')),
    boot_generation               bigint NOT NULL DEFAULT 0 CHECK (boot_generation >= 0),
    preflight_digest              bytea NULL CHECK (preflight_digest IS NULL OR octet_length(preflight_digest) = 32),
    preflight_summary             text NULL CHECK (preflight_summary IS NULL OR char_length(preflight_summary) <= 4000),
    acknowledged_would_deny_count bigint NULL CHECK (acknowledged_would_deny_count IS NULL OR acknowledged_would_deny_count >= 0),
    audit_chain_position          bigint NULL CHECK (audit_chain_position IS NULL OR audit_chain_position >= 0),
    proposed_at                   timestamptz NOT NULL DEFAULT clock_timestamp(),
    decided_at                    timestamptz NULL,
    expires_at                    timestamptz NULL,
    -- The confirmer is another person than the proposer. A boot change has
    -- no second person: the operator holds the keys.
    CONSTRAINT credential_governance_changes_second_person
        CHECK (source = 'boot' OR confirmed_by IS NULL OR confirmed_by <> proposed_by),
    -- Only Off to Audit only applies without a confirmer, besides a boot change.
    CONSTRAINT credential_governance_changes_applied_confirmed
        CHECK (state <> 'applied' OR source = 'boot' OR confirmed_by IS NOT NULL
               OR (from_mode = 'off' AND to_mode = 'audit')),
    CONSTRAINT credential_governance_changes_decided
        CHECK ((state = 'pending') = (decided_at IS NULL))
);

CREATE UNIQUE INDEX IF NOT EXISTS credential_governance_changes_seq
    ON elitea_runtime.credential_governance_changes (seq);

-- One request may be pending at a time.
CREATE UNIQUE INDEX IF NOT EXISTS credential_governance_changes_one_pending
    ON elitea_runtime.credential_governance_changes ((true))
    WHERE state = 'pending';

-- The highest generation the history records (boot rule 1 of A2.4).
CREATE INDEX IF NOT EXISTS credential_governance_changes_generation
    ON elitea_runtime.credential_governance_changes (boot_generation DESC);

-- The history is append-only. A pending request may become declined,
-- expired, cancelled or applied once; every other row never changes.
CREATE OR REPLACE FUNCTION elitea_runtime.credential_governance_changes_guard()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'credential governance history rows are never deleted';
    END IF;
    IF OLD.state <> 'pending' THEN
        RAISE EXCEPTION 'credential governance history row % is final', OLD.id;
    END IF;
    IF NEW.id <> OLD.id OR NEW.seq <> OLD.seq
       OR NEW.from_mode IS DISTINCT FROM OLD.from_mode OR NEW.to_mode <> OLD.to_mode
       OR NEW.from_revision_id IS DISTINCT FROM OLD.from_revision_id
       OR NEW.to_revision_id <> OLD.to_revision_id
       OR NEW.change_note <> OLD.change_note OR NEW.proposed_by <> OLD.proposed_by
       OR NEW.source <> OLD.source OR NEW.proposed_at <> OLD.proposed_at THEN
        RAISE EXCEPTION 'credential governance history row % keeps what was proposed', OLD.id;
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS credential_governance_changes_guard
    ON elitea_runtime.credential_governance_changes;
CREATE TRIGGER credential_governance_changes_guard
    BEFORE UPDATE OR DELETE ON elitea_runtime.credential_governance_changes
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.credential_governance_changes_guard();

CREATE TABLE IF NOT EXISTS elitea_runtime.credential_governance_state (
    -- One row, whatever the writer does.
    id                 uuid PRIMARY KEY DEFAULT '5c1d0f3e-7a44-4c52-9b0e-0a6f2f4c9d01'
                       CHECK (id = '5c1d0f3e-7a44-4c52-9b0e-0a6f2f4c9d01'),
    mode               text NOT NULL CHECK (mode IN ('off', 'audit', 'enforce')),
    policy_revision_id text NOT NULL REFERENCES elitea_identity.credential_policy_revisions (id),
    -- Raised by one with every change: the epoch of the invalidation message.
    version            bigint NOT NULL CHECK (version >= 1),
    last_change_id     uuid NOT NULL REFERENCES elitea_runtime.credential_governance_changes (id),
    boot_generation    bigint NOT NULL DEFAULT 0 CHECK (boot_generation >= 0),
    updated_at         timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- A PostgreSQL CHECK cannot read another table, so the integrity of the
-- state row is a constraint trigger: the row named by last_change_id is an
-- applied change whose target mode and revision equal the row's, and no
-- later applied change exists. No UPDATE moves the mode without a history
-- row of the same transaction.
CREATE OR REPLACE FUNCTION elitea_runtime.credential_governance_state_check()
RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    change elitea_runtime.credential_governance_changes%ROWTYPE;
    newest bigint;
BEGIN
    SELECT * INTO change FROM elitea_runtime.credential_governance_changes
    WHERE id = NEW.last_change_id;
    IF NOT FOUND OR change.state <> 'applied' THEN
        RAISE EXCEPTION 'the credential governance state names a change that is not applied';
    END IF;
    IF change.to_mode <> NEW.mode OR change.to_revision_id <> NEW.policy_revision_id THEN
        RAISE EXCEPTION 'the credential governance state differs from the change it names';
    END IF;
    SELECT max(seq) INTO newest FROM elitea_runtime.credential_governance_changes
    WHERE state = 'applied';
    IF newest <> change.seq THEN
        RAISE EXCEPTION 'a later credential governance change is applied';
    END IF;
    IF TG_OP = 'UPDATE' AND NEW.version <= OLD.version THEN
        RAISE EXCEPTION 'the credential governance state version only goes up';
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS credential_governance_state_check
    ON elitea_runtime.credential_governance_state;
CREATE CONSTRAINT TRIGGER credential_governance_state_check
    AFTER INSERT OR UPDATE ON elitea_runtime.credential_governance_state
    DEFERRABLE INITIALLY IMMEDIATE
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.credential_governance_state_check();

CREATE TABLE IF NOT EXISTS elitea_runtime.credential_would_deny (
    id                     uuid PRIMARY KEY,
    tenant_project_id      bigint NOT NULL CHECK (tenant_project_id > 0),
    application_version_id bigint NOT NULL DEFAULT 0 CHECK (application_version_id >= 0),
    -- 0 for a would-deny of the run and not of one toolkit.
    toolkit_id             bigint NOT NULL DEFAULT 0 CHECK (toolkit_id >= 0),
    -- The sorted reason codes, joined by a comma: the key of the aggregate.
    reason_key             text NOT NULL CHECK (reason_key ~ '^[a-z0-9][a-z0-9_.:,-]{0,1023}$'),
    first_seen             timestamptz NOT NULL DEFAULT clock_timestamp(),
    last_seen              timestamptz NOT NULL DEFAULT clock_timestamp(),
    occurrences            bigint NOT NULL DEFAULT 1 CHECK (occurrences >= 1),
    last_execution_id      text NULL CHECK (last_execution_id IS NULL OR length(last_execution_id) BETWEEN 1 AND 128),
    CONSTRAINT credential_would_deny_key
        UNIQUE (tenant_project_id, application_version_id, toolkit_id, reason_key)
);

CREATE INDEX IF NOT EXISTS credential_would_deny_last_seen
    ON elitea_runtime.credential_would_deny (last_seen DESC);

DO $$
BEGIN
    IF to_regclass('public.auth_core__role') IS NULL
       OR to_regclass('public.auth_core__role_permission') IS NULL THEN
        RAISE NOTICE '0404: auth_core tables absent, nothing to grant';
        RETURN;
    END IF;

    INSERT INTO public.auth_core__role_permission (role_id, permission)
    SELECT role.id, grant_row.permission
    FROM public.auth_core__role AS role
    CROSS JOIN (VALUES ('models.credential_governance.mode.manage'),
                       ('models.credential_governance.mode.approve')) AS grant_row(permission)
    WHERE role.mode = 'administration' AND role.name IN ('super_admin', 'admin')
    ON CONFLICT (role_id, permission) DO NOTHING;
END
$$;

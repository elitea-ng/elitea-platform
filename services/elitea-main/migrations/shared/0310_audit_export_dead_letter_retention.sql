-- 0310_audit_export_dead_letter_retention.sql — export dead letters get a
-- stream, a project and a retention class (ADR-0058 decision 7 "Export dead
-- letters", issue #2483, E11.3).
--
--   audit_export_dead_letter_classes  the explicit table stream -> data
--                             class: a dead letter follows the retention of
--                             its source data class. admin_audit ->
--                             admin_audit, run_steps -> step_record,
--                             security_audit -> security_audit. A relay
--                             stream added later adds its row here in its
--                             own migration (the signal stream of E0.8a,
--                             #2335: security_signal); a test in
--                             internal/auditexport fails while a relay
--                             stream has none. elitea-scheduler's dead-letter
--                             sweep (internal/deadletterretention) reads it.
--   audit_export_dead_letters
--     stream                  the relay stream of the refused event
--                             (admin_audit, run_steps, security_audit).
--                             Back-filled from the source_ref prefix
--                             (admin_audit:, run_step:, security_audit:).
--     project_id              the envelope's tenant.project_id; NULL for a
--                             platform event (none, or 0: the platform
--                             partition of the security audit chain). Project
--                             deletion deletes the project's dead letters by
--                             it.
--     index (project_id, dead_lettered_at), next to the existing
--     (dead_lettered_at), and (stream, dead_lettered_at) for the sweep,
--     which deletes one class's streams by age.
--
-- The relay (internal/auditexport, DeadLetterRecorder) writes both columns.
-- A replica of the previous release, still running during a rolling
-- upgrade, writes neither: a BEFORE INSERT trigger fills each column it left
-- NULL with the same derivation as the back-fill, so stream stays NOT NULL
-- and that replica's dead letters still follow their class.
--
-- No personal data is added: stream and project_id repeat what the stored
-- envelope already holds.
--
-- Data-preserving and idempotent. No BEGIN/COMMIT: the ledgered runner wraps
-- the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_export_dead_letter_classes (
    stream     text PRIMARY KEY CHECK (stream ~ '^[a-z_]{1,64}$'),
    data_class text NOT NULL CHECK (data_class ~ '^[a-z_]{1,64}$')
);

COMMENT ON TABLE elitea_runtime.audit_export_dead_letter_classes IS
    'The retention class each export relay stream''s dead letters follow (migration 0310, issue 2483).';

INSERT INTO elitea_runtime.audit_export_dead_letter_classes (stream, data_class)
VALUES ('admin_audit', 'admin_audit'),
       ('run_steps', 'step_record'),
       ('security_audit', 'security_audit')
ON CONFLICT (stream) DO NOTHING;

-- The stream of a source_ref ("<source>:<row id>"): the relay stream that
-- carries that source. A prefix no relay writes keeps its own name when it
-- is a valid stream name, and is 'unknown' otherwise; neither has a class,
-- so the sweep keeps such rows (only a hand edit writes one).
CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_dead_letter_stream(source_ref text) RETURNS text
    LANGUAGE sql IMMUTABLE
AS $fn$
    SELECT CASE split_part(source_ref, ':', 1)
               WHEN 'admin_audit' THEN 'admin_audit'
               WHEN 'run_step' THEN 'run_steps'
               WHEN 'security_audit' THEN 'security_audit'
               ELSE CASE WHEN split_part(source_ref, ':', 1) ~ '^[a-z_]{1,64}$'
                         THEN split_part(source_ref, ':', 1) ELSE 'unknown' END
           END
$fn$;

-- The project of a stored envelope: tenant.project_id when it is a positive
-- integer that fits a bigint, NULL otherwise (no tenant, null, or 0).
CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_dead_letter_project(event jsonb) RETURNS bigint
    LANGUAGE sql IMMUTABLE
AS $fn$
    SELECT CASE WHEN jsonb_typeof(event #> '{tenant,project_id}') = 'number'
                 AND (event #>> '{tenant,project_id}') ~ '^[1-9][0-9]{0,17}$'
                THEN (event #>> '{tenant,project_id}')::bigint END
$fn$;

ALTER TABLE elitea_runtime.audit_export_dead_letters
    ADD COLUMN IF NOT EXISTS stream text CHECK (stream ~ '^[a-z_]{1,64}$');
ALTER TABLE elitea_runtime.audit_export_dead_letters
    ADD COLUMN IF NOT EXISTS project_id bigint;

UPDATE elitea_runtime.audit_export_dead_letters
   SET stream = elitea_runtime.audit_export_dead_letter_stream(source_ref)
 WHERE stream IS NULL;
UPDATE elitea_runtime.audit_export_dead_letters
   SET project_id = elitea_runtime.audit_export_dead_letter_project(event)
 WHERE project_id IS NULL AND elitea_runtime.audit_export_dead_letter_project(event) IS NOT NULL;

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_dead_letter_fill() RETURNS trigger
    LANGUAGE plpgsql
AS $fn$
BEGIN
    IF NEW.stream IS NULL THEN
        NEW.stream := elitea_runtime.audit_export_dead_letter_stream(NEW.source_ref);
    END IF;
    IF NEW.project_id IS NULL THEN
        NEW.project_id := elitea_runtime.audit_export_dead_letter_project(NEW.event);
    END IF;
    RETURN NEW;
END
$fn$;

DROP TRIGGER IF EXISTS audit_export_dead_letter_fill ON elitea_runtime.audit_export_dead_letters;
CREATE TRIGGER audit_export_dead_letter_fill
    BEFORE INSERT ON elitea_runtime.audit_export_dead_letters
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.audit_export_dead_letter_fill();

ALTER TABLE elitea_runtime.audit_export_dead_letters ALTER COLUMN stream SET NOT NULL;

CREATE INDEX IF NOT EXISTS audit_export_dead_letters_project_time
    ON elitea_runtime.audit_export_dead_letters (project_id, dead_lettered_at);

CREATE INDEX IF NOT EXISTS audit_export_dead_letters_stream_time
    ON elitea_runtime.audit_export_dead_letters (stream, dead_lettered_at);

-- 0306_security_signal_link_cutover.sql — where each security signal ledger
-- partition's signed epoch links begin (ADR-0058 decision 4 "Ledger", story
-- E0.7b, issue 2332).
--
-- From E0.7b on, every new epoch of a partition starts with a signed link
-- row (chain.epoch_link) that records the previous epoch's last hash and
-- length. Epochs opened before it start with a signal. The verifier accepts
-- such an epoch (as "legacy") only below the partition's first linked
-- epoch, recorded here, so an unlinked epoch written later is a break even
-- after retention deleted every linked epoch before it.
--
--   elitea_runtime.security_signal_link_cutover
--       One row per partition that had opened a second epoch when this
--       migration ran: first_linked_epoch is its head epoch plus one. A
--       partition without a row (every partition created later, and one
--       still in epoch 1) has links from epoch 2.
--
-- FROZEN. The rows are written once, here. A trigger refuses every INSERT,
-- UPDATE and TRUNCATE after that, and a DELETE unless
-- elitea_runtime.security_signal_head_deletable(partition) admits it (the
-- project deletion seam of shared 0294, E0.16a).
--
-- No foreign key to centry.project (0071, 0073 and 0098 say why).
-- Idempotent: the rows are written only when the table is created. No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signal_link_cutover') IS NULL THEN
        CREATE TABLE elitea_runtime.security_signal_link_cutover (
            partition          text PRIMARY KEY CHECK (partition ~ '^(0|[1-9][0-9]{0,18})$'),
            first_linked_epoch bigint NOT NULL CHECK (first_linked_epoch >= 2),
            recorded_at        timestamptz NOT NULL DEFAULT clock_timestamp()
        );
        IF to_regclass('elitea_runtime.security_signal_heads') IS NOT NULL THEN
            INSERT INTO elitea_runtime.security_signal_link_cutover (partition, first_linked_epoch)
            SELECT partition, epoch + 1
              FROM elitea_runtime.security_signal_heads
             WHERE epoch >= 2;
        END IF;
    END IF;
END
$$;

CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_link_cutover_frozen()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF coalesce(elitea_runtime.security_signal_head_deletable(OLD.partition), false) THEN
            RETURN OLD;
        END IF;
    END IF;
    RAISE EXCEPTION 'security signal link cutover rows are written once by migration 0306'
        USING ERRCODE = 'integrity_constraint_violation';
END
$$;

DROP TRIGGER IF EXISTS security_signal_link_cutover_frozen ON elitea_runtime.security_signal_link_cutover;
CREATE TRIGGER security_signal_link_cutover_frozen
    BEFORE INSERT OR UPDATE OR DELETE ON elitea_runtime.security_signal_link_cutover
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.security_signal_link_cutover_frozen();

DROP TRIGGER IF EXISTS security_signal_link_cutover_no_truncate ON elitea_runtime.security_signal_link_cutover;
CREATE TRIGGER security_signal_link_cutover_no_truncate
    BEFORE TRUNCATE ON elitea_runtime.security_signal_link_cutover
    FOR EACH STATEMENT EXECUTE FUNCTION elitea_runtime.security_signal_link_cutover_frozen();

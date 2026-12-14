-- 0390_security_audit_catchup_start.sql — where an existing security_audit
-- export position that never settled anything starts, now that a sink
-- catches up from the durable store (ADR-0058 section 6 "Export sinks",
-- issue 3628).
--
-- A sink's security_audit position on a partition
-- (elitea_runtime.audit_export_cursors, stream security_audit) used to start
-- at 0: the outbox offered only rows not yet exported, so nothing older was
-- sent. A sink that is behind (it was not served while the outbox exported
-- rows) is now sent the durable store's rows above its position
-- (elitea_identity.security_audit_events). A position still at 0 would
-- therefore replay the partition's whole history. New positions start after
-- the partition's last row written before the sink started (its creation,
-- or an operator sink's last change), and never
-- after a row still pending in the outbox (the export's
-- securityCursorStartSQL); this moves every existing position still at 0 to
-- the same start. A position that settled anything is not touched: what
-- lies above it was written while the sink existed and is owed to it.
--
-- Data only, on the positions of one stream. Idempotent: a position it
-- moved is no longer at 0, and one it leaves at 0 has nothing older than
-- its sink. A database without the sink records (0305), the positions or
-- the security audit store (a history replayed up to an earlier release,
-- as the 0305 upgrade tests do) has no position to move: the statement
-- runs only when every table it reads exists. No permission. No
-- BEGIN/COMMIT: the ledgered runner wraps each file.
DO $$
BEGIN
    IF to_regclass('elitea_runtime.audit_export_cursors') IS NULL
       OR to_regclass('elitea_runtime.audit_export_sinks') IS NULL
       OR to_regclass('elitea_runtime.security_audit_outbox') IS NULL
       OR to_regclass('elitea_identity.security_audit_events') IS NULL THEN
        RETURN;
    END IF;
    UPDATE elitea_runtime.audit_export_cursors AS c
       SET last_id = least(
               coalesce((SELECT d.partition_seq FROM elitea_identity.security_audit_events d
                          WHERE d.partition_key = c.partition_key
                            AND d.created_at < (CASE WHEN k.origin = 'operator' THEN greatest(k.created_at, k.updated_at) ELSE k.created_at END)
                          ORDER BY d.partition_seq DESC LIMIT 1), 0),
               coalesce((SELECT min(o.partition_seq) - 1 FROM elitea_runtime.security_audit_outbox o
                          WHERE o.partition_key = c.partition_key AND o.exported_at IS NULL), 9223372036854775807)),
           updated_at = clock_timestamp()
      FROM elitea_runtime.audit_export_sinks AS k
     WHERE k.id = c.sink_id
       AND c.stream = 'security_audit'
       AND c.partition_key <> ''
       AND c.last_id = 0;
END
$$;

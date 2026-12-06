-- 0313_audit_export_sink_signal_switch.sql — the per-sink security signal
-- switch (ADR-0058 decision 6, issue #2633 E0.8b).
--
--   audit_export_sinks.signals_enabled  nullable. NULL is unset. For an
--                             implicit environment sink (otlp, webhook)
--                             the effective switch is the variable
--                             ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED when it is
--                             set, else this column when it is not NULL,
--                             else seeded_fresh (on for a fresh install, off
--                             for an upgrade). Administrator and operator
--                             sinks of E4.1 and E4.3 use the same column.
--                             The whole-feature gate
--                             ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED still
--                             comes first: with it false no signal leaves on
--                             any sink, whatever this column says.
--
-- No personal data. A nullable column with no default is a catalogue change:
-- no row is rewritten.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file.

ALTER TABLE elitea_runtime.audit_export_sinks
    ADD COLUMN IF NOT EXISTS signals_enabled boolean;

COMMENT ON COLUMN elitea_runtime.audit_export_sinks.signals_enabled IS
    'Per-sink security signal switch (ADR-0058 E0.8b). NULL: unset, the sink falls back to seeded_fresh.';

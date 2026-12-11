-- 0378_audit_export_sink_filters.sql — the per-sink filter and content
-- level of elitea_runtime.audit_export_sinks (ADR-0058 section 6 "Filters
-- per sink", issue #2660, E4.1b).
--
--   audit_export_sinks.filter_sources     the sources a sink receives
--                             (security_audit, admin_audit, run_step,
--                             security_signal); NULL or empty is every source.
--   audit_export_sinks.min_severity       the lowest signal severity a sink
--                             receives; default low, so a new sink receives
--                             no info signal.
--   audit_export_sinks.filter_categories  the signal categories a sink
--                             receives; NULL or empty is every category.
--   audit_export_sinks.filter_projects    the projects whose signals a sink
--                             receives; NULL or empty is every project and
--                             the platform partition.
--   audit_export_sinks.filter_types       signal types a sink receives
--                             whatever min_severity and filter_categories
--                             say; resource.rate_limited and
--                             sandbox.resource_kill reach a sink only when
--                             named here.
--   audit_export_sinks.content_level      metadata (default); reference and
--                             excerpt are later stories (E7.1, E7.2).
--
-- The values are validated in Go (internal/auditexport/filter.go); the
-- database checks only their shape. A floor type, a chain checkpoint and a
-- chain link pass every filter: that rule is code, never a row.
--
-- The records that exist before this migration keep exactly what they
-- received: min_severity info and filter_types naming the two types a new
-- sink does not receive by default. Only a sink created after the upgrade
-- gets the defaults. No position, counter or switch is touched.
--
-- The filter is read on every pass and is not a build column: the version
-- trigger of 0371 is unchanged, so a filter change rebuilds no sink.
--
-- A database without audit_export_sinks (a template built without 0305) is
-- left unchanged. Additive and idempotent. No BEGIN/COMMIT: the ledgered
-- runner wraps the file.

DO $$
DECLARE
    upgraded boolean;
BEGIN
IF to_regclass('elitea_runtime.audit_export_sinks') IS NULL THEN
    RAISE NOTICE '0378: elitea_runtime.audit_export_sinks absent (shared 0305), nothing to add to';
    RETURN;
END IF;

-- The first run of this file on this database: the records already there
-- are kept at what they received.
upgraded := NOT EXISTS (SELECT 1 FROM information_schema.columns
                         WHERE table_schema = 'elitea_runtime' AND table_name = 'audit_export_sinks'
                           AND column_name = 'min_severity');

ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS filter_sources text[];
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS min_severity text NOT NULL DEFAULT 'low';
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS filter_categories text[];
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS filter_projects bigint[];
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS filter_types text[];
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS content_level text NOT NULL DEFAULT 'metadata';

IF upgraded THEN
    UPDATE elitea_runtime.audit_export_sinks
       SET min_severity = 'info',
           filter_types = ARRAY['resource.rate_limited', 'sandbox.resource_kill']::text[];
END IF;

IF NOT EXISTS (SELECT 1 FROM pg_constraint
                WHERE conrelid = 'elitea_runtime.audit_export_sinks'::regclass
                  AND conname = 'audit_export_sinks_filter_shape_check') THEN
    ALTER TABLE elitea_runtime.audit_export_sinks
        ADD CONSTRAINT audit_export_sinks_filter_shape_check CHECK (
            min_severity IN ('info', 'low', 'medium', 'high', 'critical')
            AND content_level ~ '^[a-z0-9_]{1,32}$'
            AND coalesce(cardinality(filter_sources), 0) <= 16
            AND coalesce(cardinality(filter_categories), 0) <= 64
            AND coalesce(cardinality(filter_projects), 0) <= 1000
            AND coalesce(cardinality(filter_types), 0) <= 256);
END IF;

COMMENT ON COLUMN elitea_runtime.audit_export_sinks.min_severity IS
    'The lowest signal severity the sink receives (effective severity); default low (ADR-0058 E4.1b, issue 2660). Floor types pass whatever it says.';
COMMENT ON COLUMN elitea_runtime.audit_export_sinks.filter_types IS
    'Signal types the sink receives whatever min_severity and filter_categories say; resource.rate_limited and sandbox.resource_kill only when named here (ADR-0058 E4.1b).';
COMMENT ON COLUMN elitea_runtime.audit_export_sinks.content_level IS
    'The content level of the sink: metadata (default); reference and excerpt are ADR-0058 E7.1 and E7.2.';
END
$$;

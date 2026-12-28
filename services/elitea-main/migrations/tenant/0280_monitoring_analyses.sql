-- 0280_monitoring_analyses.sql — the record of each "Analyze with AI" on real
-- traffic (ADR-0040 Amendment 1, A1.10; issue 4130).
--
-- One row per analysis that was asked for: the run it read, who asked and when.
-- It counts against max_analyses_per_project_per_day. It holds NO text: not a
-- finding, not a turn, not an instruction. The analysis goes back to the person
-- who asked and is not stored, so nothing here is chat-derived and nothing needs
-- erasing with a conversation. A row goes with its run.
--
-- The two id columns take their type from monitoring_runs, as the switch to
-- GUIDs may or may not have run (see 0277). No permission here: the analysis
-- route uses models.applications.evaluation.monitoring.analyze (shared 0410).
--
-- IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps each file in one
-- transaction.

SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    run_type  text;
    user_type text;
BEGIN
    SELECT format_type(a.atttypid, a.atttypmod) INTO run_type
      FROM pg_attribute AS a
     WHERE a.attrelid = to_regclass(quote_ident(current_schema()) || '.monitoring_runs')
       AND a.attname = 'id' AND a.attnum > 0 AND NOT a.attisdropped;
    SELECT format_type(a.atttypid, a.atttypmod) INTO user_type
      FROM pg_attribute AS a
     WHERE a.attrelid = to_regclass(quote_ident(current_schema()) || '.monitoring_runs')
       AND a.attname = 'created_by' AND a.attnum > 0 AND NOT a.attisdropped;
    IF run_type IS NULL OR user_type IS NULL
       OR run_type NOT IN ('bigint', 'uuid') OR user_type NOT IN ('bigint', 'uuid') THEN
        RAISE EXCEPTION '0280: monitoring_runs has no usable id and created_by (%, %)', run_type, user_type;
    END IF;
    EXECUTE format($table$
CREATE TABLE IF NOT EXISTS monitoring_analyses (
    run_id     %1$s       NOT NULL REFERENCES monitoring_runs (id) ON DELETE CASCADE,
    asked_by   %2$s       NULL,
    created_at timestamptz NOT NULL DEFAULT now()
)$table$, run_type, user_type);
END
$$;

CREATE INDEX IF NOT EXISTS monitoring_analyses_created_idx ON monitoring_analyses (created_at);

COMMENT ON TABLE monitoring_analyses IS
    'One row per Analyze with AI on real traffic. No text of any kind: the analysis is not stored. Counts against max_analyses_per_project_per_day.';

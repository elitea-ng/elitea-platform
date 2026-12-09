-- 0365_gateway_request_log_trace_id.sql — the trace id on the gateway's
-- request-log rows (ADR-0058 section 11, story E8.12, issue 2448).
--
-- gateway.llm_request_logs.trace_id is the OpenTelemetry trace id of the
-- request, 32 lower-case hex characters, taken by the gateway from the span
-- context of the request (the server span of E8.4). It joins a request-log
-- row to its trace and to the log lines that carry the same trace_id. The
-- gateway never invents one: a request with no valid span context, every
-- row written before this migration, and every row a gateway writes under
-- its latched older column list while the schema lags the binary has NULL.
--
-- Catalogue change only: nullable, no default, no index, no CHECK. The
-- ledgered runner applies every pending file in ONE transaction, so CREATE
-- INDEX CONCURRENTLY is impossible, and a plain index build would hold the
-- ALTER's ACCESS EXCLUSIVE lock on the gateway's hottest writer for a full
-- scan (the rule of 0140, 0174 and 0302). Nothing looks a row up by trace id
-- yet; a search by trace id is later work that brings its own index plan.
--
-- No BEGIN/COMMIT: the ledgered runner wraps each file.
ALTER TABLE gateway.llm_request_logs
    ADD COLUMN IF NOT EXISTS trace_id text;

COMMENT ON COLUMN gateway.llm_request_logs.trace_id IS
    'ADR-0058 E8.12: the OpenTelemetry trace id of the request (32 lower-case hex), from the span context of the gateway request. NULL when the request had no valid span context, on rows written before 0365, or under the gateway''s older column list.';

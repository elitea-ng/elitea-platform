-- 0302_security_signal_event_ids.sql — the event id on the gateway's
-- guardrail verdict rows and request-log rows (ADR-0058 section 4, story
-- E1.1, issue 2342).
--
-- The gateway mints the event id when it decides. The id is the Nats-Msg-Id
-- of the security signal the gateway publishes (E1.4a, E1.5) and the
-- event_id of the ledger row (elitea_runtime.security_signals, 0294, also
-- uuid), so a late stream message and a row the reconcile routine backfills
-- from these tables (E1.9a, issue 2350) are one fact.
--
--   * gateway.guardrail_verdicts.event_id: one id PER VERDICT ROW (one
--     detector outcome on one request); a non-pass verdict is one signal.
--   * gateway.llm_request_logs.event_id: one id per request-log row, minted at
--     admission; on a refused row it is also the id of its resource.* signal.
--   * gateway.guardrail_verdicts.request_event_id: the event_id of the
--     request-log row of the same request, the link between the two tables.
--
-- Catalogue changes only: nullable, no default, no index, no CHECK. The
-- ledgered runner applies every pending file in ONE transaction, so CREATE
-- INDEX CONCURRENTLY is impossible, and a plain index build would hold the
-- ALTER's ACCESS EXCLUSIVE lock on the gateway's hottest writer for a full
-- scan (the tests of 0140 and 0174 refuse that too). The ids are random, so
-- no UNIQUE constraint is declared: it would need an index. Reconcile does not
-- look a row up by id; it reads by time (idx_guardrail_verdicts_time,
-- idx_llm_request_logs_errors) and anti-joins to the ledger's unique event_id.
--
-- NULL ids: every row written before this migration, and every row a gateway
-- writes under its latched older column list while the schema lags the
-- binary, has a NULL event_id. The reconcile routine skips NULL ids.
--
-- No BEGIN/COMMIT: the ledgered runner wraps each file.
ALTER TABLE gateway.guardrail_verdicts
    ADD COLUMN IF NOT EXISTS event_id uuid,
    ADD COLUMN IF NOT EXISTS request_event_id uuid;

ALTER TABLE gateway.llm_request_logs
    ADD COLUMN IF NOT EXISTS event_id uuid;

COMMENT ON COLUMN gateway.guardrail_verdicts.event_id IS
    'ADR-0058 E1.1: the verdict''s event id, minted by the gateway; the Nats-Msg-Id of its signal and the ledger event_id. NULL on rows written before 0302 or under the gateway''s older column list; reconcile skips NULL.';
COMMENT ON COLUMN gateway.guardrail_verdicts.request_event_id IS
    'ADR-0058 E1.1: the event_id of the request-log row of the same request.';
COMMENT ON COLUMN gateway.llm_request_logs.event_id IS
    'ADR-0058 E1.1: the request''s event id, minted at admission; on a refused row also the id of its resource.* signal. NULL on rows written before 0302 or under the gateway''s older column list; reconcile skips NULL.';

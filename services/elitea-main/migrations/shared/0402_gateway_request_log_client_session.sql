-- 0402_gateway_request_log_client_session.sql — the client's session label on
-- the gateway's request-log rows (issue 4298).
--
-- gateway.llm_request_logs.client_session is the value of the
-- X-Elitea-Client-Session request header: a label a client, for example the Pi
-- extension, gives the session its model calls belong to. It groups the calls
-- of one session. The CLIENT chooses it, so it proves nothing about the
-- caller: project_id and user_id do. The gateway stores only 1 to 128
-- characters of A-Z a-z 0-9 . _ : - and writes NULL for anything else, for a
-- request without the header, and under its older column list while the schema
-- lags the binary.
--
-- Catalogue change only: nullable, no default, no index, no CHECK, for the
-- reason 0365 gives. A read bounds itself by occurred_at.
--
-- Locking. The gateways of the previous release still write this table while
-- the migration runs, and a waiting ALTER makes every later insert and read
-- wait behind it. lock_timeout (10s, as shared 0375) bounds that wait behind a
-- long read. On a timeout the run fails, changes nothing, and can run again.
--
-- No BEGIN/COMMIT: the ledgered runner wraps each file.
SELECT set_config('lock_timeout', '10s', true);

ALTER TABLE gateway.llm_request_logs
    ADD COLUMN IF NOT EXISTS client_session text;

COMMENT ON COLUMN gateway.llm_request_logs.client_session IS
    'Issue 4298: the session label the client sent in X-Elitea-Client-Session (1 to 128 characters of A-Z a-z 0-9 . _ : -). Chosen by the client: a grouping label, never evidence of identity. NULL when absent or malformed, or on rows written before 0402.';

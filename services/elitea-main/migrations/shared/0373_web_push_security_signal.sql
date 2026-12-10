-- 0373_web_push_security_signal.sql — web push for the security signal
-- notification routes (ADR-0058 decision 9, story E5.8, issue 2410).
--
-- The web push outbox trigger of shared 0223 queues a new
-- centry.notifications row of a subscribed user for two event types,
-- run_finished and agent_approval_required. This file recreates the trigger
-- with a third, security_signal: the bell row the notification dispatcher
-- writes for a route (internal/securitysignal/notify). 0223 is applied and
-- immutable, so its trigger is replaced here, not edited there.
--
-- The trigger only queues; what is sent is the dispatcher's decision
-- (internal/application/webpush, BuildPayload): a security_signal row is
-- sent only when its meta names the web_push channel of its route, with a
-- payload of a fixed title, the severity and a relative link, and nothing
-- else. A row whose project_id is NULL (a platform-partition signal, shared
-- 0316) queues like any other: the fan-out reads project_id with COALESCE.
--
-- The function of 0223 is unchanged (it checks the subscription and inserts
-- the queue row), and so is the queue. The trigger fires on new rows only,
-- so the upgrade sends nothing old. Guarded on centry.notifications as 0223
-- is: several suites apply the shared corpus to a bare database. No
-- permission, no grant. Idempotent. No BEGIN/COMMIT: the ledgered runner
-- wraps the file.

DO $$
BEGIN
    IF to_regclass('centry.notifications') IS NULL
       OR to_regprocedure('elitea_runtime.web_push_enqueue()') IS NULL THEN
        RAISE NOTICE '0373: centry.notifications or the web push outbox is absent; the trigger is skipped';
        RETURN;
    END IF;
    DROP TRIGGER IF EXISTS web_push_enqueue ON centry.notifications;
    CREATE TRIGGER web_push_enqueue AFTER INSERT ON centry.notifications
        FOR EACH ROW
        WHEN (NEW.event_type IN ('run_finished', 'agent_approval_required', 'security_signal'))
        EXECUTE FUNCTION elitea_runtime.web_push_enqueue();
    COMMENT ON TABLE elitea_runtime.web_push_queue IS
        'The web push outbox (ADR-0045 decision 6, ADR-0058 E5.8): run_finished, agent_approval_required and security_signal notifications of subscribed users, written by a trigger in the notification transaction.';
END
$$;

-- 0392_execution_steering_target_call.sql — subagent-targeted steering.
--
-- WHY. Phase-2 bidirectional steering (Wave 6C) allows steering a specific
-- running non-pipeline child subagent mid-flight by its call/agent id
-- (`target_call_id`), while root-targeted steering leaves `target_call_id`
-- NULL. Pipelines and all pipeline descendants remain strictly non-steerable.
--
-- CONSTRAINTS.
-- - `target_call_id` is NULL for root, or 1..128 bytes of safe call/agent id
--   characters (no NUL, control chars, whitespace, or path separators).
-- - `execution_steering_messages_injected` allows child-targeted injected rows
--   (`target_call_id IS NOT NULL`) to set `injected_at` without creating a
--   top-level root `chat_message_group` (`message_id` stays NULL), while
--   root-targeted injected rows still require `message_id IS NOT NULL`.
--
-- No BEGIN/COMMIT: the ledgered runner applies the file in one transaction.

ALTER TABLE elitea_runtime.execution_steering_messages
    ADD COLUMN IF NOT EXISTS target_call_id TEXT;

ALTER TABLE elitea_runtime.execution_steering_messages
    DROP CONSTRAINT IF EXISTS execution_steering_messages_target_call_id,
    ADD CONSTRAINT execution_steering_messages_target_call_id CHECK (
        target_call_id IS NULL
        OR (
            octet_length(target_call_id) BETWEEN 1 AND 128
            AND target_call_id ~ '^[A-Za-z0-9_.:+=-]+$'
        )
    );

ALTER TABLE elitea_runtime.execution_steering_messages
    DROP CONSTRAINT IF EXISTS execution_steering_messages_injected,
    ADD CONSTRAINT execution_steering_messages_injected CHECK (
        (state = 'injected') = (
            injected_at IS NOT NULL
            AND (target_call_id IS NOT NULL OR message_id IS NOT NULL)
        )
    );

-- Worker claims filter by (execution_id, generation, target_call_id) in queue order.
CREATE INDEX IF NOT EXISTS execution_steering_messages_target_claim_idx
    ON elitea_runtime.execution_steering_messages
       (execution_id, generation, target_call_id, queue_order)
    WHERE state IN ('pending', 'claimed');

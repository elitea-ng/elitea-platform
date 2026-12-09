-- 0354_model_reasoning_defaults_gpt6.sql — seed family reasoning defaults for
-- GPT-6, GPT-6-chat, and dotted-provider GPT-5.1+ aliases.
--
--   - gpt-6-chat does not think (`fixed_off`, priority 40 so it wins over gpt-6).
--   - gpt-6 thinks by `effort` (priority 50), matching bare, slashed, and dotted
--     provider routing prefixes such as `global.openai.gpt-6-luna`.
--   - gpt-5\.[1-9] matches dotted provider prefixes such as
--     `global.openai.gpt-5.4` in addition to `0225`'s `(^|/)gpt-5\.[1-9]`.
--
-- Idempotent (`ON CONFLICT DO NOTHING`): never overwrites operator-tuned rows.

INSERT INTO elitea_runtime.model_reasoning_defaults (name_pattern, reasoning_control, tool_steps, off_with_tools, priority) VALUES
    ('(^|[/.])gpt-6-chat',   'fixed_off', FALSE, FALSE, 40),
    ('(^|[/.])gpt-6',        'effort',    FALSE, FALSE, 50),
    ('(^|[/.])gpt-5\.[1-9]', 'effort',    FALSE, FALSE, 50)
ON CONFLICT (name_pattern) DO NOTHING;

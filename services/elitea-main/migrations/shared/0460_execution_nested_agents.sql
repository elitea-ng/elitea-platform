-- 0460_execution_nested_agents.sql — the saved agents a run can start as
-- sub-agents (the safety controls, ADR-0041).
--
-- Stopping an agent covers every run of that agent, also a run in which it
-- acts as the sub-agent of another agent. For that, admission records the
-- saved agents a run was given as sub-agents (the agents of its frozen
-- toolkit set, at any depth), and an orchestrator launch adds the agent it
-- starts and the sub-agents of that agent:
--
--   elitea_runtime.execution_nested_agents
--     execution_id, generation  the run (execution_jobs).
--     project_id                the project of the agents; an agent id is
--                               only unique inside its project.
--     application_id            the saved agent or pipeline.
--
-- A new agent suspension cancels the in-flight runs that have a row for its
-- agent, in the transaction that saves it, as it does for the runs of the
-- agent itself and for the runs that hold a toolkit type. A row belongs to
-- its run: it goes with the run (ON DELETE CASCADE). The table has no row
-- for a run admitted before this migration; such a run is covered at its
-- next start of a sub-agent, which reads the live suspensions.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

CREATE TABLE IF NOT EXISTS elitea_runtime.execution_nested_agents (
    execution_id   text   NOT NULL,
    generation     bigint NOT NULL CHECK (generation > 0),
    project_id     uuid   NOT NULL,
    application_id uuid   NOT NULL,
    PRIMARY KEY (execution_id, generation, project_id, application_id),
    FOREIGN KEY (execution_id, generation)
        REFERENCES elitea_runtime.execution_jobs (execution_id, generation) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS execution_nested_agents_application_idx
    ON elitea_runtime.execution_nested_agents (project_id, application_id);

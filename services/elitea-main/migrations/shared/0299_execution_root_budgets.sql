-- 0299_execution_root_budgets.sql — monotonic root budget envelope per root
-- execution (Wave 2 Unpinned Chat Orchestrator & multi-hop delegation budget).
--
-- Created once at root admission and shared across the root turn, launched
-- capabilities, and ephemeral sub-agents. Every column uses explicit bounds so
-- a child turn can only inherit or narrow the root's remaining envelope.

CREATE TABLE IF NOT EXISTS elitea_runtime.execution_root_budgets (
    root_execution_id TEXT PRIMARY KEY,
    project_id INTEGER NOT NULL REFERENCES centry.project(id),
    max_tokens BIGINT NOT NULL CHECK (max_tokens > 0),
    max_cost_micros BIGINT NOT NULL CHECK (max_cost_micros >= 0),
    max_child_spawns INTEGER NOT NULL CHECK (max_child_spawns >= 0),
    used_child_spawns INTEGER NOT NULL DEFAULT 0 CHECK (used_child_spawns >= 0),
    max_delegation_depth INTEGER NOT NULL CHECK (max_delegation_depth >= 1),
    hard_deadline TIMESTAMPTZ NOT NULL,
    epoch BIGINT NOT NULL DEFAULT 1 CHECK (epoch >= 1),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS execution_root_budgets_project_created_idx
    ON elitea_runtime.execution_root_budgets (project_id, created_at DESC);

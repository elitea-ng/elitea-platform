/**
 * The modules the Orchestrator has in every chat, whatever the chat's Modules and the person's defaults say
 * (issue 4109): Ask User, code execution and the read-only sub-agents. The worker binds them for each Orchestrator
 * turn (`services/elitea-worker-rust/src/agents/ordinary.rs`, `orchestrator_enabled`); keep this list in step with it.
 */
const ORCHESTRATOR_MODULES: ReadonlySet<string> = new Set(['ask_user', 'pyodide', 'subagents']);

/**
 * The modules the chat's Modules menu offers. While the Orchestrator answers, the ones it always has are left out: a
 * switch for them would do nothing. The chat keeps their stored values, which count again when the plain model answers.
 */
export function offeredModules<Tool extends { readonly key: string }>(tools: readonly Tool[], isOrchestratorAnswering: boolean): readonly Tool[] {
  return isOrchestratorAnswering ? tools.filter((tool) => !ORCHESTRATOR_MODULES.has(tool.key)) : tools;
}

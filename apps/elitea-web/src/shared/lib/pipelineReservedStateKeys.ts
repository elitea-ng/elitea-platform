/**
 * The runtime's reserved pipeline state keys, held in `shared/` so that every
 * layer that reads a pipeline document can name them: the flow editor's
 * admission rules (`features/pipelines`, re-exported from its
 * `runtimeContract.constants.ts`) and the legacy-YAML conversion that import
 * and paste run (`./legacyPipelineYaml.ts`, issue 2930).
 *
 * A mechanical transcription of the Rust pipeline compiler; every entry cites
 * the line it was read from. The compiler stays the authority.
 */

// ─────────────────────────────────────────────────────────────────────────
// Reserved state keys — `compiler.rs:2666` `reserved_user_state_key`
// ─────────────────────────────────────────────────────────────────────────

/** One reserved state key plus the runtime line that reserves it. */
export interface ReservedStateKey {
  /** The literal key the compiler refuses in a user-authored `state:` block. */
  readonly key: string;
  /** `compiler.rs` line inside `reserved_user_state_key` that names it. */
  readonly citation: string;
  /** Short reason, for the message the editor shows. */
  readonly reason: string;
}

/**
 * `compiler.rs:2666-2701` (`reserved_user_state_key`), called from
 * `compiler.rs:2583` on EVERY key of the document's own `state:` mapping:
 *
 * ```rust
 * if !valid_output_key(&key) || reserved_user_state_key(&key) {
 * ```
 *
 * Declaring any of these as a pipeline state variable rejects the whole
 * document. Note the asymmetry with `builtin_state_key` (`compiler.rs:2646`):
 * `input` and `messages` are builtin but NOT reserved — they are exactly the
 * two `DefaultState` keys the editor seeds, and they stay legal.
 */
export const ReservedStateKeys: readonly ReservedStateKey[] = [
  { key: '__elitea_parallel_agent_inputs_v1', citation: 'compiler.rs:2672 (parallel_application.rs:13)', reason: 'fixed Parallel frozen Agent inputs' },
  { key: '__elitea_parallel_llm_inputs_v1', citation: 'compiler.rs:2933 (llm.rs:63)', reason: 'fixed Parallel frozen LLM branch inputs' },
  { key: '__elitea_parallel_resume_v1', citation: 'compiler.rs:2671 (parallel.rs:40)', reason: 'fixed Parallel resume channel' },
  // The four private resume/scope channels, held by name, not by literal.
  { key: '__elitea_hitl_resume_v1', citation: 'compiler.rs:2668 (hitl.rs:29)', reason: 'HITL resume channel' },
  { key: '__elitea_tool_resume_v1', citation: 'compiler.rs:2669 (direct_tool.rs:44)', reason: 'direct-tool resume channel' },
  { key: '__elitea_llm_tool_resume_v1', citation: 'compiler.rs:2670 (llm.rs:58)', reason: 'LLM tool resume channel' },
  { key: '__elitea_pipeline_node_event_scope_v1', citation: 'compiler.rs:2673 (node_events.rs:35)', reason: 'node event scope channel' },
  // The runtime last-writer trace that selects the pipeline result.
  { key: '__elitea_pipeline_result_trace_v1', citation: 'compiler.rs:2674 (pipeline_result.rs:18)', reason: 'pipeline result trace channel' },
  // The four `matches!` literals at compiler.rs:2677-2680.
  { key: '__elitea_application_task_v1', citation: 'compiler.rs:2677 (application.rs:43)', reason: 'Agent task channel' },
  { key: '__elitea_application_messages_v1', citation: 'compiler.rs:2678 (application.rs:44)', reason: 'Agent messages channel' },
  { key: '__elitea_application_result_v1', citation: 'compiler.rs:2679 (application.rs:45)', reason: 'Agent result channel' },
  { key: '__elitea_subgraph_result_v1', citation: 'compiler.rs:2680 (compiler.rs:84)', reason: 'subgraph result channel' },
  // The fifteen plain literals at compiler.rs:2685-2699.
  { key: 'output', citation: 'compiler.rs:2685', reason: 'runtime-owned output channel' },
  { key: 'result', citation: 'compiler.rs:2686', reason: 'runtime-owned result channel' },
  { key: 'router_output', citation: 'compiler.rs:2687', reason: 'router decision channel' },
  { key: 'elitea_response', citation: 'compiler.rs:2688', reason: 'runtime response channel' },
  { key: 'printer_output', citation: 'compiler.rs:2689', reason: 'printer output channel' },
  { key: 'state_types', citation: 'compiler.rs:2690', reason: 'state type table' },
  { key: 'context_info', citation: 'compiler.rs:2691', reason: 'runtime context channel' },
  { key: 'hitl_decisions', citation: 'compiler.rs:2692', reason: 'HITL decision log' },
  { key: 'hitl_interrupt', citation: 'compiler.rs:2693', reason: 'HITL interrupt channel' },
  { key: 'parallel_tasks', citation: 'compiler.rs:2694', reason: 'parallel task channel' },
  { key: '_pipeline_blocked', citation: 'compiler.rs:2695', reason: 'pipeline block flag' },
  { key: 'session_id', citation: 'compiler.rs:2696', reason: 'runtime session identity' },
  { key: 'thread_id', citation: 'compiler.rs:2697', reason: 'runtime thread identity' },
  { key: 'execution_finished', citation: 'compiler.rs:2698', reason: 'run completion flag' },
  { key: 'chat_history', citation: 'compiler.rs:2699', reason: 'runtime chat history' },
  // 5b-1: the private run-once set (node settings `execute_once`).
  { key: '__elitea_executed_once_v1', citation: 'compiler.rs:3496 (node_settings.rs EXECUTED_ONCE_KEY)', reason: 'node settings run-once set' },
];

const reservedStateKeySet: ReadonlySet<string> = new Set(ReservedStateKeys.map(entry => entry.key));

/** Mirrors `compiler.rs:2666`'s `reserved_user_state_key` — true when the compiler refuses `key` in a user `state:` block. */
export const isReservedStateKey = (key: string): boolean => reservedStateKeySet.has(key) || key.startsWith('__elitea_application_variable_');

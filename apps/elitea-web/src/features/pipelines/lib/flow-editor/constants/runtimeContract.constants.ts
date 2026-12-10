/**
 * The **runtime's** pipeline contract, restated for the visual editor.
 *
 * Nothing in here is a UI preference: every value below is a mechanical
 * transcription of a rule enforced by the Rust pipeline compiler
 * (`services/elitea-worker-rust/src/agents/graph/`). The editor used to
 * author documents the compiler refuses — this module exists so that a
 * refusal shows up as a failing unit test here instead of as
 * `graph.pipeline.invalid_configuration` at run time.
 *
 * Every entry cites the exact file:line it was read from. When the runtime
 * changes, these citations are the diff to re-check.
 *
 * NOT a duplicate of the compiler: the compiler stays the authority and
 * still refuses anything this table lets through. This is the editor's
 * *first* line of defence, not its only one.
 */
import { PipelineNodeTypes, type PipelineNodeType } from './flowEditor.constants';

// ─────────────────────────────────────────────────────────────────────────
// Node identifiers — `yaml.rs:362` `valid_graph_id`
// ─────────────────────────────────────────────────────────────────────────

/**
 * `graph/yaml.rs:362-370` (`valid_graph_id`): a node id must be non-empty,
 * at most {@link MAX_NODE_ID_BYTES} bytes, and consist ONLY of ASCII
 * alphanumerics plus `_`, `-`, `.` and `:`.
 *
 * `valid_graph_id` is called on every stored node's raw `id`
 * (`application.rs:119`, `decision.rs:80`, `direct_tool.rs:154`,
 * `hitl.rs:150`, `router.rs:165`) and on the document's `entry_point`
 * (`compiler.rs:792`), plus on every route/transition target
 * (`router.rs:331`, `hitl.rs:464`, `application.rs:140`,
 * `direct_tool.rs:190`, `state_modifier.rs:108`).
 *
 * A SPACE is not in the set. That is the whole defect this module was added
 * for: the editor used to mint `"Agent 1"`.
 *
 * The literal `END` is the one route/transition target that is legal without
 * naming a node (`compiler.rs:807`, `router.rs:331`, `hitl.rs:464`); it also
 * happens to satisfy this pattern.
 */
export const NODE_ID_PATTERN = /^[A-Za-z0-9_.:-]+$/;

/** `graph/yaml.rs:10` — `MAX_NODE_ID_BYTES`. */
export const MAX_NODE_ID_BYTES = 128;

/**
 * The separator the editor puts between a node's type name and its ordinal
 * when minting an id (`Agent_1`). `_` is the only word-separator-looking
 * character {@link NODE_ID_PATTERN} admits that reads as a space.
 */
export const NODE_ID_WORD_SEPARATOR = '_';

// ─────────────────────────────────────────────────────────────────────────
// Node types — `compiler.rs:2320` `parse_pipeline_node_admitting`
// ─────────────────────────────────────────────────────────────────────────

/**
 * `compiler.rs:2320-2412` (`parse_pipeline_node_admitting`) — the EXACT set of `type:`
 * values the compiler will parse. Anything else falls into the `_ =>`
 * arm at `compiler.rs:2408` and the whole document is rejected with
 * "the pipeline contains a node type that is not enabled".
 *
 * Deliberately NOT derived from `PipelineNodeTypes` minus a deny-list: this
 * is an allow-list on the runtime's side, so it is an allow-list here too.
 * A node type added to the editor is invisible to the Add-node menu until
 * somebody adds it here, having checked the runtime actually admits it. There
 * is no build flag: the set is asserted against the shared contract
 * `libs/proto/contracts/pipeline-node-admission-v1.json` (Worker and Main
 * assert the same file).
 *
 * Code nodes require a configured sandbox runtime at execution time.
 * `custom` remains unsupported by the compiler.
 */
export const CompilerAdmittedNodeTypes: readonly PipelineNodeType[] = [
  PipelineNodeTypes.Parallel, // compiler.rs:2342 "parallel"; execution binding remains independently gated
  PipelineNodeTypes.Map, // map_compiler.rs + parallel_compiler.rs bind_map_node: the shared fan-out adapter (T-2A3)
  PipelineNodeTypes.Code, // compiler.rs:2328 "code"; admitted sandbox runtime required
  PipelineNodeTypes.Db, // compiler.rs "db" (5e-3)
  PipelineNodeTypes.Decision, // compiler.rs:2331 "decision"
  PipelineNodeTypes.Agent, // compiler.rs:2350 "agent"
  PipelineNodeTypes.Toolkit, // compiler.rs:2358 "toolkit"
  PipelineNodeTypes.Mcp, // compiler.rs:2358 "mcp"
  PipelineNodeTypes.Hitl, // compiler.rs:2366 "hitl"
  PipelineNodeTypes.Http, // compiler.rs "http" (revision: 2, 5d-2)
  PipelineNodeTypes.LLM, // compiler.rs:2372 "llm"
  PipelineNodeTypes.Printer, // compiler.rs:2378 "printer"
  PipelineNodeTypes.Router, // compiler.rs:2386 "router"
  PipelineNodeTypes.StateModifier, // compiler.rs:2394 "state_modifier"
  PipelineNodeTypes.SplitOut, // compiler.rs "split_out"
  PipelineNodeTypes.Aggregate, // compiler.rs "aggregate"
];

const admittedNodeTypeSet: ReadonlySet<string> = new Set<string>(CompilerAdmittedNodeTypes);

/** Whether the pipeline compiler has a `parse_pipeline_node` arm for `type`. */
export const isCompilerAdmittedNodeType = (type: string): boolean => admittedNodeTypeSet.has(type);

// ─────────────────────────────────────────────────────────────────────────
// Reserved state keys — `compiler.rs:2666` `reserved_user_state_key`
// ─────────────────────────────────────────────────────────────────────────

/** Transcribed in `shared/lib/pipelineReservedStateKeys.ts`, where import and paste can read it too (issue 2930). */
export { ReservedStateKeys, isReservedStateKey } from '@/shared/lib/pipelineReservedStateKeys';
export type { ReservedStateKey } from '@/shared/lib/pipelineReservedStateKeys';

import type { PipelineDraftResult } from '../model/pipelineDraft';

/** A valid pipeline text the editor store can read. */
export const DRAFT_YAML = 'state:\n  input: str\nentry_point: start\nnodes:\n  - id: start\n    type: code\n    code: print(1)\n    transition: END\n';
export const SAVED_YAML = 'state:\n  input: str\nentry_point: start\nnodes:\n  - id: start\n    type: llm\n    transition: END\n';

export function pipelineDraft(overrides: Partial<PipelineDraftResult> = {}): PipelineDraftResult {
  return {
    instructions: DRAFT_YAML,
    instructions_sha256: 'a'.repeat(64),
    warnings: [],
    operations: [],
    scope: { mode: 'whole', sent_nodes: 1, total_nodes: 1, node_ids: ['start'], summary: 'The whole pipeline was sent.' },
    reach: [],
    diff: {
      nodes_added: [],
      nodes_removed: [],
      nodes_changed: [{ id: 'start', fields: ['type', 'code'] }],
      edges_added: [],
      edges_removed: [],
      state_added: [],
      state_removed: [],
      attachments_added: [],
    },
    ...overrides,
  };
}

export const CODE_REACH = { id: 'node:start:changed', kind: 'code', change: 'changed', node_id: 'start', node_type: 'code', summary: 'Runs code', detail: 'print(1)\nimport os' } as const;
export const AGENT_REACH = { id: 'node:ask:added', kind: 'agent', change: 'added', node_id: 'ask', node_type: 'agent', summary: 'Calls an agent' } as const;

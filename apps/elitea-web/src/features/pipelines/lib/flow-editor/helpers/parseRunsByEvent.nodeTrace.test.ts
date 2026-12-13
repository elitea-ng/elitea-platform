/**
 * #3543: the run timeline replays the frames the native runtime sends for the
 * issue's two pipelines, in order, through `parseRunEvent`.
 */
import { describe, expect, it, vi } from 'vitest';

import { installWebStorageShim } from '../../../../../test/webstorage';

import { PipelineStatus } from '../constants/flowEditor.constants';
import { parseRunEvent } from './parseRunsByEvent.helpers';
import { pipelineNodeTraceOf } from './parseRunsByEvent.nodeTrace';
import type { RunPipelineStatus, RunSocketEvent } from './parseRunsByEvent.support';

installWebStorageShim();

const NODES = [
  { id: 'Prep', type: 'state_modifier' },
  { id: 'Bump', type: 'state_modifier' },
  { id: 'Show', type: 'printer' },
  { id: 'Answer', type: 'llm' },
  { id: 'Clear', type: 'state_modifier' },
  { id: 'NodeB', type: 'llm' },
];

function replay(events: readonly RunSocketEvent[]): RunPipelineStatus['data'] {
  let running = false;
  const runStatus = { current: { id: '', data: { label: '', timeline: [], status: '' }, type: '' } as RunPipelineStatus };
  const setRunning = vi.fn((value: boolean) => {
    running = value;
  });
  for (const event of events) {
    parseRunEvent(event, NODES, [], [], running, setRunning, { current: undefined }, { current: undefined }, runStatus, 'Run 1 details');
  }
  return runStatus.current.data;
}

const start: RunSocketEvent = { type: 'agent_start', response_metadata: {} };

function edge(node: string, next: string, state: Record<string, unknown>): RunSocketEvent {
  return {
    type: 'agent_on_transitional_edge',
    response_metadata: { metadata: { langgraph_node: node, original_name: node }, next_step: next, state },
  };
}

function nodeTrace(node: string, nodeType: string, changed: readonly string[], output: string): RunSocketEvent {
  return {
    type: 'agent_tool_end',
    response_metadata: {
      tool_name: node,
      tool_run_id: `pipeline-node-${node}`,
      tool_output: output,
      metadata: {
        langgraph_node: node,
        original_name: node,
        pipeline_node_v1: { revision: 1, node_type: nodeType, node_id: node, ...(changed.length > 0 ? { changed_keys: changed } : {}) },
      },
    },
  };
}

function llm(node: string, kind: 'start' | 'end'): RunSocketEvent {
  return { type: `agent_llm_${kind}`, response_metadata: { tool_run_id: `llm-${node}`, metadata: { langgraph_node: node, original_name: node } } };
}

describe('pipelineNodeTraceOf', () => {
  it('reads the node id, changed keys and the bounded output of a trace frame', () => {
    expect(pipelineNodeTraceOf(nodeTrace('Prep', 'state_modifier', ['topic'], '{"topic":"T"}'))).toEqual({
      nodeId: 'Prep',
      changedKeys: ['topic'],
      delta: { topic: 'T' },
    });
  });

  it('ignores a truncated or non-JSON output, and an ordinary tool frame', () => {
    expect(pipelineNodeTraceOf(nodeTrace('Show', 'printer', [], '{"_truncated":true}'))?.delta).toEqual({});
    expect(pipelineNodeTraceOf(nodeTrace('Show', 'printer', [], 'not json'))?.delta).toEqual({});
    expect(pipelineNodeTraceOf({ type: 'agent_tool_end', response_metadata: { tool_name: 'x' } })).toBeUndefined();
  });
});

describe('the run timeline of a Printer pipeline (#3543)', () => {
  it('lists the Printer step, between the State modifiers and the LLM node', () => {
    const data = replay([
      start,
      edge('Prep', 'Bump', { input: 'detail probe', topic: 'QA5 DETAIL PROBE', counter: 1 }),
      nodeTrace('Prep', 'state_modifier', ['topic'], '{"topic":"QA5 DETAIL PROBE"}'),
      edge('Bump', 'Show', { input: 'detail probe', topic: 'QA5 DETAIL PROBE', counter: 2 }),
      nodeTrace('Bump', 'state_modifier', ['counter'], '{"counter":2}'),
      nodeTrace('Show', 'printer', ['printer_output'], '{"printer_output":"Topic=QA5 DETAIL PROBE Count=2"}'),
      llm('Answer', 'start'),
      llm('Answer', 'end'),
    ]);
    expect(data.timeline.map(step => step.id)).toEqual(['Prep', 'Bump', 'Show', 'Answer']);
    const show = data.timeline[2];
    expect(show?.status).toBe(PipelineStatus.Completed);
    expect(show?.state).toMatchObject({ topic: 'QA5 DETAIL PROBE', counter: 2, printer_output: 'Topic=QA5 DETAIL PROBE Count=2' });
    expect(data.timeline[3]?.status).toBe(PipelineStatus.Completed);
  });

  it('does not complete an unrelated step with a Printer frame (the old last-entry fallback)', () => {
    const data = replay([start, llm('Answer', 'start'), nodeTrace('Show', 'printer', [], '{}')]);
    expect(data.timeline.map(step => [step.id, step.status])).toEqual([
      ['Answer', PipelineStatus.InProgress],
      ['Show', PipelineStatus.Completed],
    ]);
  });

  it('completes nothing for a node this graph does not have (a renamed node)', () => {
    const data = replay([start, llm('Answer', 'start'), nodeTrace('Renamed', 'printer', [], '{}')]);
    expect(data.timeline.map(step => [step.id, step.status])).toEqual([['Answer', PipelineStatus.InProgress]]);
  });

  it('adds no step for a node of a child pipeline', () => {
    const child = nodeTrace('Show', 'printer', [], '{}');
    const nested: RunSocketEvent = {
      ...child,
      response_metadata: { ...child.response_metadata, metadata: { ...child.response_metadata.metadata, parent_agent_call_id: 'call-1' } },
    };
    expect(replay([start, nested]).timeline).toEqual([]);
  });

  it('does not complete the parent step a child node shares a name with', () => {
    const child = nodeTrace('Show', 'printer', [], '{}');
    const nested: RunSocketEvent = {
      ...child,
      response_metadata: { ...child.response_metadata, metadata: { ...child.response_metadata.metadata, parent_agent_call_id: 'call-1' } },
    };
    const data = replay([start, llm('Answer', 'start'), nested]);
    expect(data.timeline.map(step => [step.id, step.status])).toEqual([['Answer', PipelineStatus.InProgress]]);
  });
});

describe('Before of a State modifier after an LLM node (#3543)', () => {
  it('shows the state the LLM node left, except the keys the State modifier changed', () => {
    const data = replay([
      start,
      llm('Answer', 'start'),
      llm('Answer', 'end'),
      edge('Clear', 'NodeB', { input: 'start', topic: 'T' }),
      nodeTrace('Clear', 'state_modifier', ['topic'], '{"topic":""}'),
    ]);
    expect(data.timeline.map(step => step.id)).toEqual(['Answer', 'Clear']);
    expect(data.timeline[0]?.state).toEqual({ input: 'start' });
    expect(data.timeline[1]?.state).toEqual({ input: 'start', topic: 'T' });
  });

  it('keeps a step state the runtime already recorded', () => {
    const data = replay([
      start,
      edge('Prep', 'Clear', { input: 'a', topic: 'before' }),
      nodeTrace('Prep', 'state_modifier', ['topic'], '{"topic":"before"}'),
      edge('Clear', 'NodeB', { input: 'a', topic: '' }),
      nodeTrace('Clear', 'state_modifier', ['topic'], '{"topic":""}'),
    ]);
    expect(data.timeline[0]?.state).toEqual({ input: 'a', topic: 'before' });
  });
});

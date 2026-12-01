import { describe, expect, it } from 'vitest';
import { parallelYaml } from '../__tests__/parallelTestUtils';
import { collectGraphAdmissionIssues } from './graphAdmission.helpers';
import { graphParallelIssues } from './graphParallelAdmission.helpers';
import { parallelOwnedAgent } from './graphParallel.helpers';
import { parsePipelineYamlDocument } from './pipelineYamlDocument.helpers';
import type { YamlPipelineDocument } from './flow-editor/helpers/pipelineFlow.types';

function document(yaml = parallelYaml): YamlPipelineDocument {
  return parsePipelineYamlDocument(yaml).yamlJsonObject;
}
function changed(patch: Record<string, unknown>): YamlPipelineDocument {
  const value = document();
  return { ...value, nodes: value.nodes?.map((node) => node.id === 'extension' ? { ...node, ...patch } : node) ?? [] };
}
const refs = [{ id: 'left', node: 'Agent_left' }, { id: 'right', node: 'Agent_right' }];
describe('strict fixed Parallel admission', () => {
  it('admits ordered declared Agent branches and an explicit list output without parent input or reducers', () => {
    expect(graphParallelIssues(document())).toEqual([]);
    expect(collectGraphAdmissionIssues(document())).toEqual([]);
    expect(parallelOwnedAgent(document(), 'extension', 0)?.id).toBe('Agent_left');
  });
  it.each([
    { branches: null }, { branches: [refs[0]] }, { branches: Array.from({ length: 17 }, (_, index) => ({ id: `b${String(index)}`, node: 'Agent_left' })) },
    { branches: [refs[0], null] }, { branches: [refs[0], { ...refs[1], worker: 'Agent_right' }] },
    { branches: [refs[0], { node: 'Agent_right' }] }, { branches: [refs[0], { id: 'left', node: 'Agent_right' }] },
    { branches: [refs[0], { id: 'bad space', node: 'Agent_right' }] },
    { branches: [refs[0], { id: 'x'.repeat(129), node: 'Agent_right' }] },
    { branches: [refs[0], { id: 'right', node: 'Agent_left' }] },
    { branches: [refs[0], { id: 'right', node: 'extension' }] },
    { branches: [refs[0], { id: 'right', node: 'right_participant' }] },
    { max_concurrency: 0 }, { max_concurrency: 9 }, { max_concurrency: 3 }, { max_concurrency: 1.5 }, { max_concurrency: '2' },
    { wait: 'any' }, { wait: null }, { error_policy: 'fail_fast' }, { error_policy: null },
    { on_error: 'fail' }, { on_error: null }, { join: 'collect' }, { join: 'merge' }, { join: 'merge', on_error: 'continue' },
    { error_policy: 'fail_after_drain', on_error: 'continue' },
    { output: [] }, { output: ['10', '2'] }, { output: ['note'] }, { output: ['undeclared'] }, { output: ['messages'] },
    { input: [] }, { input_mapping: {} }, { reduction: 'ordered_collection' }, { transition: 7 },
  ])('refuses malformed or foreign Parallel configuration %j', (patch) => {
    expect(graphParallelIssues(changed(patch)).length).toBeGreaterThan(0);
  });
  it.each([
    { on_error: 'continue' }, { on_error: 'stop' }, { join: 'append' }, { join: 'keyed' },
    { on_error: 'stop', join: 'merge' }, { error_policy: 'fail_after_drain', join: 'merge' },
    { error_policy: 'fail_after_drain', on_error: 'stop' },
  ])('admits the v1.1 On Error and Join settings %j', (patch) => {
    expect(graphParallelIssues(changed(patch))).toEqual([]);
  });
  it('refuses the private Parallel output channels even when declared as lists', () => {
    for (const key of ['__elitea_parallel_resume_v1', '__elitea_parallel_agent_inputs_v1', '__elitea_parallel_llm_inputs_v1']) {
      const value = changed({ output: [key] });
      expect(graphParallelIssues({ ...value, state: { ...value.state, [key]: 'list' } }).length).toBeGreaterThan(0);
    }
  });
  it.each(['END', 'extension', '', 8])('refuses every present owned Agent transition %j', (transition) => {
    const value = document();
    const nodes = value.nodes?.map((node) => node.id === 'Agent_left' ? { ...node, transition } : node);
    expect(graphParallelIssues({ ...value, nodes } as YamlPipelineDocument).some((issue) => issue.message.includes('transition'))).toBe(true);
  });
  it('accepts null as an absent owned transition, matching the optional runtime field', () => {
    const value = document(parallelYaml.replace('    tool: left_participant', '    transition: null\n    tool: left_participant'));
    expect(graphParallelIssues(value)).toEqual([]);
  });
  it.each([
    { entry_point: 'Agent_left' }, { interrupt_before: ['Agent_left'] }, { interrupt_after: ['Agent_left'] },
  ])('refuses parent entry or static ownership conflicts %j', (patch) => {
    expect(graphParallelIssues({ ...document(), ...patch }).length).toBeGreaterThan(0);
  });
  it.each([
    { id: 'parent', type: 'printer', transition: 'Agent_left' },
    { id: 'parent', type: 'router', routes: ['Agent_left'], default_output: 'END' },
    { id: 'parent', type: 'hitl', routes: { approve: 'Agent_left' } },
    { id: 'parent', type: 'decision', nodes: ['Agent_left'], default_output: 'END' },
  ])('refuses every parent route into an owned Agent %j', (parent) => {
    const value = document();
    expect(graphParallelIssues({ ...value, nodes: [...(value.nodes ?? []), parent] }).some((issue) => issue.message.includes('parent route'))).toBe(true);
  });
  it.each([
    { id: 'other', type: 'parallel', branches: [{ id: 'another', node: 'Agent_left' }] },
    { id: 'other', type: 'map', worker: 'Agent_left' },
  ])('refuses shared ownership and withholds child mutation controls %j', (other) => {
    const value = document();
    const conflicting = { ...value, nodes: [...(value.nodes ?? []), other] };
    expect(graphParallelIssues(conflicting).some((issue) => issue.message.includes('exactly one'))).toBe(true);
    expect(parallelOwnedAgent(conflicting, 'extension', 0)).toBeUndefined();
  });
  it('admits an inline LLM node as a branch and rejects any other kind (T-2A D1)', () => {
    const value = document();
    const withType = (type: string) => ({ ...value, nodes: value.nodes?.map((node) => node.id === 'Agent_left' ? { ...node, type } : node) ?? [] });
    expect(graphParallelIssues(withType('llm'))).toEqual([]);
    expect(parallelOwnedAgent(withType('llm'), 'extension', 0)?.type).toBe('llm');
    expect(graphParallelIssues(withType('printer')).length).toBeGreaterThan(0);
  });
  it('names a branch node kind no branch can run, with its kind, instead of admitting it', () => {
    const value = document();
    const stateModifier = { ...value, nodes: value.nodes?.map((node) => node.id === 'Agent_left' ? { ...node, type: 'state_modifier' } : node) ?? [] };
    expect(graphParallelIssues(stateModifier).map((issue) => issue.message)).toContain(
      'branches[0].node: Node "Agent_left" is a "state_modifier" node, but a branch can only run an Agent node (a saved agent or pipeline), an LLM node, a Code node, an HTTP Request node, a DB node or a Toolkit node. '
        + 'Put the "state_modifier" node in a saved pipeline and run that pipeline from an Agent node.',
    );
    expect(parallelOwnedAgent(stateModifier, 'extension', 0)).toBeUndefined();
    const mcp = { ...value, nodes: value.nodes?.map((node) => node.id === 'Agent_left' ? { ...node, type: 'mcp' } : node) ?? [] };
    expect(graphParallelIssues(mcp).map((issue) => issue.message)).toContain(
      'branches[0].node: Node "Agent_left" is a "mcp" node, but a branch can only run an Agent node (a saved agent or pipeline), an LLM node, a Code node, an HTTP Request node, a DB node or a Toolkit node. '
        + 'Put the "mcp" node in a saved pipeline and run that pipeline from an Agent node.',
    );
    const toolkit = { ...value, nodes: value.nodes?.map((node) => node.id === 'Agent_left' ? { ...node, type: 'toolkit' } : node) ?? [] };
    expect(graphParallelIssues(toolkit)).toEqual([]);
  });
  it('withholds child mutation when another node reuses the selected exact Agent identity', () => {
    const value = document();
    const invalid = { ...value, nodes: [...(value.nodes ?? []), { id: 'Agent_left', type: 'printer' }] };
    expect(graphParallelIssues(invalid).length).toBeGreaterThan(0);
    expect(parallelOwnedAgent(invalid, 'extension', 0)).toBeUndefined();
  });
});

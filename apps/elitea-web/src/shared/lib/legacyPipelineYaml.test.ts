import { load } from 'js-yaml';
import { describe, expect, it } from 'vitest';

import { convertLegacyPipelineYaml, legacyNodeName, type LegacyPipelineConversion } from './legacyPipelineYaml';
import { ISSUE_2928_PASTE, ISSUE_2930_IMPORT, LEGACY_CONDITION_AND_HITL, LEGACY_QA_SAMPLE, LEGACY_ROUTER } from './legacyPipelineYaml.fixtures';

type Rec = Record<string, unknown>;

/** The runtime's `valid_graph_id` (`libs/rust/agent-runtime/src/graph/yaml.rs`). */
const VALID_GRAPH_ID = /^[A-Za-z0-9_.:-]{1,128}$/;

/** The native Router's label comparison (`router.rs` `normalized_route_label`). */
const routeLabel = (value: string): string => value.replace(/[^A-Za-z0-9_.-]/g, '').replace(/\./g, '_');

function converted(source: string): Extract<LegacyPipelineConversion, { status: 'converted' }> {
  const result = convertLegacyPipelineYaml(source);
  if (result.status !== 'converted') throw new Error(`expected a conversion, got ${result.status}`);
  return result;
}

function nodesOf(yaml: string): Rec[] {
  return (load(yaml) as { nodes: Rec[] }).nodes;
}

const LEGACY_SAMPLES = {
  ISSUE_2930_IMPORT,
  ISSUE_2928_PASTE,
  LEGACY_ROUTER,
  LEGACY_CONDITION_AND_HITL,
  LEGACY_QA_SAMPLE,
};

describe('convertLegacyPipelineYaml: legacy samples', () => {
  it.each(Object.entries(LEGACY_SAMPLES))('%s: every node id is one the runtime admits', (_name, source) => {
    const { yaml } = converted(source);
    for (const node of nodesOf(yaml)) expect(String(node['id'])).toMatch(VALID_GRAPH_ID);
    expect(String((load(yaml) as Rec)['entry_point'])).toMatch(VALID_GRAPH_ID);
  });

  it.each(Object.entries(LEGACY_SAMPLES))('%s: converting the output again changes nothing', (_name, source) => {
    const { yaml } = converted(source);
    expect(convertLegacyPipelineYaml(yaml).status).toBe('unchanged');
  });

  it('issue 2930: renames LLM 1/LLM 2, rewrites the transition, fills the entry point, and warns about `result`', () => {
    const result = converted(ISSUE_2930_IMPORT);
    const document = load(result.yaml) as Rec;
    expect(document['entry_point']).toBe('LLM1');
    expect(nodesOf(result.yaml).map((node) => [node['id'], node['transition']])).toEqual([
      ['LLM1', 'LLM2'],
      ['LLM2', 'END'],
    ]);
    expect(result.changes).toEqual([
      { kind: 'renamed', from: 'LLM 1', to: 'LLM1' },
      { kind: 'renamed', from: 'LLM 2', to: 'LLM2' },
      { kind: 'referencesUpdated', count: 1 },
      { kind: 'entryPointAdded', to: 'LLM1' },
    ]);
    // Warned, not renamed: the state key and every template that reads it stay as written.
    expect(result.warnings).toEqual([{ kind: 'reservedStateKey', key: 'result' }]);
    expect(Object.keys((document['state'] as Rec) ?? {})).toEqual(['input', 'messages', 'result']);
    expect(nodesOf(result.yaml)[1]?.['input_mapping']).toEqual({ task: { type: 'fstring', value: 'Translate: {result}' } });
  });

  it('issue 2928: keeps the author\'s comments and quoting, and touches only the ids', () => {
    const { yaml } = converted(ISSUE_2928_PASTE);
    // Every full-line comment of the paste survives, read from the fixture itself.
    const comments = ISSUE_2928_PASTE.split('\n').filter((line) => line.trimStart().startsWith('#'));
    expect(comments.length).toBeGreaterThan(0);
    for (const comment of comments) expect(yaml).toContain(comment);
    expect(yaml).toContain('  # first step');
    expect(yaml).toContain('transition: LLM2 # then translate');
    expect(yaml).toContain('- id: "LLM2"');
    expect(yaml.split('\n').length).toBe(ISSUE_2928_PASTE.split('\n').length);
  });

  it('legacy router: the condition template is untouched and still selects the renamed nodes', () => {
    const { yaml } = converted(LEGACY_ROUTER);
    const router = nodesOf(yaml)[0] as Rec;
    expect(router['condition']).toBe((nodesOf(LEGACY_ROUTER)[0] as Rec)['condition']);
    const routes = router['routes'] as string[];
    expect(routes).toEqual(['Billingagent', 'Supportagent']);
    // What the template prints for each branch still names exactly one declared route.
    for (const printed of ['Billing agent', 'Support agent']) {
      expect(routes.filter((route) => routeLabel(route) === routeLabel(printed))).toHaveLength(1);
    }
    expect((load(yaml) as Rec)['interrupt_before']).toEqual(['Supportagent']);
  });

  it('legacy inline condition, HITL routes and the error route are all rewritten', () => {
    const { yaml } = converted(LEGACY_CONDITION_AND_HITL);
    const [draft, review, send] = nodesOf(yaml) as [Rec, Rec, Rec];
    expect(draft['condition']).toMatchObject({ conditional_outputs: ['Humanreview'], default_output: 'END' });
    expect(review['routes']).toEqual({ approve: 'Sendreply', reject: 'Draftreply' });
    expect(send['settings']).toEqual({ error_transition: 'Humanreview' });
  });

  it('the new id is the legacy runtime\'s own name for the node (clean_string)', () => {
    expect(legacyNodeName('LLM 1')).toBe('LLM1');
    expect(legacyNodeName('Step 1.5: draft')).toBe('Step1_5draft');
    expect(legacyNodeName('Agent_1')).toBe('Agent_1');
  });
});

describe('convertLegacyPipelineYaml: positions and edge cases', () => {
  it('rewrites map workers, parallel branch targets, decision nodes and recovery routes', () => {
    const source = [
      'entry_point: Fan out',
      'nodes:',
      '  - id: Fan out',
      '    type: parallel',
      '    branches:',
      '      - id: left',
      '        node: Left step',
      '  - id: Left step',
      '    type: map',
      '    worker: Pick one',
      '    recovery:',
      '      on_failure:',
      '        route: Pick one',
      '  - id: Pick one',
      '    type: decision',
      '    nodes: [Left step, END]',
      '    default_output: Fan out',
      '',
    ].join('\n');
    const [fan, left, pick] = nodesOf(converted(source).yaml) as [Rec, Rec, Rec];
    expect(fan['branches']).toEqual([{ id: 'left', node: 'Leftstep' }]);
    expect(left['worker']).toBe('Pickone');
    expect(left['recovery']).toEqual({ on_failure: { route: 'Pickone' } });
    expect(pick['nodes']).toEqual(['Leftstep', 'END']);
    expect(pick['default_output']).toBe('Fanout');
  });

  it('resolves a reference the legacy runtime only matched after cleaning it', () => {
    const { yaml } = converted('entry_point: A\nnodes:\n  - id: A\n    type: llm\n    transition: B 2\n  - id: B2\n    type: llm\n');
    expect(nodesOf(yaml)[0]?.['transition']).toBe('B2');
  });

  it('leaves a valid native pipeline alone', () => {
    const source = 'entry_point: Agent_1\nnodes:\n  - id: Agent_1\n    type: llm\n    transition: END\n';
    expect(convertLegacyPipelineYaml(source)).toEqual({ status: 'unchanged', warnings: [] });
  });

  it('fills a missing entry point even when every id is already valid', () => {
    const { yaml, changes } = converted('nodes:\n  - id: Agent_1\n    type: llm\n');
    expect((load(yaml) as Rec)['entry_point']).toBe('Agent_1');
    expect(changes).toEqual([{ kind: 'entryPointAdded', to: 'Agent_1' }]);
  });

  it('fills an empty entry point where it stands', () => {
    const { yaml } = converted("entry_point: ''\nnodes:\n  - id: Agent_1\n    type: llm\n");
    expect(yaml).toBe("entry_point: 'Agent_1'\nnodes:\n  - id: Agent_1\n    type: llm\n");
  });

  it('quotes a new id that plain YAML would read as something else', () => {
    const { yaml } = converted('nodes:\n  - id: 1 e5\n    type: llm\n');
    expect(nodesOf(yaml)[0]?.['id']).toBe('1e5');
    expect((load(yaml) as Rec)['entry_point']).toBe('1e5');
  });

  it('falls back to writing the value when an id is reached through an alias, and stays the same pipeline', () => {
    const { yaml } = converted('entry_point: &first a b\nnodes:\n  - id: a b\n    type: llm\n    transition: *first\n');
    expect(load(yaml)).toEqual({ entry_point: 'ab', nodes: [{ id: 'ab', type: 'llm', transition: 'ab' }] });
  });

  it('keeps integer ids as the runtime reads them', () => {
    const { yaml } = converted('nodes:\n  - id: 1\n    type: llm\n    transition: Step 2\n  - id: Step 2\n    type: llm\n');
    expect(nodesOf(yaml).map((node) => String(node['id']))).toEqual(['1', 'Step2']);
  });

  it('is deterministic', () => {
    expect(convertLegacyPipelineYaml(LEGACY_ROUTER)).toEqual(convertLegacyPipelineYaml(LEGACY_ROUTER));
  });

  it('ignores what is not one pipeline document', () => {
    expect(convertLegacyPipelineYaml('nodes: [').status).toBe('notPipeline');
    expect(convertLegacyPipelineYaml('just: text').status).toBe('notPipeline');
    expect(convertLegacyPipelineYaml('nodes: []\n---\nnodes: []\n').status).toBe('notPipeline');
  });
});

describe('convertLegacyPipelineYaml: refusals name the node', () => {
  it('refuses a rename that would merge two nodes', () => {
    expect(convertLegacyPipelineYaml('nodes:\n  - id: LLM 1\n    type: llm\n  - id: LLM1\n    type: llm\n')).toEqual({
      status: 'refused',
      refusal: { kind: 'idCollision', ids: ['LLM 1', 'LLM1'], to: 'LLM1' },
      warnings: [],
    });
  });

  it('refuses an id with nothing legal in it', () => {
    expect(convertLegacyPipelineYaml('nodes:\n  - id: Шаг\n    type: llm\n')).toMatchObject({ status: 'refused', refusal: { kind: 'idEmpty', id: 'Шаг' } });
  });

  it('refuses an id that would become END', () => {
    expect(convertLegacyPipelineYaml('nodes:\n  - id: E N D\n    type: llm\n')).toMatchObject({ status: 'refused', refusal: { kind: 'idIsEnd', id: 'E N D' } });
  });

  it('refuses an id over the runtime bound', () => {
    const id = `${'a'.repeat(129)} b`;
    expect(convertLegacyPipelineYaml(`nodes:\n  - id: ${id}\n    type: llm\n`)).toMatchObject({ status: 'refused', refusal: { kind: 'idTooLong', id } });
  });

  it('refuses a long id made only of legal characters, which cleaning cannot shorten', () => {
    const id = 'a'.repeat(150);
    expect(convertLegacyPipelineYaml(`nodes:\n  - id: ${id}\n    type: llm\n`)).toMatchObject({ status: 'refused', refusal: { kind: 'idTooLong', id } });
  });

  it('does not count a reference already written in the renamed form', () => {
    const result = convertLegacyPipelineYaml('entry_point: LLM 1\nnodes:\n  - id: LLM 1\n    type: llm\n    transition: LLM2\n  - id: LLM2\n    type: llm\n    transition: LLM1\n');
    expect(result).toMatchObject({ status: 'converted' });
    // Only entry_point needed rewriting: `transition: LLM1` already named the renamed node.
    expect(result.status === 'converted' ? result.changes : []).toContainEqual({ kind: 'referencesUpdated', count: 1 });
  });

  it('still reports the reserved state keys when it refuses', () => {
    const result = convertLegacyPipelineYaml('state:\n  output:\n    type: str\nnodes:\n  - id: LLM 1\n  - id: LLM1\n');
    expect(result).toMatchObject({ status: 'refused', warnings: [{ kind: 'reservedStateKey', key: 'output' }] });
  });
});

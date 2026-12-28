import { describe, expect, it } from 'vitest';

import type { ApplicationVersionDetail } from '@/shared/api/generated/model';

import { extractAgentCompareData, matchDependencies, sortVersionsNewestFirst } from './compareVersions';

describe('extractAgentCompareData', () => {
  it('defaults every field, so an absent version renders empty panes rather than throwing', () => {
    expect(extractAgentCompareData(undefined)).toEqual({
      instructions: '',
      welcomeMessage: '',
      conversationStarters: [],
      tools: [],
      keepReadyModules: [],
    });
  });

  it('reads the four compared fields off a version detail', () => {
    const detail = {
      instructions: 'be brief',
      welcome_message: 'hi',
      conversation_starters: ['a', 'b'],
      tools: [{ id: '00000004-0000-4000-8001-000000000000', name: 'jira', type: 'toolkit' }],
    } as unknown as ApplicationVersionDetail;
    const data = extractAgentCompareData(detail);
    expect(data.instructions).toBe('be brief');
    expect(data.welcomeMessage).toBe('hi');
    expect(data.conversationStarters).toEqual(['a', 'b']);
    expect(data.tools).toEqual([{ id: '00000004-0000-4000-8001-000000000000', name: 'jira', entityType: 'toolkit', keepReady: false }]);
  });

  /**
   * The baseline's `resolveToolId`: an application tool is identified by the
   * APPLICATION it points at. Matching on the tool row id instead would
   * report the same agent as "only in this version" whenever the two
   * versions attached it through different rows.
   */
  it('identifies an application tool by settings.application_id, not the row id', () => {
    const detail = {
      tools: [{ id: 99, name: 'helper', type: 'application', settings: { application_id: '00000012-0000-4000-8001-000000000000' } }],
    } as unknown as ApplicationVersionDetail;
    expect(extractAgentCompareData(detail).tools[0]).toEqual({ id: '00000012-0000-4000-8001-000000000000', name: 'helper', entityType: 'agent', keepReady: false });
  });

  it('marks an application tool with agent_type=pipeline as a pipeline, and falls back to toolkit otherwise', () => {
    const detail = {
      tools: [
        { id: 1, name: 'flow', type: 'application', agent_type: 'pipeline', settings: { application_id: '00000003-0000-4000-8001-000000000000' } },
        { id: 2, name: 'skill', type: 'skill', entity_type: 'skill' },
        { id: 3, name: 'mystery' },
      ],
    } as unknown as ApplicationVersionDetail;
    expect(extractAgentCompareData(detail).tools.map((tool) => tool.entityType)).toEqual(['pipeline', 'skill', 'toolkit']);
  });
});

describe('issue 3467: a toolkit on a version read', () => {
  /** `entity_type` on these rows is the attachment's OWNER (`agent`). */
  const versionWith = () =>
    ({ tools: [{ id: '00000067-0000-4000-8001-000000000000', tool_id: '00000067-0000-4000-8001-000000000000', name: 'qa5-hitl-del', type: 'artifact', entity_type: 'agent' }] }) as unknown as ApplicationVersionDetail;

  it('is a toolkit, whatever the owner column says', () => {
    expect(extractAgentCompareData(versionWith()).tools[0]).toEqual({ id: '00000067-0000-4000-8001-000000000000', name: 'qa5-hitl-del', entityType: 'toolkit', keepReady: false });
  });

  it('pairs into one row when both versions attach it', () => {
    const rows = matchDependencies(extractAgentCompareData(versionWith()).tools, extractAgentCompareData(versionWith()).tools);
    expect(rows).toHaveLength(1);
    expect(rows[0]?.left?.name).toBe('qa5-hitl-del');
    expect(rows[0]?.right?.name).toBe('qa5-hitl-del');
  });

  it('marks an MCP connection as mcp, by its type or by meta.mcp', () => {
    const detail = {
      tools: [
        { id: '00000005-0000-4000-8001-000000000000', tool_id: '00000005-0000-4000-8001-000000000000', name: 'remote', type: 'mcp_github', entity_type: 'agent' },
        { id: '00000006-0000-4000-8001-000000000000', tool_id: '00000006-0000-4000-8001-000000000000', name: 'flagged', type: 'custom_server', entity_type: 'agent', meta: { mcp: true } },
      ],
    } as unknown as ApplicationVersionDetail;
    expect(extractAgentCompareData(detail).tools.map((tool) => tool.entityType)).toEqual(['mcp', 'mcp']);
  });

  it('keeps a skill row a skill whichever field names it', () => {
    const detail = {
      tools: [
        { id: 's1', name: 'by type', type: 'skill', entity_type: 'agent' },
        { id: 's2', name: 'by entity_type', type: 'toolkit', entity_type: 'skill' },
      ],
    } as unknown as ApplicationVersionDetail;
    expect(extractAgentCompareData(detail).tools.map((tool) => tool.entityType)).toEqual(['skill', 'skill']);
  });
});

describe('matchDependencies', () => {
  const left = [{ id: '00000001-0000-4000-8001-000000000000', name: 'jira', entityType: 'toolkit', keepReady: false }, { id: '00000002-0000-4000-8001-000000000000', name: 'only-left', entityType: 'toolkit', keepReady: false }];
  const right = [{ id: '00000001-0000-4000-8001-000000000000', name: 'jira', entityType: 'toolkit', keepReady: false }, { id: '00000003-0000-4000-8001-000000000000', name: 'only-right', entityType: 'toolkit', keepReady: false }];

  it('pairs shared dependencies and leaves one side null for the unique ones', () => {
    const rows = matchDependencies(left, right);
    expect(rows).toHaveLength(3);
    expect(rows[0]).toMatchObject({ key: 'toolkit:00000001-0000-4000-8001-000000000000' });
    expect(rows[0]?.left?.name).toBe('jira');
    expect(rows[0]?.right?.name).toBe('jira');
    expect(rows[1]?.right).toBeNull();
    expect(rows[2]?.left).toBeNull();
  });

  it('keys on entityType too — the same id under two types is two dependencies', () => {
    const rows = matchDependencies([{ id: '00000001-0000-4000-8001-000000000000', name: 'a', entityType: 'toolkit', keepReady: false }], [{ id: '00000001-0000-4000-8001-000000000000', name: 'b', entityType: 'skill', keepReady: false }]);
    expect(rows.map((row) => row.key)).toEqual(['toolkit:00000001-0000-4000-8001-000000000000', 'skill:00000001-0000-4000-8001-000000000000']);
  });

  it('returns nothing when neither version attaches anything', () => {
    expect(matchDependencies([], [])).toEqual([]);
  });
});

describe('sortVersionsNewestFirst', () => {
  it('orders by created_at, newest first', () => {
    const sorted = sortVersionsNewestFirst([
      { id: '00000001-0000-4000-8001-000000000000', created_at: '2026-01-01T00:00:00Z' },
      { id: '00000002-0000-4000-8001-000000000000', created_at: '2026-03-01T00:00:00Z' },
      { id: '00000003-0000-4000-8001-000000000000', created_at: '2026-02-01T00:00:00Z' },
    ]);
    expect(sorted.map((version) => version.id)).toEqual(['00000002-0000-4000-8001-000000000000', '00000003-0000-4000-8001-000000000000', '00000001-0000-4000-8001-000000000000']);
  });

  /** An unparseable date must not poison the comparator with NaN. */
  it('sorts versions with no usable timestamp last', () => {
    const sorted = sortVersionsNewestFirst([
      { id: '00000001-0000-4000-8001-000000000000' },
      { id: '00000002-0000-4000-8001-000000000000', created_at: '2026-01-01T00:00:00Z' },
      { id: '00000003-0000-4000-8001-000000000000', created_at: 'not a date' },
    ]);
    expect(sorted[0]?.id).toBe('00000002-0000-4000-8001-000000000000');
    expect(sorted.map((version) => version.id).slice(1).sort()).toEqual(['00000001-0000-4000-8001-000000000000', '00000003-0000-4000-8001-000000000000']);
  });

  it('does not mutate the input', () => {
    const input = [{ id: '00000001-0000-4000-8001-000000000000', created_at: '2026-01-01T00:00:00Z' }, { id: '00000002-0000-4000-8001-000000000000', created_at: '2026-03-01T00:00:00Z' }];
    sortVersionsNewestFirst(input);
    expect(input.map((version) => version.id)).toEqual(['00000001-0000-4000-8001-000000000000', '00000002-0000-4000-8001-000000000000']);
  });
});

// ADR-0073, story 4812: the compare of two versions sees what a version keeps ready.
describe('extractAgentCompareData and Keep ready', () => {
  const detail = {
    tools: [
      { id: '00000004-0000-4000-8001-000000000000', name: 'jira', type: 'toolkit', keep_ready: true },
      { id: '00000005-0000-4000-8001-000000000000', name: 'github', type: 'toolkit' },
    ],
    meta: { keep_ready_modules: ['planner', 3] },
  } as unknown as ApplicationVersionDetail;

  it('reads the switch of each toolkit and the modules kept ready', () => {
    const data = extractAgentCompareData(detail);
    expect(data.tools.map((tool) => tool.keepReady)).toEqual([true, false]);
    expect(data.keepReadyModules).toEqual(['planner']);
  });

  it('reads a version made before the setting as nothing kept ready', () => {
    const data = extractAgentCompareData({ tools: [{ id: 'x', name: 'jira', type: 'toolkit' }] } as unknown as ApplicationVersionDetail);
    expect(data.tools[0]?.keepReady).toBe(false);
    expect(data.keepReadyModules).toEqual([]);
  });
});

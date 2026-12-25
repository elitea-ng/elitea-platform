/**
 * The flattening the "+" menu's rows depend on.
 *
 * `PlusChatButton`'s `toEntityItems` reads `item.id` / `item.name`, while
 * `useChatEntityBrowser` returns `{label, participantType, isPublic, data}`
 * with the real id one level down. Handing those through unchanged is not a
 * crash — it is a menu where every row reads "Pipeline 1", "Pipeline 2", …
 * and the select handler receives a wrapper object. That is exactly the kind
 * of defect a render test of either side passes straight through, so it is
 * pinned here at the seam.
 */
import { describe, expect, it } from 'vitest';

import { bucketQueries, toPlusMenuItem } from './usePlusMenuEntities';

describe('toPlusMenuItem', () => {
  it('lifts the label and the wire id out of the candidate wrapper', () => {
    const item = {
      label: 'Nightly digest',
      participantType: 'pipeline' as const,
      isPublic: false,
      data: { id: 'pipe-7', description: 'Summarises the day', type: 'pipeline', version_details: { id: 'v3' } },
    };

    expect(toPlusMenuItem(item, '00000042-0000-4000-8001-000000000000', { pipeline: true })).toEqual({
      id: 'pipe-7',
      name: 'Nightly digest',
      description: 'Summarises the day',
      participantType: 'pipeline',
      type: 'pipeline',
      version_details: { id: 'v3' },
      project_id: '00000042-0000-4000-8001-000000000000',
      agent_type: 'pipeline',
    });
  });

  it('normalises numeric ids and preserves the row project', () => {
    const item = { label: 'Untitled', participantType: 'toolkit' as const, isPublic: false, data: { id: '00000099-0000-4000-8001-000000000000' } };

    expect(toPlusMenuItem(item, undefined)).toEqual({ id: '00000099-0000-4000-8001-000000000000', name: 'Untitled', participantType: 'toolkit' });
  });

  it('marks MCP rows without discarding existing metadata', () => {
    const item = {
      label: 'MCP',
      participantType: 'toolkit' as const,
      isPublic: false,
      data: { id: '7', project_id: '00000009-0000-4000-8001-000000000000', meta: { source: 'catalog' } },
    };

    expect(toPlusMenuItem(item, '00000042-0000-4000-8001-000000000000', { mcp: true })).toMatchObject({
      id: '7',
      project_id: '00000009-0000-4000-8001-000000000000',
      meta: { source: 'catalog', mcp: true },
    });
  });
});

/** #4031: the open submenu's search becomes that one bucket's server query. */
describe('bucketQueries', () => {
  it('searches only the open submenu’s bucket, trimmed', () => {
    expect(bucketQueries({ submenu: 'toolkits', query: ' qa5-files ' })).toEqual({ toolkitQuery: 'qa5-files' });
    expect(bucketQueries({ submenu: 'mcps', query: 'git' })).toEqual({ mcpQuery: 'git' });
    expect(bucketQueries({ submenu: 'agents', query: 'scribe' })).toEqual({ agentQuery: 'scribe' });
    expect(bucketQueries({ submenu: 'pipelines', query: 'digest' })).toEqual({ pipelineQuery: 'digest' });
  });

  it('sends nothing for a blank search, a closed submenu or a submenu that lists no entities', () => {
    expect(bucketQueries({ submenu: 'toolkits', query: '   ' })).toEqual({});
    expect(bucketQueries({ submenu: '', query: '' })).toEqual({});
    expect(bucketQueries({ submenu: 'skills', query: 'deploy' })).toEqual({});
  });
});

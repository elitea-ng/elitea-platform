import { describe, expect, it } from 'vitest';

import { pinnedFirst, toolkitTypeLabel, toTypeTagList } from './toolkitListRows';

describe('toolkitTypeLabel (issue 3956)', () => {
  it('reads a Remote MCP, stored as type "mcp", as Remote', () => {
    expect(toolkitTypeLabel('mcp')).toBe('Remote');
  });

  it('reads every other type as itself', () => {
    expect(toolkitTypeLabel('github')).toBe('github');
    expect(toolkitTypeLabel('mcp_context7')).toBe('mcp_context7');
  });
});

describe('toTypeTagList', () => {
  it('keeps the raw type as what the filter sends and the display word as the label', () => {
    expect(toTypeTagList(['mcp', 'github', 'mcp'])).toEqual([
      { id: '00000001-0000-4000-8001-000000000000', name: 'github', label: 'github' },
      { id: '00000002-0000-4000-8001-000000000000', name: 'mcp', label: 'Remote' },
    ]);
  });
});

describe('pinnedFirst (issue 3957)', () => {
  const rows = [{ id: '11' }, { id: '00000012-0000-4000-8001-000000000000' }, { id: '13' }, { id: '00000014-0000-4000-8001-000000000000' }];

  it('moves the pinned rows to the front, each group in the order served', () => {
    expect(pinnedFirst(rows, ['00000014-0000-4000-8001-000000000000', '00000012-0000-4000-8001-000000000000']).map((row) => row.id)).toEqual(['00000012-0000-4000-8001-000000000000', '00000014-0000-4000-8001-000000000000', '11', '13']);
  });

  it('leaves the order alone with no pins, or before the pins have loaded', () => {
    expect(pinnedFirst(rows, [])).toBe(rows);
    expect(pinnedFirst(rows, undefined)).toBe(rows);
  });

  it('reads the pins and the rows as text, so a GUID id and a number as text both match', () => {
    const guid = '0f8fad5b-d9cb-469f-a165-70867728950e';
    expect(pinnedFirst([{ id: '11' }, { id: guid }], [guid]).map((row) => row.id)).toEqual([guid, '11']);
    expect(pinnedFirst(rows, ['00000014-0000-4000-8001-000000000000']).map((row) => row.id)).toEqual(['00000014-0000-4000-8001-000000000000', '11', '00000012-0000-4000-8001-000000000000', '13']);
  });

  it('ignores a pin of a row that is not loaded', () => {
    expect(pinnedFirst(rows, ['00000099-0000-4000-8001-000000000000']).map((row) => row.id)).toEqual(['11', '00000012-0000-4000-8001-000000000000', '13', '00000014-0000-4000-8001-000000000000']);
  });
});

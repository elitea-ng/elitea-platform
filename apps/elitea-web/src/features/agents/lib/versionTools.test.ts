import { describe, expect, it } from 'vitest';

import { toAgentToolAssociations } from './versionTools';

describe('toAgentToolAssociations', () => {
  it('reads an entity_tool_mapping row\'s settings blob from `config` (where fetchVersionDetails puts it), not `settings`', () => {
    const [tool] = toAgentToolAssociations([
      { id: '00000077-0000-4000-8001-000000000000', tool_id: '00000077-0000-4000-8001-000000000000', entity_type: 'agent', name: 'Github', type: 'github', config: { url: 'https://github.example' } },
    ]);
    // Everything under ToolCard reads `tool.settings` only — a row left with
    // its blob under `config` renders with no URL and an open-in-new-tab
    // button that goes nowhere.
    expect(tool?.settings?.url).toBe('https://github.example');
    expect(tool?.tool_id).toBe('00000077-0000-4000-8001-000000000000');
  });

  it('falls back to `settings` for legacy application_tools rows', () => {
    const [tool] = toAgentToolAssociations([
      { id: '00000009-0000-4000-8001-000000000000', name: 'SubAgent', type: 'application', settings: { application_id: '00000003-0000-4000-8001-000000000000', application_version_id: '00000004-0000-4000-8001-000000000000' } },
    ]);
    expect(tool?.settings?.application_id).toBe('00000003-0000-4000-8001-000000000000');
    expect(tool?.settings?.application_version_id).toBe('00000004-0000-4000-8001-000000000000');
  });

  it('folds the top-level `selected_tools` into settings, where ToolCard reads it from', () => {
    const [tool] = toAgentToolAssociations([
      { id: '00000077-0000-4000-8001-000000000000', tool_id: '00000077-0000-4000-8001-000000000000', type: 'github', selected_tools: ['create_issue', 'list_issues'], config: {} },
    ]);
    expect(tool?.settings?.selected_tools).toEqual(['create_issue', 'list_issues']);
  });

  it('offers the toolkit\'s own enabled tools as the choices and keeps the attachment\'s subset as the selection (#2146)', () => {
    const [tool] = toAgentToolAssociations([
      { id: '00000077-0000-4000-8001-000000000000', tool_id: '00000077-0000-4000-8001-000000000000', type: 'github', selected_tools: ['list_issues'], config: { selected_tools: ['create_issue', 'list_issues'] } },
    ]);
    expect(tool?.settings?.available_tools).toEqual(['create_issue', 'list_issues']);
    expect(tool?.settings?.selected_tools).toEqual(['list_issues']);
  });

  it('tolerates a null/absent blob and a non-array selected_tools without throwing', () => {
    expect(toAgentToolAssociations([{ id: '00000001-0000-4000-8001-000000000000' }, { id: '00000002-0000-4000-8001-000000000000', config: null, selected_tools: {} }])).toEqual([
      { id: '00000001-0000-4000-8001-000000000000', settings: {} },
      { id: '00000002-0000-4000-8001-000000000000', settings: {} },
    ]);
    expect(toAgentToolAssociations(undefined)).toEqual([]);
  });
});

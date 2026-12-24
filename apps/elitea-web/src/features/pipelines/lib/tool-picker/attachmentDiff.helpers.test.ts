import { describe, expect, it } from 'vitest';

import { diffAttachments, getAttachmentKey, isSameToolSet } from './attachmentDiff.helpers';
import type { PickerToolEntry } from './toolPicker.types';

describe('attachmentDiff.helpers', () => {
  it('keys applications by application_id and toolkits by id', () => {
    expect(getAttachmentKey({ id: '00000009-0000-4000-8001-000000000000', type: 'github' })).toBe('toolkit:00000009-0000-4000-8001-000000000000');
    expect(
      getAttachmentKey({ type: 'application', settings: { application_id: '00000042-0000-4000-8001-000000000000' } }),
    ).toBe('application:00000042-0000-4000-8001-000000000000');
  });

  it('compares tool sets order-insensitively', () => {
    expect(isSameToolSet(['a', 'b'], ['b', 'a'])).toBe(true);
    expect(isSameToolSet(['a'], ['a', 'b'])).toBe(false);
    expect(isSameToolSet(undefined, [])).toBe(true);
  });

  it('computes added, removed, selectedToolsChanged, and versionChanged diffs', () => {
    const initial: PickerToolEntry[] = [
      { id: '00000001-0000-4000-8001-000000000000', type: 'github', settings: { selected_tools: ['a', 'b'] } },
      { id: '00000002-0000-4000-8001-000000000000', type: 'jira', settings: { selected_tools: ['search'] } },
      { type: 'application', name: 'Bot', settings: { application_id: '00000010-0000-4000-8001-000000000000', application_version_id: '00000001-0000-4000-8001-000000000000' } },
    ];
    const current: PickerToolEntry[] = [
      { id: '00000001-0000-4000-8001-000000000000', type: 'github', settings: { selected_tools: ['a'] } },
      { id: '00000003-0000-4000-8001-000000000000', type: 'slack', settings: { selected_tools: ['post'] } },
      { type: 'application', name: 'Bot', settings: { application_id: '00000010-0000-4000-8001-000000000000', application_version_id: '00000002-0000-4000-8001-000000000000' } },
    ];

    const diff = diffAttachments(initial, current);
    expect(diff.hasChanges).toBe(true);
    expect(diff.added.map((t) => t.id)).toEqual(['00000003-0000-4000-8001-000000000000']);
    expect(diff.removed.map((t) => t.id)).toEqual(['00000002-0000-4000-8001-000000000000']);
    expect(diff.selectedToolsChanged.map((t) => t.id)).toEqual(['00000001-0000-4000-8001-000000000000']);
    expect(diff.versionChanged).toHaveLength(1);
    expect(diff.versionChanged[0]?.tool.settings?.application_version_id).toBe('00000002-0000-4000-8001-000000000000');
    expect(diff.versionChanged[0]?.initialTool.settings?.application_version_id).toBe('00000001-0000-4000-8001-000000000000');
  });

  it('reports hasChanges=false when nothing changed', () => {
    const tools: PickerToolEntry[] = [
      { id: '00000001-0000-4000-8001-000000000000', type: 'github', settings: { selected_tools: ['b', 'a'] } },
    ];
    const sameOrderSwapped: PickerToolEntry[] = [
      { id: '00000001-0000-4000-8001-000000000000', type: 'github', settings: { selected_tools: ['a', 'b'] } },
    ];
    expect(diffAttachments(tools, sameOrderSwapped).hasChanges).toBe(false);
  });
});

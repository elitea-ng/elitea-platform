import { act, renderHook } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { announceToolkitDeleted, useDeletedNotice } from './toolkitDeletedNotice';

describe('the deleted notice (issue 3958)', () => {
  it('names the deleted MCP or toolkit', () => {
    announceToolkitDeleted('Ctx7', true);
    expect(renderHook(() => useDeletedNotice()).result.current.message).toBe('The MCP "Ctx7" has been deleted.');
    announceToolkitDeleted('Jira', false);
    expect(renderHook(() => useDeletedNotice()).result.current.message).toBe('The toolkit "Jira" has been deleted.');
  });

  it('is taken once: the next list to mount (Back, or a reload) shows nothing', () => {
    announceToolkitDeleted('Ctx7', true);
    const first = renderHook(() => useDeletedNotice());
    expect(first.result.current.message).toBe('The MCP "Ctx7" has been deleted.');
    expect(renderHook(() => useDeletedNotice()).result.current.message).toBeUndefined();
  });

  it('stays closed once closed, whatever re-renders the list', () => {
    announceToolkitDeleted('Ctx7', true);
    const view = renderHook(() => useDeletedNotice());
    act(() => view.result.current.onClose());
    view.rerender();
    expect(view.result.current.message).toBeUndefined();
  });
});

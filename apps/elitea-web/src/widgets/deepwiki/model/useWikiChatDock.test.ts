/** The docked chat's scope belongs to the page it was asked from (issue 3990). */
import { act, renderHook } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { WHOLE_WIKI } from './chatScope';
import { useWikiChatDock } from './useWikiChatDock';

const A = { kind: 'page', pageKey: 'wiki_pages/a.md', page: 'A' } as const;

describe('useWikiChatDock', () => {
  it('opens the chat with the scope and the question an entry point asks with', () => {
    const openChat = vi.fn();
    const { result } = renderHook(() => useWikiChatDock(openChat, 'wiki_pages/a.md'));
    act(() => {
      result.current.ask({ scope: A, question: 'Explain A' });
    });
    expect(openChat).toHaveBeenCalledTimes(1);
    expect(result.current.scope).toEqual(A);
    expect(result.current.prefill).toEqual({ text: 'Explain A', nonce: 1 });
  });

  it('falls back to the whole wiki once the reader opens another page', () => {
    const initialProps: { page: string | null } = { page: 'wiki_pages/a.md' };
    const view = renderHook(({ page }: { page: string | null }) => useWikiChatDock(vi.fn(), page), {
      initialProps,
    });
    act(() => {
      view.result.current.ask({ scope: A });
    });
    view.rerender({ page: 'wiki_pages/a.md' });
    expect(view.result.current.scope).toEqual(A);
    view.rerender({ page: 'wiki_pages/b.md' });
    expect(view.result.current.scope).toEqual(WHOLE_WIKI);
  });
});

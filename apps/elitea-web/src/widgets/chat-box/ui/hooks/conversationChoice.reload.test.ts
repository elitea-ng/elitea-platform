/** Issue 4089: a composer choice of a conversation holds across a page reload. */
import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { clearNamespace, createStorage } from '@/shared/lib/storage';

const ORCHESTRATOR = 'chat.orchestrator';
const TOOL = { toolkit: 'github', tool: 'delete_branch' };

/** A page load: the hooks' modules are read anew, so nothing is left in memory. */
async function loadPage() {
  vi.resetModules();
  const [{ useOrchestratorModeState }, { useChatBoxUnattended }] = await Promise.all([import('./useOrchestratorModeState'), import('./useChatBoxUnattended')]);
  return {
    orchestrator: (key?: string, createdKey?: string) =>
      renderHook((props: { readonly key: string | undefined; readonly createdKey?: string | undefined }) => useOrchestratorModeState(props, false), { initialProps: { key, createdKey } }),
    unattended: (key: string) => renderHook(() => useChatBoxUnattended({ key }, [TOOL])),
  };
}

const stored = () => createStorage('local').getJSON<[string, unknown][]>(ORCHESTRATOR);

beforeEach(clearNamespace);
afterEach(() => { vi.restoreAllMocks(); });

describe('the Orchestrator choice after a reload', () => {
  it('stays off in its conversation, and is on in every other and in a new chat', async () => {
    const before = (await loadPage()).orchestrator('conv-a');
    act(() => before.result.current.binding?.onToggle());

    const page = await loadPage();
    expect(page.orchestrator('conv-a').result.current.enabled).toBe(false);
    expect(page.orchestrator('conv-b').result.current.enabled).toBe(true);
    expect(page.orchestrator().result.current.enabled).toBe(true);
  });

  it('is found when the conversation loads after its route id', async () => {
    const before = (await loadPage()).orchestrator('conv-a');
    act(() => before.result.current.binding?.onToggle());
    const after = (await loadPage()).orchestrator('pending:7');
    after.rerender({ key: 'conv-a', createdKey: undefined });
    expect(after.result.current.enabled).toBe(false);
  });

  it('stays off when it was made before the first send, and an untouched default is not stored', async () => {
    const page = await loadPage();
    const made = page.orchestrator();
    act(() => made.result.current.binding?.onToggle());
    made.rerender({ key: 'conv-new', createdKey: 'conv-new' });
    page.orchestrator().rerender({ key: 'conv-untouched', createdKey: 'conv-untouched' });
    expect(stored()).toEqual([['conv-new', false]]);
    expect((await loadPage()).orchestrator('conv-new').result.current.enabled).toBe(false);
  });

  it('keeps the 200 newest conversations', async () => {
    createStorage('local').setJSON(ORCHESTRATOR, Array.from({ length: 200 }, (_, i) => [`old-${i}`, false]));
    const { result } = (await loadPage()).orchestrator('conv-a');
    act(() => result.current.binding?.onToggle());
    expect(stored()).toHaveLength(200);
    expect(stored()?.[0]?.[0]).toBe('old-1');
    expect(stored()?.at(-1)).toEqual(['conv-a', false]);
  });

  it('ignores corrupt storage, entry by entry', async () => {
    createStorage('local').set(ORCHESTRATOR, '{broken');
    expect((await loadPage()).orchestrator('conv-a').result.current.enabled).toBe(true);
    createStorage('local').setJSON(ORCHESTRATOR, [null, ['conv-b', 'no'], ['conv-a', false]]);
    const page = await loadPage();
    expect(page.orchestrator('conv-a').result.current.enabled).toBe(false);
    expect(page.orchestrator('conv-b').result.current.enabled).toBe(true);
  });

  it('works for the visit when storage is blocked', async () => {
    const blocked = () => { throw new Error('blocked'); };
    vi.spyOn(window, 'localStorage', 'get').mockImplementation(blocked);
    const page = await loadPage();
    const first = page.orchestrator('conv-a');
    act(() => first.result.current.binding?.onToggle());
    expect(first.result.current.enabled).toBe(false);
    expect(page.orchestrator('conv-a').result.current.enabled).toBe(false);
  });

  it('is gone after the sign-out sweep, in memory too', async () => {
    const page = await loadPage();
    const { result } = page.orchestrator('conv-a');
    act(() => result.current.binding?.onToggle());
    // The page's own copy of the storage module: `loadPage` read it anew.
    (await import('@/shared/lib/storage')).clearNamespace();
    expect(page.orchestrator('conv-a').result.current.enabled).toBe(true);
  });
});

describe('"Run to completion" after a reload', () => {
  it('stays off, and the sensitive tools a grant named must be selected again', async () => {
    const page = await loadPage();
    const off = page.unattended('conv-off');
    act(() => off.result.current.setChoice({ ...off.result.current.choice, on: false }));
    const named = page.unattended('conv-named');
    const { choice } = named.result.current;
    act(() => named.result.current.setChoice({ ...choice, grant: { ...choice.grant, goal_check: false, sensitive_tools: [TOOL] } }));
    expect(page.unattended('conv-named').result.current.choice.grant.sensitive_tools).toEqual([TOOL]);

    const reloaded = await loadPage();
    expect(reloaded.unattended('conv-off').result.current.wire()).toBeUndefined();
    expect(reloaded.unattended('conv-named').result.current.choice.grant).toMatchObject({ goal_check: false, sensitive_tools: [] });
  });
});

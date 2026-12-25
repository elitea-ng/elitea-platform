import { afterEach, describe, expect, it, vi } from 'vitest';

import { createWorkspaceIpc, tauriWorkspaceIpc, WorkspaceIpcError, type AgentEvent, type ListenFn } from './workspaceIpc';
import { createFakeWorkspaceIpc } from './workspaceIpc.fake';

const noListen: ListenFn = () => Promise.resolve(() => undefined);

describe('createWorkspaceIpc', () => {
  it('maps every command to its host name and snake_case arguments', async () => {
    const invoke = vi.fn().mockImplementation((command: string) => Promise.resolve(command === 'workspace_list' ? [] : null));
    const ipc = createWorkspaceIpc(invoke, noListen);

    await ipc.open();
    await ipc.list();
    await ipc.remove('w1');
    await ipc.bindProject('w1', '00000007-0000-4000-8001-000000000000');
    await ipc.files('w1', 'main');
    await ipc.files('w1', '', 10);
    await ipc.commands('w1');
    await ipc.startTurn({
      workspace_id: 'w1',
      project_id: '00000007-0000-4000-8001-000000000000',
      conversation_id: 'c1',
      application_id: '00000003-0000-4000-8001-000000000000',
      version_id: '00000009-0000-4000-8001-000000000000',
      prompt: 'hi',
      plan_mode: true,
      mentions: ['src/main.rs', 'docs/'],
      skills: ['Style'],
    });
    await ipc.prewarm({ project_id: '00000007-0000-4000-8001-000000000000', application_id: '00000003-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', conversation_id: 'c1' });
    await ipc.retryCommit('e1');
    await ipc.cancelTurn('t1');
    await ipc.turnStatus('t1');
    await ipc.respondApproval('r1', 'allow_always');
    await ipc.respondApproval('r2', 'decline', 'Keep the old name');
    await ipc.turnChanges('t1');
    await ipc.restore('t1');
    await ipc.restore('t1', 'a/b.txt');
    await ipc.restore('t1', undefined, { confirmOlder: true });
    await ipc.restorePreview('t1');

    expect(invoke.mock.calls).toEqual([
      ['workspace_open'],
      ['workspace_list'],
      ['workspace_remove', { id: 'w1' }],
      ['workspace_bind_project', { id: 'w1', project_id: '00000007-0000-4000-8001-000000000000' }],
      ['workspace_files', { workspace_id: 'w1', query: 'main' }],
      ['workspace_files', { workspace_id: 'w1', query: '', limit: 10 }],
      ['commands_list', { workspace_id: 'w1' }],
      [
        'agent_turn_start',
        { workspace_id: 'w1', project_id: '00000007-0000-4000-8001-000000000000', conversation_id: 'c1', application_id: '00000003-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', prompt: 'hi', plan_mode: true, mentions: ['src/main.rs', 'docs/'], skills: ['Style'] },
      ],
      ['agent_prewarm', { project_id: '00000007-0000-4000-8001-000000000000', application_id: '00000003-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', conversation_id: 'c1' }],
      ['turn_commit_retry', { execution_id: 'e1' }],
      ['agent_turn_cancel', { turn_id: 't1' }],
      ['agent_turn_status', { turn_id: 't1' }],
      ['approval_respond', { request_id: 'r1', decision: 'allow_always' }],
      ['approval_respond', { request_id: 'r2', decision: 'decline', feedback: 'Keep the old name' }],
      ['turn_changes', { turn_id: 't1' }],
      ['checkpoint_restore', { turn_id: 't1' }],
      ['checkpoint_restore', { turn_id: 't1', path: 'a/b.txt' }],
      ['checkpoint_restore', { turn_id: 't1', confirm_older: true }],
      ['checkpoint_preview', { turn_id: 't1' }],
    ]);
  });

  it('reads and deletes a thread\'s history, unwrapping the host\'s answers', async () => {
    const turn = { turn_id: 't1', events: [] };
    const invoke = vi.fn().mockResolvedValueOnce({ turns: [turn] }).mockResolvedValueOnce({ deleted: 1 });
    const ipc = createWorkspaceIpc(invoke, noListen);
    expect(await ipc.threadHistory('w1', '00000042-0000-4000-8001-000000000000')).toEqual([turn]);
    expect(await ipc.deleteThreadHistory('w1', '00000042-0000-4000-8001-000000000000')).toBe(1);
    expect(invoke.mock.calls).toEqual([
      ['thread_history', { workspace_id: 'w1', conversation_id: '00000042-0000-4000-8001-000000000000' }],
      ['thread_history_delete', { workspace_id: 'w1', conversation_id: '00000042-0000-4000-8001-000000000000' }],
    ]);
  });

  it('copies a thread into a fork, with or without a fork point turn', async () => {
    const invoke = vi.fn().mockResolvedValueOnce({ copied: 2 }).mockResolvedValueOnce({ copied: 3 });
    const ipc = createWorkspaceIpc(invoke, noListen);
    const request = { workspaceId: 'w1', sourceConversationId: '00000042-0000-4000-8001-000000000000', targetConversationId: '00000088-0000-4000-8001-000000000000', targetConversationUuid: 'u-88' };
    expect(await ipc.forkThreadHistory({ ...request, upToTurnId: 't2' })).toBe(2);
    expect(await ipc.forkThreadHistory({ ...request, messageIds: { 'q-a': 'q-b' } })).toBe(3);
    const args = { workspace_id: 'w1', source_conversation_id: '00000042-0000-4000-8001-000000000000', target_conversation_id: '00000088-0000-4000-8001-000000000000', target_conversation_uuid: 'u-88' };
    expect(invoke.mock.calls).toEqual([
      ['thread_history_fork', { ...args, up_to_turn_id: 't2' }],
      ['thread_history_fork', { ...args, message_ids: { 'q-a': 'q-b' } }],
    ]);
  });

  it("rejects with the host's {code, message} as a WorkspaceIpcError", async () => {
    const invoke = vi.fn().mockRejectedValueOnce({ code: 'workspace_busy', message: 'A turn is already running in this workspace.' });
    const ipc = createWorkspaceIpc(invoke, noListen);
    const error: unknown = await ipc.remove('w1').catch((e: unknown) => e);
    expect(error).toBeInstanceOf(WorkspaceIpcError);
    expect(error).toMatchObject({ code: 'workspace_busy', message: 'A turn is already running in this workspace.' });

    invoke.mockRejectedValueOnce('a plain host string');
    await expect(ipc.list()).rejects.toMatchObject({ code: 'unknown', message: 'a plain host string' });
  });

  it('subscribes to agent://event and hands each payload to the handler', async () => {
    let deliver: ((payload: unknown) => void) | undefined;
    const listen: ListenFn = (channel, handler) => {
      expect(channel).toBe('agent://event');
      deliver = handler;
      return Promise.resolve(() => undefined);
    };
    const ipc = createWorkspaceIpc(vi.fn(), listen);
    const seen: AgentEvent[] = [];
    await ipc.onEvent((event) => seen.push(event));

    const event: AgentEvent = { turn_id: 't', seq: 1, kind: 'text_delta', payload: { text: 'x' } };
    deliver?.(event);
    expect(seen).toEqual([event]);
  });
});

describe('tauriWorkspaceIpc', () => {
  afterEach(() => {
    delete (globalThis as { __TAURI_INTERNALS__?: unknown }).__TAURI_INTERNALS__;
  });

  it('is undefined outside the Tauri webview', () => {
    expect(tauriWorkspaceIpc()).toBeUndefined();
  });

  it('listens through the event plugin and unlistens with the id it was given', async () => {
    const callbacks: ((envelope: { event: string; id: string; payload: unknown }) => void)[] = [];
    const invoke = vi.fn((command: string) => Promise.resolve(command === 'plugin:event|listen' ? 42 : undefined));
    (globalThis as { __TAURI_INTERNALS__?: unknown }).__TAURI_INTERNALS__ = {
      invoke,
      transformCallback: (callback: (envelope: { event: string; id: string; payload: unknown }) => void) => callbacks.push(callback),
    };

    const ipc = tauriWorkspaceIpc();
    const seen: AgentEvent[] = [];
    const off = await ipc?.onEvent((event) => seen.push(event));

    expect(invoke).toHaveBeenCalledWith('plugin:event|listen', { event: 'agent://event', target: { kind: 'Any' }, handler: 1 });
    const event: AgentEvent = { turn_id: 't', seq: 1, kind: 'error', payload: { code: 'x', message: 'boom' } };
    callbacks[0]?.({ event: 'agent://event', id: '00000042-0000-4000-8001-000000000000', payload: event });
    expect(seen).toEqual([event]);
    // A refusal's notice fields (ADR-0058 E6.5) pass through as the host sent them.
    const refused: AgentEvent = {
      turn_id: 't', seq: 2, kind: 'error',
      payload: { code: 'model_gateway.guardrail_blocked', message: 'the model gateway refused the request', stage: 'input', reference: '3f2a9c4e8b1d6a7f0e5c2b9d4a8f1e6c', execution_id: 'exec-1' },
    };
    callbacks[0]?.({ event: 'agent://event', id: '00000042-0000-4000-8001-000000000000', payload: refused });
    expect(seen).toEqual([event, refused]);

    off?.();
    expect(invoke).toHaveBeenCalledWith('plugin:event|unlisten', { event: 'agent://event', eventId: 42 });
  });
});

describe('createFakeWorkspaceIpc', () => {
  it('behaves like the host for the workspace commands and records turn calls', async () => {
    const folder = { id: 'w1', path: '/tmp/a', name: 'a', project_id: null, is_git: true };
    const ipc = createFakeWorkspaceIpc({ nextOpen: folder });

    expect(await ipc.open()).toEqual(folder);
    await ipc.bindProject('w1', '00000005-0000-4000-8001-000000000000');
    expect((await ipc.list())[0]?.project_id).toBe('00000005-0000-4000-8001-000000000000');
    await ipc.remove('w1');
    expect(await ipc.list()).toEqual([]);

    ipc.setChanges('t', { files: [{ path: 'f', status: 'added', added: 1, removed: 0, diff: '' }] });
    expect(await ipc.restore('t')).toEqual({ restored: ['f'] });
    expect(ipc.calls.restores).toEqual([{ turnId: 't' }]);

    ipc.failNext('restore', 'workspace_busy', 'busy');
    await expect(ipc.restore('t')).rejects.toMatchObject({ code: 'workspace_busy' });
    // Undone by the first restore: the host refuses it again; a fresh one goes through.
    await expect(ipc.restore('t')).rejects.toMatchObject({ code: 'already_undone' });
    ipc.setChanges('t', { files: [{ path: 'f', status: 'added', added: 1, removed: 0, diff: '' }] });
    expect(await ipc.restore('t')).toEqual({ restored: ['f'] });
  });

  it('keeps a history per thread, and forgets a removed workspace\'s', async () => {
    const ipc = createFakeWorkspaceIpc({ workspaces: [{ id: 'w1', path: '/a', name: 'a', project_id: '00000001-0000-4000-8001-000000000000', is_git: false }] });
    expect(await ipc.threadHistory('w1', '00000042-0000-4000-8001-000000000000')).toEqual([]);
    const turn = {
      turn_id: 't1', conversation_id: '00000042-0000-4000-8001-000000000000', conversation_uuid: null, prompt: 'hi', mentions: [], started_at: 1, finished_at: 2,
      events: [], changes: null, events_truncated: false, state: 'done' as const, live: false,
    };
    ipc.setHistory('w1', '00000042-0000-4000-8001-000000000000', [turn]);
    expect(await ipc.threadHistory('w1', '00000042-0000-4000-8001-000000000000')).toEqual([turn]);
    expect(await ipc.threadHistory('w1', '43')).toEqual([]);
    await ipc.remove('w1');
    expect(await ipc.threadHistory('w1', '00000042-0000-4000-8001-000000000000')).toEqual([]);
    ipc.setHistory('w1', '00000042-0000-4000-8001-000000000000', [turn]);
    expect(await ipc.deleteThreadHistory('w1', '00000042-0000-4000-8001-000000000000')).toBe(1);
    expect(await ipc.threadHistory('w1', '00000042-0000-4000-8001-000000000000')).toEqual([]);
  });

  it('drops a saved model choice and a project skill pick that hold an old number before it starts a turn', async () => {
    const invoke = vi.fn().mockResolvedValue({ turn_id: 't1' });
    const ipc = createWorkspaceIpc(invoke, noListen);
    const good = '00000003-0000-4000-8001-000000000000';
    const base = { workspace_id: 'w1', project_id: '00000007-0000-4000-8001-000000000000', conversation_id: 'c1', application_id: good, version_id: '00000009-0000-4000-8001-000000000000', prompt: 'hi', plan_mode: false, mentions: [] };
    await ipc.startTurn({
      ...base,
      skills: ['Style', { source: 'project', id: '12' }, { source: 'project', id: good.toUpperCase() }],
      agent_models: [
        { application_id: '5', name: 'old' },
        { application_id: good.toUpperCase(), name: 'kept' },
      ],
    });
    await ipc.startTurn({ ...base, skills: [], agent_models: [{ application_id: '5', name: 'old' }] });
    const [, first] = invoke.mock.calls[0] as [string, { skills: unknown[]; agent_models: unknown[] }];
    expect(first.skills).toEqual(['Style', { source: 'project', id: good }]);
    expect(first.agent_models).toEqual([{ application_id: good, name: 'kept' }]);
    const [, second] = invoke.mock.calls[1] as [string, Record<string, unknown>];
    expect(second).not.toHaveProperty('agent_models');
  });

  it('drops the all-zero GUID from a model choice and a project skill pick', async () => {
    const invoke = vi.fn().mockResolvedValue({ turn_id: 't1' });
    const ipc = createWorkspaceIpc(invoke, noListen);
    const nil = '00000000-0000-0000-0000-000000000000';
    await ipc.startTurn({
      workspace_id: 'w1',
      project_id: '00000007-0000-4000-8001-000000000000',
      conversation_id: 'c1',
      application_id: '00000003-0000-4000-8001-000000000000',
      version_id: '00000009-0000-4000-8001-000000000000',
      prompt: 'hi',
      plan_mode: false,
      mentions: [],
      skills: [{ source: 'project', id: nil }],
      agent_models: [{ application_id: nil, name: 'none' }],
    });
    const [, sent] = invoke.mock.calls[0] as [string, Record<string, unknown>];
    expect(sent.skills).toEqual([]);
    expect(sent).not.toHaveProperty('agent_models');
  });

  it('delivers emitted events to subscribers until they unsubscribe', async () => {
    const ipc = createFakeWorkspaceIpc();
    const seen: number[] = [];
    const off = await ipc.onEvent((event) => seen.push(event.seq));
    ipc.emit({ turn_id: 't', seq: 1, kind: 'text_delta', payload: { text: '' } });
    off();
    ipc.emit({ turn_id: 't', seq: 2, kind: 'text_delta', payload: { text: '' } });
    expect(seen).toEqual([1]);
    expect(ipc.subscriberCount()).toBe(0);
  });
});

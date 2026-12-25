/**
 * Each agent's model in a desktop thread (#3145): the host keeps a choice per agent session; a turn without an agent
 * (one agent, or a thread from before) is the lead's, else the single agent's; choosing the agent's own model clears
 * the badge; a send carries the choices made here (the host applies the kept ones); they go to a new worktree's thread.
 */
import { act, renderHook } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { TurnModel } from '@/shared/desktop/turnModel';

import { agentModelsOf, keptModels, turnModelRecords, useAgentModelStore } from './agentModels';
import type { ThreadAgent } from './useEnsureConversation';

const CODER: ThreadAgent = { participantId: '00000011-0000-4000-8001-000000000000', applicationId: '00000005-0000-4000-8001-000000000000', name: 'Coder', versionId: '00000009-0000-4000-8001-000000000000', cloud: false };
const REVIEWER: ThreadAgent = { participantId: '00000012-0000-4000-8001-000000000000', applicationId: '00000006-0000-4000-8001-000000000000', name: 'Reviewer', versionId: '00000010-0000-4000-8001-000000000000', cloud: false };
const chosen = (name: string, extra: Partial<TurnModel> = {}): TurnModel => ({ name, chosen: true, pinned: false, ...extra });
const own = (name: string): TurnModel => ({ name, chosen: false, pinned: false });

describe('keptModels', () => {
  it('keeps each agent’s latest choice, and an own model clears it', () => {
    const kept = keptModels(
      [
        { participantId: '00000011-0000-4000-8001-000000000000', model: chosen('gpt-5', { reasoning_effort: 'none' }) },
        { participantId: '00000012-0000-4000-8001-000000000000', model: chosen('mini') },
        { participantId: '00000012-0000-4000-8001-000000000000', model: own('agent-model') },
        { participantId: '00000099-0000-4000-8001-000000000000', model: chosen('stranger') },
        { participantId: '00000011-0000-4000-8001-000000000000' },
      ],
      [CODER, REVIEWER],
      '00000006-0000-4000-8001-000000000000',
    );
    expect([...kept]).toEqual([[CODER.applicationId, { name: 'gpt-5', reasoning_effort: 'off' }]]);
  });

  it('reads a turn without an agent (a thread-wide choice from before) as the lead’s, or the single agent’s', () => {
    expect([...keptModels([{ model: chosen('gpt-5') }], [CODER, REVIEWER], '00000006-0000-4000-8001-000000000000')]).toEqual([[REVIEWER.applicationId, { name: 'gpt-5' }]]);
    expect([...keptModels([{ model: chosen('gpt-5') }], [CODER], '00000005-0000-4000-8001-000000000000')]).toEqual([[CODER.applicationId, { name: 'gpt-5' }]]);
    expect([...keptModels([{ model: chosen('gpt-5') }], [], '')]).toEqual([]);
  });

  it('takes the recorded turns not shown live, then this visit’s, oldest first', () => {
    const view = (participantId: string, model: TurnModel) => ({ phase: null, items: [], approvals: [], agent: { name: '', participantId, executor: 'local' as const, position: 0, targets: 1 }, model });
    const records = turnModelRecords(
      { turnId: 't3', view: view('00000012-0000-4000-8001-000000000000', chosen('now')), earlier: [{ turnId: 't2', view: view('00000011-0000-4000-8001-000000000000', chosen('earlier')) }] },
      [{ turnId: 't1', participantId: '00000011-0000-4000-8001-000000000000', model: chosen('old') }, { turnId: 't2', participantId: '00000011-0000-4000-8001-000000000000', model: chosen('stale copy') }],
    );
    expect(records.map((record) => record.model?.name)).toEqual(['old', 'earlier', 'now']);
  });
});

describe('agentModelsOf', () => {
  it('shows a choice made here over the kept one, none for the agent’s own model, and sends only the choices made here', () => {
    const { result } = renderHook(() => useAgentModelStore());
    const kept = new Map([[REVIEWER.applicationId, { name: 'mini' }]]);
    act(() => agentModelsOf(result.current, kept).choose('00000005-0000-4000-8001-000000000000', { name: 'gpt-5', reasoning_effort: 'high' }, 'agent-model'));
    let models = agentModelsOf(result.current, kept);
    expect(models.overrideOf('00000005-0000-4000-8001-000000000000')).toEqual({ name: 'gpt-5', reasoning_effort: 'high' });
    expect(models.overrideOf('00000006-0000-4000-8001-000000000000')).toEqual({ name: 'mini' });
    // The kept one is the host's: it applies it (and re-checks it) without the UI sending it again.
    expect(models.entries()).toEqual([{ application_id: '00000005-0000-4000-8001-000000000000', name: 'gpt-5', reasoning_effort: 'high' }]);

    // Back to the agent's own model: no badge, and the host is told so (it then keeps no choice).
    act(() => models.choose('00000006-0000-4000-8001-000000000000', { name: 'agent-6-model' }, 'agent-6-model'));
    models = agentModelsOf(result.current, kept);
    expect(models.overrideOf('00000006-0000-4000-8001-000000000000')).toBeUndefined();
    expect(models.entries()).toContainEqual({ application_id: '00000006-0000-4000-8001-000000000000', name: 'agent-6-model' });

    // A start refused `model_unavailable` drops what was chosen here; the kept choices stay the host's.
    act(() => models.dropPending());
    models = agentModelsOf(result.current, kept);
    expect(models.overrideOf('00000005-0000-4000-8001-000000000000')).toBeUndefined();
    expect(models.overrideOf('00000006-0000-4000-8001-000000000000')).toEqual({ name: 'mini' });
    expect(models.entries()).toEqual([]);
  });

  it('hands the choices made here to a new worktree’s thread, which starts from them (#3144)', () => {
    const { result: folder } = renderHook(() => useAgentModelStore());
    act(() => agentModelsOf(folder.current, new Map()).choose('00000005-0000-4000-8001-000000000000', { name: 'gpt-5' }, 'agent-model'));
    const handed = agentModelsOf(folder.current, new Map()).handed();
    const { result: worktree } = renderHook(() => useAgentModelStore(handed));
    const models = agentModelsOf(worktree.current, new Map());
    expect(models.overrideOf('00000005-0000-4000-8001-000000000000')).toEqual({ name: 'gpt-5' });
    expect(models.entries()).toEqual([{ application_id: '00000005-0000-4000-8001-000000000000', name: 'gpt-5' }]);
  });

  it('says which agent’s model menu to open, once', () => {
    const { result } = renderHook(() => useAgentModelStore());
    act(() => agentModelsOf(result.current, new Map()).edit('00000005-0000-4000-8001-000000000000'));
    expect(agentModelsOf(result.current, new Map()).editing).toBe(CODER.applicationId);
    act(() => agentModelsOf(result.current, new Map()).edit(null));
    expect(agentModelsOf(result.current, new Map()).editing).toBeNull();
  });
});

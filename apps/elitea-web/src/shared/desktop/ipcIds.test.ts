import { describe, expect, it, vi } from 'vitest';

import { createHandoffIpc } from './handoffIpc';
import { threadSkillCommands } from './threadSkillsIpc';
import { createWorkspaceIpc, type ListenFn } from './workspaceIpc';

const noListen: ListenFn = () => Promise.resolve(() => undefined);

// The host reads these ids as whole numbers and refuses text, so an id held as text ('7') goes out as the number.
describe('the ids a host call carries', () => {
  it('starts and prewarms a turn with numbers, also for each agent model', async () => {
    const invoke = vi.fn().mockResolvedValue(null);
    const ipc = createWorkspaceIpc(invoke, noListen);
    await ipc.startTurn({
      workspace_id: 'w1', project_id: '7', conversation_id: 'c1', application_id: '3', version_id: '9', prompt: 'hi', plan_mode: false, mentions: [], skills: [],
      agent_models: [{ application_id: '3', name: 'm' }],
    });
    await ipc.prewarm({ project_id: '7', application_id: '3', version_id: '9' });
    await ipc.bindProject('w1', '7');
    expect(invoke.mock.calls[0]?.[1]).toMatchObject({ project_id: 7, application_id: 3, version_id: 9, agent_models: [{ application_id: 3, name: 'm' }] });
    expect(invoke.mock.calls[1]).toEqual(['agent_prewarm', { project_id: 7, application_id: 3, version_id: 9 }]);
    expect(invoke.mock.calls[2]).toEqual(['workspace_bind_project', { id: 'w1', project_id: 7 }]);
  });

  it('keeps a start without per-agent models free of that key', async () => {
    const invoke = vi.fn().mockResolvedValue(null);
    await createWorkspaceIpc(invoke, noListen).startTurn({ workspace_id: 'w1', project_id: 7, conversation_id: 'c1', application_id: 3, version_id: 9, prompt: 'hi', plan_mode: false, mentions: [], skills: [] });
    expect(Object.keys(invoke.mock.calls[0]?.[1] as object)).not.toContain('agent_models');
  });

  it('reads the handoff status and erases a cloud copy with a numeric project', async () => {
    const invoke = vi.fn().mockResolvedValue(null);
    const ipc = createHandoffIpc(invoke, noListen);
    await ipc.status('u1', '42');
    await ipc.erase('u1', '42');
    expect(invoke.mock.calls).toEqual([
      ['handoff_status', { conversation_uuid: 'u1', project_id: 42 }],
      ['handoff_erase', { conversation_uuid: 'u1', project_id: 42 }],
    ]);
  });

  it('pins and unpins a skill with numbers', async () => {
    const invoke = vi.fn().mockResolvedValue(true);
    const commands = threadSkillCommands(invoke as never);
    await commands.pinThreadSkill('w1', '5', { projectId: '7', skillId: '12' });
    await commands.unpinThreadSkill('w1', '5', '12');
    expect(invoke.mock.calls).toEqual([
      ['thread_skill_pin', { workspace_id: 'w1', conversation_id: '5', project_id: 7, skill_id: 12 }],
      ['thread_skill_unpin', { workspace_id: 'w1', conversation_id: '5', skill_id: 12 }],
    ]);
  });
});

import { describe, expect, it, vi } from 'vitest';

import { threadSkillCommands } from './threadSkillsIpc';

describe('threadSkillCommands', () => {
  it('lists the pins as camelCase and sends the host its snake_case arguments', async () => {
    const invoke = vi.fn((command: string): Promise<unknown> => (command === 'thread_skills_list' ? Promise.resolve([{ project_id: '00000007-0000-4000-8001-000000000000', skill_id: '00000012-0000-4000-8001-000000000000', available: false }]) : command === 'thread_skill_unpin' ? Promise.resolve(true) : Promise.resolve(null)));
    const commands = threadSkillCommands(invoke as never);
    expect(await commands.threadSkills('w1', '00000042-0000-4000-8001-000000000000')).toEqual([{ projectId: '00000007-0000-4000-8001-000000000000', skillId: '00000012-0000-4000-8001-000000000000', available: false }]);
    await commands.pinThreadSkill('w1', '00000042-0000-4000-8001-000000000000', { projectId: '00000007-0000-4000-8001-000000000000', skillId: '00000012-0000-4000-8001-000000000000' });
    expect(await commands.unpinThreadSkill('w1', '00000042-0000-4000-8001-000000000000', '00000012-0000-4000-8001-000000000000')).toBe(true);
    expect(invoke.mock.calls).toEqual([
      ['thread_skills_list', { workspace_id: 'w1', conversation_id: '00000042-0000-4000-8001-000000000000' }],
      ['thread_skill_pin', { workspace_id: 'w1', conversation_id: '00000042-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000', skill_id: '00000012-0000-4000-8001-000000000000' }],
      ['thread_skill_unpin', { workspace_id: 'w1', conversation_id: '00000042-0000-4000-8001-000000000000', skill_id: '00000012-0000-4000-8001-000000000000' }],
    ]);
  });
});

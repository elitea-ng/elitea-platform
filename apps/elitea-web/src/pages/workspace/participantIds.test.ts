import { describe, expect, it } from 'vitest';

import { agentParticipants, companionParticipant } from './useEnsureConversation';

// The conversation the server stores keeps its agents by number; ids held as text go out as numbers.
describe('the agent participants of a new conversation', () => {
  it('writes the agent, its project and its version as numbers', () => {
    const [, agent] = agentParticipants(3, { projectId: '42', applicationId: '5', applicationName: 'Coder', versionId: '9', agentType: 'openai' });
    expect(agent).toMatchObject({ entity_meta: { id: 5, project_id: 42 }, entity_settings: { version_id: 9 } });
  });

  it('writes a companion agent the same way', () => {
    const companion = companionParticipant('42', { applicationId: '6', applicationName: 'Doc', versionId: '2', agentType: '', cloud: false });
    expect(companion).toMatchObject({ entity_meta: { id: 6, project_id: 42 }, entity_settings: { version_id: 2 } });
  });
});

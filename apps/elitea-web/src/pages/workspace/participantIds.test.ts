import { describe, expect, it } from 'vitest';

import { agentParticipants, companionParticipant } from './useEnsureConversation';

const P = '00000042-0000-4000-8001-000000000000';
const A5 = '00000005-0000-4000-8001-000000000000';
const A6 = '00000006-0000-4000-8001-000000000000';
const V9 = '00000009-0000-4000-8001-000000000000';
const V2 = '00000002-0000-4000-8001-000000000000';

// The conversation the server stores keeps its agents by GUID; the ids go out as the text they are.
describe('the agent participants of a new conversation', () => {
  it('writes the agent, its project and its version as GUIDs', () => {
    const [, agent] = agentParticipants('00000003-0000-4000-8001-000000000000', { projectId: P, applicationId: A5, applicationName: 'Coder', versionId: V9, agentType: 'openai' });
    expect(agent).toMatchObject({ entity_meta: { id: A5, project_id: P }, entity_settings: { version_id: V9 } });
  });

  it('writes a companion agent the same way', () => {
    const companion = companionParticipant(P, { applicationId: A6, applicationName: 'Doc', versionId: V2, agentType: '', cloud: false });
    expect(companion).toMatchObject({ entity_meta: { id: A6, project_id: P }, entity_settings: { version_id: V2 } });
  });
});

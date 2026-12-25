import { describe, expect, it } from 'vitest';

import { applicationParticipant, editorTestIdentityKey } from './editorTestConversation';

describe('editorTestIdentityKey', () => {
  it('joins the GUIDs', () => {
    expect(editorTestIdentityKey(['00000006-0000-4000-8001-000000000000', '00000009-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000', '00000007-0000-4000-8001-000000000000'])).toBe('00000006-0000-4000-8001-000000000000:00000009-0000-4000-8001-000000000000:00000042-0000-4000-8001-000000000000:00000007-0000-4000-8001-000000000000');
  });

  it.each([[['6', '00000042-0000-4000-8001-000000000000']], [['00000006-0000-4000-8001-000000000000', undefined, '00000042-0000-4000-8001-000000000000']], [['00000006-0000-4000-8001-000000000000', '0', '00000042-0000-4000-8001-000000000000']], [['00000006-0000-4000-8001-000000000000', 'x', '00000042-0000-4000-8001-000000000000']], [['00000006-0000-4000-8001-000000000000', '-1', '00000042-0000-4000-8001-000000000000']]])(
    'is undefined for %j',
    (parts) => {
      expect(editorTestIdentityKey(parts)).toBeUndefined();
    },
  );
});

describe('applicationParticipant', () => {
  it('pins the version and carries the entity project', () => {
    expect(applicationParticipant({ applicationId: '00000042-0000-4000-8001-000000000000', projectId: '00000009-0000-4000-8001-000000000000', name: 'My Agent', versionId: '00000007-0000-4000-8001-000000000000', agentType: 'openai' })).toEqual({
      entity_name: 'application',
      entity_meta: { id: '00000042-0000-4000-8001-000000000000', name: 'My Agent', project_id: '00000009-0000-4000-8001-000000000000' },
      entity_settings: { version_id: '00000007-0000-4000-8001-000000000000', agent_type: 'openai', variables: [], icon_meta: {} },
    });
  });

  it('leaves the name off when there is none', () => {
    const row = applicationParticipant({ applicationId: '00000042-0000-4000-8001-000000000000', projectId: '00000009-0000-4000-8001-000000000000', versionId: '00000007-0000-4000-8001-000000000000', agentType: 'pipeline' });
    expect(row['entity_meta']).toEqual({ id: '00000042-0000-4000-8001-000000000000', project_id: '00000009-0000-4000-8001-000000000000' });
  });
});

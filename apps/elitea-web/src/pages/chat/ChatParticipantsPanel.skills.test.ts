import { describe, expect, it } from 'vitest';

import { activeConversationId, personNameOf } from './ChatParticipantsPanel';

/** The Skills section's two lookups on the active conversation (ADR-0050 amendment 1, A1.3). */
describe('the Skills section of the conversation panel', () => {
  it('addresses the conversation by its GUID, else not at all', () => {
    expect(activeConversationId({ id: '00000012-0000-4000-8001-000000000000' })).toBe('00000012-0000-4000-8001-000000000000');
    expect(activeConversationId({ id: '' })).toBeUndefined();
    expect(activeConversationId({})).toBeUndefined();
  });

  it('names the people of the conversation by user id, and no one else', () => {
    const names = personNameOf({
      participants: [
        { entity_name: 'user', entity_meta: { id: '00000009-0000-4000-8001-000000000000', name: 'Alex' } },
        { entity_name: 'user', entity_meta: { id: '00000004-0000-4000-8001-000000000000', name: 'Dana' } },
        // An agent is not a person: its id must not answer a user id.
        { entity_name: 'application', entity_meta: { id: '00000005-0000-4000-8001-000000000000', name: 'Release bot' } },
        { entity_name: 'user', entity_meta: { id: '00000006-0000-4000-8001-000000000000' } },
      ],
    });
    expect(names('00000009-0000-4000-8001-000000000000')).toBe('Alex');
    expect(names('00000004-0000-4000-8001-000000000000')).toBe('Dana');
    expect(names('00000005-0000-4000-8001-000000000000')).toBeUndefined();
    expect(names('00000006-0000-4000-8001-000000000000')).toBeUndefined();
    expect(names('00000099-0000-4000-8001-000000000000')).toBeUndefined();
    expect(personNameOf(undefined)('00000001-0000-4000-8001-000000000000')).toBeUndefined();
  });
});

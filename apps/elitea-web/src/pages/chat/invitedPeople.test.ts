import { describe, expect, it } from 'vitest';

import { withInvitedPeople } from './invitedPeople';

describe('withInvitedPeople', () => {
  it('names a person without a name by the e-mail address, not "User" (issue 4456)', () => {
    const conversation = { isNew: true, participants: [] } as unknown as Parameters<typeof withInvitedPeople>[0];
    const shown = withInvitedPeople(conversation, [{ id: '9', name: '', email: 'no-name@example.test' }]);
    expect(shown?.participants).toEqual([expect.objectContaining({ entity_name: 'user', meta: expect.objectContaining({ user_name: 'no-name@example.test' }) as unknown })]);
  });
});

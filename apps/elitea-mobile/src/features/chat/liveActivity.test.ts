import type { AvatarStates } from '@elitea/client-core/conversation';
import { AGENT_STATE } from '@elitea/client-core/stream';

import { gid } from '@/test/ids';
import { liveActivityLabel } from '@/features/chat/liveActivity';

const states = (tool: string) => ({ [gid(2)]: { state: AGENT_STATE.Working, at: 1_000, activity: { tool } } }) as unknown as AvatarStates;

describe('liveActivityLabel', () => {
  it('says what a web tool does in words, and names any other tool', () => {
    expect(liveActivityLabel(states('web_search'), gid(2), 1_000, () => undefined)).toBe('Searching the web');
    expect(liveActivityLabel(states('jira_get_issue'), gid(2), 1_000, () => undefined)).toBe('Running jira_get_issue');
  });
});

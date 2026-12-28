import { nameToReplace } from '@/features/chat/useAutoConversationName';
import { gid } from '@/test/ids';

const question = 'How do I rotate the TLS certificate of the LLM gateway without downtime?';
const exchange = [
  { role: 'user' as const, text: question, isStreaming: false },
  { role: 'assistant' as const, text: 'Run the rotation job, then restart the pods.', isStreaming: false },
];
const agent = { id: gid(3), entity_name: 'application', meta: { name: 'Ops helper' } };

describe('nameToReplace — long agent names (issue 1968)', () => {
  it('detects the 128-character name a new chat gets from a long agent name', () => {
    const long = { id: gid(4), entity_name: 'application', meta: { name: 'A'.repeat(150) } };
    expect(nameToReplace({ name: 'A'.repeat(128), participants: [long] } as never, exchange)).toBe('A'.repeat(128));
    expect(nameToReplace({ name: 'A'.repeat(150).slice(0, 200), participants: [long] } as never, exchange)).toBe('A'.repeat(150));
  });
});

describe('nameToReplace', () => {
  it('replaces the agent’s name, a cut of the first message or a default once the first answer is in', () => {
    expect(nameToReplace({ name: 'Ops helper', participants: [agent] } as never, exchange)).toBe('Ops helper');
    expect(nameToReplace({ name: question.slice(0, 50), participants: [] } as never, exchange)).toBe(question.slice(0, 50));
    expect(nameToReplace({ name: 'New Chat', participants: [] } as never, exchange)).toBe('New Chat');
  });

  it('keeps a renamed chat, a chat still answering and a longer chat', () => {
    expect(nameToReplace({ name: 'TLS notes', participants: [agent] } as never, exchange)).toBeNull();
    expect(nameToReplace({ name: 'Ops helper', participants: [agent] } as never, [exchange[0]!, { role: 'assistant', text: '', isStreaming: true }])).toBeNull();
    expect(nameToReplace({ name: 'Ops helper', participants: [agent] } as never, [...exchange, { role: 'user', text: 'and then?', isStreaming: false }, exchange[1]!])).toBeNull();
    expect(nameToReplace(undefined, exchange)).toBeNull();
  });
});

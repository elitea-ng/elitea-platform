import { CAP_ASK_ADMIN, blockedNoticeLines } from '@/features/chat/blockedNotice';
import { agentParticipant, agentsCanJoin, chatTarget, conversationWebUrl, deletedToolkitsNotice, groupText, participantName, participantUserId, toChatMessages } from '@/features/chat/messageModel';
import { gid } from '@/test/ids';

const participants = [
  { id: gid(1), entity_name: 'user', entity_meta: { id: gid(9) } },
  { id: gid(2), entity_name: 'application', entity_meta: { id: gid(5) }, meta: { name: 'Helper' } },
];

const text = (order: number, content: string) => ({
  id: gid(order + 100),
  item_type: 'text_message',
  order_index: order,
  item_details: { content },
});

describe('toChatMessages', () => {
  it('maps roles through participants and sorts oldest first', () => {
    const messages = toChatMessages({
      participants,
      message_groups: [
        { id: gid(11), uuid: 'b', author_participant_id: gid(2), is_streaming: false, created_at: '2026-10-04 12:00:01.5', message_items: [text(0, 'Hi!')] },
        { id: gid(10), uuid: 'a', author_participant_id: gid(1), is_streaming: false, created_at: '2026-10-04 12:00:00', message_items: [text(0, 'Hello')] },
      ],
    });
    expect(messages.map((m) => [m.key, m.role, m.author, m.text])).toEqual([
      ['a', 'user', null, 'Hello'],
      ['b', 'assistant', 'Helper', 'Hi!'],
    ]);
  });

  it('orders text items by order_index and skips unknown item types', () => {
    const { text: body, unsupported } = groupText({
      message_items: [
        text(2, 'third'),
        { id: gid(1), item_type: 'attachment_message', order_index: 1, item_details: { name: 'x.pdf' } },
        text(0, 'first'),
        { id: gid(2), item_type: 'brand_new_type', order_index: 3 },
      ],
    });
    expect(body).toBe('first\n\nthird');
    expect(unsupported).toBe(true);
  });

  it('falls back to the group content projection when there are no items', () => {
    expect(groupText({ content: 'projected', message_items: [] }).text).toBe('projected');
  });

  it('is defensive about malformed groups and flags streaming ones', () => {
    const messages = toChatMessages({
      participants,
      message_groups: [
        null as never,
        { nonsense: true } as never,
        { id: gid(12), uuid: 'c', author_participant_id: gid(99), is_streaming: true, created_at: 'garbage', message_items: 'nope' as never },
      ],
    });
    expect(messages).toHaveLength(1);
    expect(messages[0]).toMatchObject({ key: 'c', role: 'assistant', author: null, text: '', isStreaming: true, createdAt: null });
    expect(toChatMessages(undefined)).toEqual([]);
  });
});

describe('agentParticipant', () => {
  it('finds the single application participant', () => {
    expect(agentParticipant({ participants })).toEqual({ ok: true, participantId: gid(2), name: 'Helper' });
  });

  it('refuses none or several', () => {
    expect(agentParticipant({ participants: [participants[0]] })).toEqual({ ok: false, reason: 'none' });
    expect(
      agentParticipant({ participants: [...participants, { id: gid(3), entity_name: 'application' }] }),
    ).toEqual({ ok: false, reason: 'several' });
    expect(agentParticipant(undefined)).toEqual({ ok: false, reason: 'none' });
  });
});

// DEF-3 (mobile E2E): a conversation with no agent (a plain model chat)
// could not be messaged from mobile. It is addressed as a model turn.
describe('chatTarget', () => {
  const user = { id: gid(1), entity_name: 'user', entity_meta: { id: gid(7) } };
  const dummy = (llm: Record<string, unknown> | null) => ({
    id: gid(4),
    entity_name: 'dummy',
    entity_meta: {},
    entity_settings: llm === null ? {} : { llm_settings: llm },
    meta: { name: 'EliteA' },
  });

  it('addresses the single agent', () => {
    expect(chatTarget({ participants })).toMatchObject({ ok: true, kind: 'agent', participantId: gid(2), name: 'Helper' });
  });

  it("addresses a model conversation's model participant with its saved model", () => {
    expect(
      chatTarget({ participants: [user, dummy({ model_name: 'vllm/E2E-MOCK-MODEL', model_project_id: gid(90107), stream: true })] }),
    ).toEqual({
      ok: true,
      kind: 'model',
      participantId: gid(4),
      name: 'EliteA',
      model: { name: 'vllm/E2E-MOCK-MODEL', projectId: gid(90107) },
    });
    expect(chatTarget({ participants: [user, dummy({ model_name: 'gpt' })] })).toMatchObject({
      kind: 'model',
      model: { name: 'gpt', projectId: null },
    });
  });

  it('addresses no participant, with no saved model when the conversation has only its user', () => {
    for (const detail of [{ participants: [user] }, { participants: [] }, { participants: [user, dummy(null)] }]) {
      expect(chatTarget(detail)).toMatchObject({ ok: true, kind: 'model', model: null });
    }
    expect(chatTarget({ participants: [user] })).toMatchObject({ participantId: null });
    expect(chatTarget({ participants: [user, dummy(null)] })).toMatchObject({ participantId: gid(4) });
  });

  // A9: the target matrix.
  const agent = (id: number, name: string, kind = 'application') => ({
    id: gid(id),
    entity_name: kind,
    entity_meta: { id: gid(id * 10), project_id: gid(7) },
    entity_settings: { version_id: gid(id * 100) },
    meta: { name },
  });
  const toolkit = { id: gid(9), entity_name: 'toolkit', entity_meta: { id: gid(90), project_id: gid(7) }, meta: { name: 'github' } };

  it('several agents: the picked one, else the one that answered last, else the first', () => {
    const detail = { participants: [user, agent(2, 'Research'), agent(3, 'Writer'), agent(6, 'Flow', 'pipeline')] };
    expect(chatTarget(detail)).toMatchObject({ ok: true, kind: 'agent', participantId: gid(2) });
    expect(chatTarget(detail, { lastAnsweredBy: gid(3) })).toMatchObject({ participantId: gid(3), name: 'Writer' });
    expect(chatTarget(detail, { targetParticipantId: gid(6), lastAnsweredBy: gid(3) })).toMatchObject({
      participantId: gid(6),
      agent: { agentId: gid(60), agentProjectId: gid(7), versionId: gid(600) },
    });
    // A picked agent that was removed meanwhile falls back.
    expect(chatTarget(detail, { targetParticipantId: gid(99) })).toMatchObject({ participantId: gid(2) });
    const target = chatTarget(detail);
    expect(target.ok && target.kind === 'agent' && target.choices.map((c) => c.participantId)).toEqual([gid(2), gid(3), gid(6)]);
  });

  it('an agent participant named by an old number (a digit string or a number) is not an agent to address, and nothing is sent for it', () => {
    for (const old of ['2', 2]) {
      const helper = {
        id: gid(3),
        entity_name: 'application',
        entity_meta: { id: old, name: 'Elitea Helper', project_id: old },
        entity_settings: { version_id: old },
        meta: { name: 'Elitea Helper' },
      };
      const detail = { participants: [user, helper] } as unknown as Parameters<typeof chatTarget>[0];
      expect(chatTarget(detail)).toMatchObject({
        ok: true,
        kind: 'agent',
        agent: { name: 'Elitea Helper', agentId: null, agentProjectId: null, versionId: null },
      });
    }
  });

  it('toolkits next to an agent stay read-only, with the reason', () => {
    expect(chatTarget({ participants: [user, agent(2, 'Research'), toolkit] })).toEqual({ ok: false, reason: 'toolkit_agent' });
  });

  it('toolkits in a model chat are fine: the model gets them as tools', () => {
    expect(chatTarget({ participants: [user, toolkit, dummy({ model_name: 'gpt' })] })).toMatchObject({
      ok: true,
      kind: 'model',
      participantId: gid(4),
    });
    expect(chatTarget({ participants: [user, toolkit] })).toMatchObject({ ok: true, kind: 'model', participantId: null, model: null });
  });

  it('refuses several models and kinds it cannot address', () => {
    expect(chatTarget({ participants: [user, dummy({ model_name: 'a' }), { ...dummy({ model_name: 'b' }), id: gid(5) }] })).toEqual({
      ok: false,
      reason: 'several',
    });
    expect(chatTarget({ participants: [user, { id: gid(8), entity_name: 'llm', entity_meta: { model_name: 'x' } }] })).toEqual({
      ok: false,
      reason: 'none',
    });
    expect(chatTarget(undefined)).toEqual({ ok: false, reason: 'none' });
  });
});

describe('authorship in a shared conversation (A2)', () => {
  // The getConversation participant shape: a user's display name is
  // meta.user_name and entity_meta.id is the USER id (not the row id).
  const shared = [
    { id: gid(1), entity_name: 'user', entity_meta: { id: gid(9) }, meta: { user_name: 'Alice Smith' } },
    { id: gid(4), entity_name: 'user', entity_meta: { id: gid(42) }, meta: { user_name: 'Bob' } },
    { id: gid(2), entity_name: 'application', entity_meta: { id: gid(5), project_id: gid(7) }, meta: { name: 'Helper' } },
  ];
  const groups = [
    { id: gid(10), uuid: 'q-alice', author_participant_id: gid(1), created_at: '2026-10-04 12:00:00', message_items: [text(0, 'Hello')] },
    { id: gid(11), uuid: 'q-bob', author_participant_id: gid(4), created_at: '2026-10-04 12:00:01', message_items: [text(0, 'Hi Alice')] },
    { id: gid(12), uuid: 'r-1', author_participant_id: gid(2), created_at: '2026-10-04 12:00:02', message_items: [text(0, 'Hi both')] },
  ];

  it('draws only my messages as mine, and names the other person', () => {
    const messages = toChatMessages({ participants: shared, message_groups: groups }, { selfUserId: gid(9) });
    expect(messages.map((m) => [m.key, m.role, m.mine, m.author])).toEqual([
      ['q-alice', 'user', true, null],
      ['q-bob', 'user', false, 'Bob'],
      ['r-1', 'assistant', false, 'Helper'],
    ]);
  });

  it('is the same transcript seen by Bob', () => {
    const messages = toChatMessages({ participants: shared, message_groups: groups }, { selfUserId: gid(42) });
    expect(messages.filter((m) => m.role === 'user').map((m) => [m.mine, m.author])).toEqual([
      [false, 'Alice Smith'],
      [true, null],
    ]);
  });

  it('with "me" unknown (no "who am I" answer yet), every user message is drawn mine but named', () => {
    const messages = toChatMessages({ participants: shared, message_groups: groups }, { selfUserId: null });
    expect(messages.filter((m) => m.role === 'user').map((m) => [m.mine, m.author])).toEqual([
      [true, 'Alice Smith'],
      [true, 'Bob'],
    ]);
  });

  it('with one person in the conversation every user message is mine, unnamed', () => {
    const messages = toChatMessages({ participants: participants, message_groups: [groups[0]].map((g) => ({ ...g, author_participant_id: gid(1) })) });
    expect(messages[0]).toMatchObject({ mine: true, author: null });
  });

  it('reads a user participant name from meta.user_name and its user id from entity_meta.id', () => {
    expect(participantName(shared[0] as never)).toBe('Alice Smith');
    expect(participantUserId(shared[1] as never)).toBe(gid(42));
    expect(participantUserId(shared[2] as never)).toBeNull();
  });
});

describe('failed answers', () => {
  // As the 4.2.0 server stores a turn that failed: no text, the reason in the group's meta.
  const failed = {
    id: gid(38),
    uuid: 'f',
    author_participant_id: gid(2),
    content: '',
    is_streaming: false,
    created_at: '2026-10-05 17:31:52.933102',
    message_items: [],
    meta: {
      error: 'The run stopped because it reached a platform processing limit.',
      error_code: 'RESOURCE_EXHAUSTED',
      is_error: true,
    },
  };

  it('carry the stored reason, so the bubble is not blank after a reload', () => {
    const [message] = toChatMessages({ participants, message_groups: [failed] });
    expect(message).toMatchObject({ role: 'assistant', text: '', error: 'The run stopped because it reached a platform processing limit.' });
  });

  it('read the reason from `metadata` too (the messages route), and fall back to a generic one', () => {
    const [fromMetadata] = toChatMessages({
      participants,
      message_groups: [{ ...failed, meta: undefined, metadata: { is_error: true, error: 'Boom.' } }],
    });
    expect(fromMetadata.error).toBe('Boom.');
    const [bare] = toChatMessages({ participants, message_groups: [{ ...failed, meta: { is_error: true } }] });
    expect(bare.error).toBe('This answer failed.');
    const [fine] = toChatMessages({ participants, message_groups: [{ ...failed, meta: {}, message_items: [text(0, 'ok')] }] });
    expect(fine.error).toBeNull();
  });

  it('show a stored budget refusal (meta.error_code) as the plain budget message', () => {
    const [member] = toChatMessages({
      participants,
      message_groups: [{ ...failed, meta: { is_error: true, error_code: 'MEMBER_BUDGET_EXHAUSTED', error: 'Your budget in this project is exhausted.' } }],
    });
    expect(member.error).toMatch(/^Your budget in this project is used up/);
    const [project] = toChatMessages({
      participants,
      message_groups: [{ ...failed, meta: undefined, metadata: { is_error: true, error_code: 'PROJECT_BUDGET_EXHAUSTED' } }],
    });
    expect(project.error).toMatch(/^This project's shared budget is used up/);
  });

  it('show a stored CAP_REACHED answer as the cap stop notice with the cap name (ADR-0058 E6.6)', () => {
    const [capped] = toChatMessages({
      participants,
      message_groups: [{
        ...failed,
        task_id: 'run-cap-1',
        meta: { is_error: true, error_code: 'CAP_REACHED', cap: 'max_tool_calls', error: 'The run stopped because it reached the maximum number of tool calls an administrator set.' },
      }],
    });
    expect(capped.failure).toEqual({ code: 'CAP_REACHED', cap: 'max_tool_calls', notice: { kind: 'cap_reached', reported: false } });
    expect(capped.runId).toBe('run-cap-1');
    const lines = blockedNoticeLines(capped.failure!.notice!, capped.failure!.cap);
    expect(lines).toEqual(['The run stopped at its limit.', 'Limit: maximum number of tool calls', CAP_ASK_ADMIN]);
    // From `metadata` (the messages route) too, and without a cap name.
    const [unnamed] = toChatMessages({ participants, message_groups: [{ ...failed, meta: undefined, metadata: { is_error: true, error_code: 'CAP_REACHED' } }] });
    expect(unnamed.failure).toEqual({ code: 'CAP_REACHED', notice: { kind: 'cap_reached', reported: false } });
    expect(blockedNoticeLines(unnamed.failure!.notice!, unnamed.failure!.cap)).toEqual(['The run stopped at its limit.', CAP_ASK_ADMIN]);
  });

  it('keep the failure of a mapped code only, so only those answers read the notices route again', () => {
    const [denied] = toChatMessages({ participants, message_groups: [{ ...failed, task_id: 'run-2', meta: { is_error: true, error_code: 'MODEL_ACCESS_DENIED', error: 'x' } }] });
    expect(denied).toMatchObject({ failure: { code: 'MODEL_ACCESS_DENIED' }, runId: 'run-2' });
    expect(denied.failure?.notice).toBeUndefined();
    const [other] = toChatMessages({ participants, message_groups: [{ ...failed, task_id: 'run-3' }] });
    expect(other.failure).toBeUndefined();
    expect(other.runId).toBeUndefined();
  });
});

describe('a deleted toolkit (issue 4081)', () => {
  const user = { id: gid(1), entity_name: 'user', entity_meta: { id: gid(7) } };
  const agent = { id: gid(6), entity_name: 'application', entity_meta: { id: gid(9), project_id: gid(7) }, entity_settings: { version_id: gid(3) }, meta: { name: 'Helper' } };
  const deleted = { id: gid(5), entity_name: 'toolkit', entity_meta: { id: gid(31) }, entity_settings: {}, meta: { name: 'Jira', toolkit_deleted: true } };

  it('does not lock a chat with an agent, and is named', () => {
    const detail = { participants: [user, agent, deleted] };
    expect(chatTarget(detail)).toMatchObject({ ok: true, kind: 'agent', participantId: gid(6) });
    expect(agentsCanJoin(detail)).toBe(true);
    expect(deletedToolkitsNotice(detail)).toBe('Deleted from the project: Jira. Agents answer without the deleted toolkits.');
  });

  it('is not claimed for a toolkit that exists', () => {
    expect(deletedToolkitsNotice({ participants: [user, { ...deleted, meta: { name: 'Jira' } }] })).toBeNull();
  });
});

describe('conversationWebUrl (issue 4458)', () => {
  const uuid = '3f2a0000-0000-4000-8000-000000000001';
  it('names the project and the chat by its GUID', () => {
    expect(conversationWebUrl('https://elitea.example', gid(3), { id: gid(7), uuid })).toBe(`https://elitea.example/app/${gid(3)}/chat/${uuid}`);
  });

  it('falls back to the id, and gives nothing before the chat is read', () => {
    expect(conversationWebUrl('https://elitea.example', gid(3), { id: gid(7) })).toBe(`https://elitea.example/app/${gid(3)}/chat/${gid(7)}`);
    expect(conversationWebUrl('https://elitea.example', gid(3), undefined)).toBeNull();
  });
});

describe('agentsCanJoin', () => {
  const user = { id: gid(1), entity_name: 'user', entity_meta: { id: gid(7) } };
  const dummy = { id: gid(4), entity_name: 'dummy', entity_meta: {}, entity_settings: {}, meta: {} };
  const toolkit = { id: gid(5), entity_name: 'toolkit', entity_meta: { id: gid(31) }, entity_settings: {}, meta: { name: 'Jira' } };

  it('a model chat without toolkits can take an agent', () => {
    expect(agentsCanJoin({ participants: [user, dummy] })).toBe(true);
  });

  it('a model chat with a toolkit cannot: adding one would lock the conversation (toolkit next to agent)', () => {
    const detail = { participants: [user, dummy, toolkit] };
    expect(agentsCanJoin(detail)).toBe(false);
    // What adding the agent would have led to:
    const withAgent = { participants: [...detail.participants, { id: gid(6), entity_name: 'application', entity_meta: { id: gid(9), project_id: gid(7) }, entity_settings: { version_id: gid(3) }, meta: { name: 'Helper' } }] };
    expect(chatTarget(withAgent)).toEqual({ ok: false, reason: 'toolkit_agent' });
  });

  it('no conversation read yet: no', () => {
    expect(agentsCanJoin(undefined)).toBe(false);
  });
});

describe('contract 1.38 authors (ADR-0050)', () => {
  const participants = [
    { id: gid(1), entity_name: 'user', kind: 'human', meta: { user_name: 'Ann' } },
    { id: gid(2), entity_name: 'application', kind: 'agent', meta: { name: 'release-bot' }, persona: { display_name: 'Mira', role: 'Release manager' } },
    { id: gid(3), entity_name: 'application', kind: 'agent', meta: { name: 'CI Doctor' } },
  ];
  const answer = (over: Record<string, unknown>) => ({ id: gid(20), uuid: 'a', author_participant_id: gid(2), reply_to_id: gid(19), message_items: [], created_at: '2026-11-06T00:00:00Z', ...over });

  it('names an agent by its persona and reads its role and class', () => {
    const [message] = toChatMessages({ participants, message_groups: [answer({ author_kind: 'agent', cause: 'heartbeat' })] } as never);
    expect(message).toMatchObject({ author: 'Mira', authorRole: 'Release manager', messageClass: 'heartbeat' });
  });

  it('classes agent-to-agent talk from the addressees', () => {
    const [message] = toChatMessages({ participants, message_groups: [answer({ author_kind: 'agent', addressed_to: [gid(3)] })] } as never);
    expect(message.messageClass).toBe('agent_to_agent');
  });

  it('a row from before 1.38 keeps the agent name and the answer class', () => {
    const [message] = toChatMessages({ participants, message_groups: [answer({ author_participant_id: gid(3) })] } as never);
    expect(message).toMatchObject({ author: 'CI Doctor', authorRole: null, messageClass: 'agent_to_humans' });
  });
});

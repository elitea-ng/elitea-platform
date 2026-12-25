import { act, renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import receipt from '@/shared/lib/fixtures/node-recovery-required.json';
import { nodeRecoveryBinding } from '@/shared/lib/nodeRecovery';
import type { ChatMessage } from '@/features/chat-messages';
import { useChatBoxActions } from './useChatBoxActions';
import type { UseChatBoxActionsParams } from './useChatBoxActions';

type OnConversationCreated = NonNullable<UseChatBoxActionsParams['onConversationCreated']>;

function renderActions(
  sendQuestion: ReturnType<typeof vi.fn>,
  onConversationCreated: OnConversationCreated,
  mentionState: Record<string, unknown> = {},
  messages: readonly ChatMessage[] = [],
  takeAddressedTo?: UseChatBoxActionsParams['takeAddressedTo'],
) {
  return renderHook(() =>
    useChatBoxActions({
      takeAddressedTo,
      chatInputRef: { current: { reset: vi.fn(), setValue: vi.fn() } },
      data: {
        hasPendingHitlInterrupt: false,
        setChatHistory: vi.fn(),
        attachments: { state: { attachments: [], onClearAttachments: vi.fn() } },
      } as never,
      state: {
        isActiveParticipantBroken: false,
        isMentioningEveryone: false,
        selectedUsers: [],
        users: [],
        setIsMentioningEveryone: vi.fn(),
        setSelectedUsers: vi.fn(),
        slash: { resetSlash: vi.fn() },
        skill: { projectSkillIdsFor: () => [] },
        ...mentionState,
      } as never,
      handlers: { sendQuestion } as never,
      deleteAlert: {} as never,
      messages,
      isAgentsPage: false,
      readAloudStop: vi.fn(),
      onConversationCreated,
    }),
  );
}

describe('useChatBoxActions new-conversation promotion', () => {
  it('does not submit a new turn from a suspended response', () => {
    const response = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee';
    const paused: ChatMessage = { id: response, role: 'assistant', name: '', content: '', createdAt: '', isStreaming: true,
      executionGeneration: '1', nodeRecoveryRequired: nodeRecoveryBinding(response, '1', receipt) };
    const sendQuestion = vi.fn();
    const { result } = renderActions(sendQuestion, vi.fn(), {}, [paused]);
    act(() => result.current.handleSend('another test'));
    expect(sendQuestion).not.toHaveBeenCalled();
  });

  it('publishes the created conversation after the first turn starts', async () => {
    const createdConversation = { id: '503', uuid: 'conversation-uuid' };
    const sendQuestion = vi.fn().mockResolvedValue({ success: true, createdConversation });
    const onConversationCreated = vi.fn<OnConversationCreated>();
    const { result } = renderActions(sendQuestion, onConversationCreated);

    act(() => result.current.handleSend('first turn'));

    await waitFor(() => expect(onConversationCreated).toHaveBeenCalledWith(createdConversation));
  });

  it('publishes nothing when a failed turn created nothing', async () => {
    const sendQuestion = vi.fn().mockResolvedValue({ success: false });
    const onConversationCreated = vi.fn<OnConversationCreated>();
    const { result } = renderActions(sendQuestion, onConversationCreated);

    act(() => result.current.handleSend('failed turn'));

    await waitFor(() => expect(sendQuestion).toHaveBeenCalledTimes(1));
    expect(onConversationCreated).not.toHaveBeenCalled();
  });

  /**
   * The gate used to be `result.success && result.createdConversation`, which
   * is the wrong conjunction: the conversation is POSTed before any transport
   * is tried, so a refused turn still leaves a committed row. Dropping it there
   * left the route on `/chat` and the conversation rail's cached listing stale
   * — a conversation in the database and on no screen.
   */
  it('publishes the conversation a failed turn nevertheless created', async () => {
    const createdConversation = { id: '504', uuid: 'conversation-uuid-504' };
    const sendQuestion = vi.fn().mockResolvedValue({ success: false, createdConversation });
    const onConversationCreated = vi.fn<OnConversationCreated>();
    const { result } = renderActions(sendQuestion, onConversationCreated);

    act(() => result.current.handleSend('refused turn'));

    await waitFor(() => expect(onConversationCreated).toHaveBeenCalledWith(createdConversation));
  });
});

/**
 * issue 974: the read-out stops when the answer being read stops being the answer.
 *
 * `readAloudStop` was called from `handleClear` alone, so deleting the message
 * that was being read, regenerating it, or asking the next question all left
 * the old voice reading text the transcript had already replaced — over the
 * top of the new turn. The reference SPA stops TTS in all four places
 * (`onSendMessage`, `onRegenerateAnswer`, `useDeleteMessageAlert`'s
 * `onStopTTS`, and the clear handler); upstream bug
 * EliteaAI/elitea_issues#4995 is the delete half.
 */
describe('issue 974: read-aloud stops when the answer it is reading goes away', () => {
  function renderWithStop(readAloudStop: () => void, extras: {
    regenerateAnswer?: (messageId: string) => void;
    openDialog?: (messageId: string) => void;
  } = {}) {
    return renderHook(() =>
      useChatBoxActions({
        chatInputRef: { current: { reset: vi.fn(), setValue: vi.fn() } },
        data: {
          hasPendingHitlInterrupt: false,
          attachments: { state: { attachments: [], onClearAttachments: vi.fn() } },
        } as never,
        state: {
          isActiveParticipantBroken: false,
          isMentioningEveryone: false,
          selectedUsers: [],
          users: [],
          setIsMentioningEveryone: vi.fn(),
          setSelectedUsers: vi.fn(),
          slash: { resetSlash: vi.fn() },
          skill: { projectSkillIdsFor: () => [] },
        } as never,
        handlers: {
          sendQuestion: vi.fn().mockResolvedValue({ success: true }),
          regenerateAnswer: extras.regenerateAnswer ?? vi.fn(),
        } as never,
        deleteAlert: { openDialog: extras.openDialog ?? vi.fn() } as never,
        messages: [],
        isAgentsPage: false,
        readAloudStop,
        onConversationCreated: vi.fn(),
      }),
    );
  }

  it('stops the voice when the answer is regenerated', () => {
    const readAloudStop = vi.fn<() => void>();
    const regenerateAnswer = vi.fn<(messageId: string) => void>();
    const { result } = renderWithStop(readAloudStop, { regenerateAnswer });

    act(() => result.current.handleRegenerate('message-1'));

    expect(readAloudStop, 'the replaced answer must stop being read').toHaveBeenCalledTimes(1);
    expect(regenerateAnswer).toHaveBeenCalledWith('message-1');
  });

  it('stops the voice when the answer is being deleted', () => {
    const readAloudStop = vi.fn<() => void>();
    const openDialog = vi.fn<(messageId: string) => void>();
    const { result } = renderWithStop(readAloudStop, { openDialog });

    act(() => result.current.handleDeleteAnswer('message-2'));

    expect(readAloudStop).toHaveBeenCalledTimes(1);
    expect(openDialog, 'the confirmation still opens').toHaveBeenCalledWith('message-2');
  });

  it('stops the voice when the next question is sent', () => {
    const readAloudStop = vi.fn<() => void>();
    const { result } = renderWithStop(readAloudStop);

    act(() => result.current.handleSend('the next question'));

    expect(readAloudStop).toHaveBeenCalledTimes(1);
  });
});

/**
 * issue 980 / onetest ELITEA-0540: an UNCHANGED save is a retry, and a retry
 * must not ask the platform to rewrite the question.
 *
 * The regeneration contract refuses a non-empty `updated_items` outright
 * (`!emptyJSONArray(body.UpdatedItems)`, internal/api/v2/agentexecution/
 * route.go), so sending the same text back as an "edit" collects a 400 and the
 * retry the case describes never runs.
 */
describe('issue 980: an unchanged save retries rather than rewrites', () => {
  function renderWithMessages(regenerateAnswer: (id: string, items?: unknown) => void) {
    return renderHook(() =>
      useChatBoxActions({
        chatInputRef: { current: { reset: vi.fn(), setValue: vi.fn() } },
        data: {
          hasPendingHitlInterrupt: false,
          setChatHistory: vi.fn(),
          attachments: { state: { attachments: [], onClearAttachments: vi.fn() } },
        } as never,
        state: {
          isActiveParticipantBroken: false,
          isMentioningEveryone: false,
          selectedUsers: [],
          users: [],
          setIsMentioningEveryone: vi.fn(),
          setSelectedUsers: vi.fn(),
          slash: { resetSlash: vi.fn() },
          skill: { projectSkillIdsFor: () => [] },
        } as never,
        handlers: { regenerateAnswer, sendQuestion: vi.fn() } as never,
        deleteAlert: {} as never,
        messages: [
          { id: 'q1', role: 'user', content: 'the question' },
          { id: 'a1', role: 'assistant', content: 'the answer', questionId: 'q1' },
        ] as never,
        isAgentsPage: false,
        readAloudStop: vi.fn(),
        onConversationCreated: vi.fn(),
      }),
    );
  }

  it('sends NO updated items when the text is unchanged', () => {
    const regenerateAnswer = vi.fn<(id: string, items?: unknown) => void>();
    const { result } = renderWithMessages(regenerateAnswer);

    act(() =>
      result.current.handleSubmitEditedMessage('q1', [
        { content: 'the question', item_type: 'text_message' },
      ]),
    );

    expect(regenerateAnswer).toHaveBeenCalledTimes(1);
    expect(regenerateAnswer.mock.calls[0]?.[0]).toBe('a1');
    expect(
      regenerateAnswer.mock.calls[0]?.length,
      'a retry passes the answer id alone — anything else asks for a rewrite the contract refuses',
    ).toBe(1);
  });

  it('sends the updated items when the text really changed', () => {
    const regenerateAnswer = vi.fn<(id: string, items?: unknown) => void>();
    const { result } = renderWithMessages(regenerateAnswer);

    act(() =>
      result.current.handleSubmitEditedMessage('q1', [
        { content: 'a different question', item_type: 'text_message' },
      ]),
    );

    expect(regenerateAnswer).toHaveBeenCalledTimes(1);
    expect(regenerateAnswer.mock.calls[0]?.[1], 'a real edit must carry its new text').toEqual([
      { content: 'a different question', item_type: 'text_message' },
    ]);
  });
});

describe('issue 3931: an edited question without an answer keeps its mentions', () => {
  it('sends the new text to the agents that text names', () => {
    const sendQuestion = vi.fn().mockResolvedValue({ status: 'started' });
    const takeAddressedTo = vi.fn((text: string) => (text.includes('#Scribe') ? ['00000042-0000-4000-8001-000000000000'] : []));
    const question = { id: 'q1', role: 'user', content: 'the question' } as never;
    const { result } = renderActions(sendQuestion, vi.fn<OnConversationCreated>(), {}, [question], takeAddressedTo);

    act(() => result.current.handleSubmitEditedMessage('q1', [{ content: '#Scribe write a poem', item_type: 'text_message' }]));

    expect(sendQuestion).toHaveBeenCalledWith({ question: '#Scribe write a poem', addressedTo: ['00000042-0000-4000-8001-000000000000'] });
  });
});

/*
 * #984: A MENTION IS SENT AS THE USER'S ID, NOT THE PARTICIPANT'S.
 *
 * `ResolvedUserMention.id` is the chat PARTICIPANT row id — what the picker
 * and the highlighter are keyed by — and `entity_meta.id` is the user's. The
 * start route parses `user_ids` as `centry.notifications.user_id`, so sending
 * the participant id there notifies a different person or nobody at all.
 */
describe('useChatBoxActions @mention routing', () => {
  it('sends the mentioned participants USER ids', async () => {
    const sendQuestion = vi.fn().mockResolvedValue({ success: true });
    const { result } = renderActions(sendQuestion, vi.fn<OnConversationCreated>(), {
      selectedUsers: [
        { id: '901', name: 'Alice', userId: '11', participant: {} },
        { id: '902', name: 'Bob', userId: '12', participant: {} },
      ],
    });

    act(() => result.current.handleSend('@alice @bob hi'));

    await waitFor(() => expect(sendQuestion).toHaveBeenCalledTimes(1));
    expect(sendQuestion.mock.calls[0]?.[0]).toMatchObject({
      isSendingToUser: true,
      userIds: ['11', '12'],
    });
  });

  it('sends the project skills the text mentions as ids', async () => {
    const sendQuestion = vi.fn().mockResolvedValue({ success: true });
    const projectSkillIdsFor = vi.fn(() => ['9', '8']);
    const { result } = renderActions(sendQuestion, vi.fn<OnConversationCreated>(), { skill: { projectSkillIdsFor } });

    act(() => result.current.handleSend('use ~Triage and ~Build'));

    await waitFor(() => expect(sendQuestion).toHaveBeenCalledTimes(1));
    expect(projectSkillIdsFor).toHaveBeenCalledWith('use ~Triage and ~Build');
    expect(sendQuestion.mock.calls[0]?.[0]).toMatchObject({ projectSkillIds: ['9', '8'] });
  });

  it('waits for the project skills a ~Name needs before sending', async () => {
    const sendQuestion = vi.fn().mockResolvedValue({ success: true });
    const resolveProjectSkillIds = vi.fn(() => Promise.resolve(['9']));
    const { result } = renderActions(sendQuestion, vi.fn<OnConversationCreated>(), { skill: { projectSkillIdsFor: () => null, resolveProjectSkillIds } });

    act(() => result.current.handleSend('use ~Triage'));
    act(() => result.current.handleSend('use ~Triage'));

    await waitFor(() => expect(sendQuestion).toHaveBeenCalledTimes(1));
    expect(resolveProjectSkillIds).toHaveBeenCalledTimes(1);
    expect(sendQuestion.mock.calls[0]?.[0]).toMatchObject({ projectSkillIds: ['9'] });
  });

  it('sends without the project skills, and says so, when they cannot be read', async () => {
    const sendQuestion = vi.fn().mockResolvedValue({ success: true });
    const onSkillsUnavailable = vi.fn();
    const skill = { projectSkillIdsFor: () => null, resolveProjectSkillIds: () => Promise.reject(new Error('down')) };
    const { result } = renderHook(() =>
      useChatBoxActions({
        chatInputRef: { current: { reset: vi.fn(), setValue: vi.fn() } },
        data: { hasPendingHitlInterrupt: false, attachments: { state: { attachments: [], onClearAttachments: vi.fn() } } } as never,
        state: {
          isActiveParticipantBroken: false, isMentioningEveryone: false, selectedUsers: [], users: [],
          setIsMentioningEveryone: vi.fn(), setSelectedUsers: vi.fn(), slash: { resetSlash: vi.fn() }, skill,
        } as never,
        handlers: { sendQuestion } as never,
        deleteAlert: {} as never,
        messages: [],
        isAgentsPage: false,
        readAloudStop: vi.fn(),
        onSkillsUnavailable,
      }),
    );

    act(() => result.current.handleSend('use ~Triage'));

    await waitFor(() => expect(sendQuestion).toHaveBeenCalledTimes(1));
    expect(sendQuestion.mock.calls[0]?.[0]).toMatchObject({ projectSkillIds: [] });
    expect(onSkillsUnavailable).toHaveBeenCalledTimes(1);
  });

  it('drops a mention that carries no user id rather than sending a participant id', async () => {
    const sendQuestion = vi.fn().mockResolvedValue({ success: true });
    const { result } = renderActions(sendQuestion, vi.fn<OnConversationCreated>(), {
      selectedUsers: [{ id: '903', name: 'Ghost', participant: {} }],
    });

    act(() => result.current.handleSend('@ghost hi'));

    await waitFor(() => expect(sendQuestion).toHaveBeenCalledTimes(1));
    expect(sendQuestion.mock.calls[0]?.[0]).toMatchObject({ userIds: [] });
  });

  it('flags @everyone so the server resolves the project membership itself', async () => {
    const sendQuestion = vi.fn().mockResolvedValue({ success: true });
    const { result } = renderActions(sendQuestion, vi.fn<OnConversationCreated>(), {
      isMentioningEveryone: true,
      users: [
        { id: '901', name: 'Alice', userId: '11', participant: {} },
        { id: '@everyone', name: 'Everyone', participant: 'All users' },
      ],
    });

    act(() => result.current.handleSend('@everyone hi'));

    await waitFor(() => expect(sendQuestion).toHaveBeenCalledTimes(1));
    expect(sendQuestion.mock.calls[0]?.[0]).toMatchObject({
      isMentioningEveryone: true,
      userIds: ['11'],
    });
  });
});

/** #4090: a message refused for its skills was gone from the composer, attachments included. */
describe('issue 4090: a message refused for its skills goes back to the composer', () => {
  const file = new File(['x'], 'notes.txt');

  function renderComposer(sendQuestion: ReturnType<typeof vi.fn>, typedSince = '') {
    let text = '~Triage hello';
    const input = { reset: vi.fn(() => { text = typedSince; }), setValue: vi.fn((value: string) => { text = value; }), getInputContent: () => text };
    const onAttachFiles = vi.fn();
    const onConversationCreated = vi.fn(() => input.getInputContent());
    const view = renderHook(({ conversationUuid }: { conversationUuid: string }) =>
      useChatBoxActions({
        chatInputRef: { current: input },
        data: { hasPendingHitlInterrupt: false, setChatHistory: vi.fn(), attachments: { state: { attachments: [file], onClearAttachments: vi.fn(), onAttachFiles } } } as never,
        state: {
          isActiveParticipantBroken: false, isMentioningEveryone: false, selectedUsers: [], users: [],
          setIsMentioningEveryone: vi.fn(), setSelectedUsers: vi.fn(), slash: { resetSlash: vi.fn() }, skill: { projectSkillIdsFor: () => ['9'] },
        } as never,
        handlers: { sendQuestion } as never,
        deleteAlert: {} as never,
        messages: [],
        isAgentsPage: false,
        readAloudStop: vi.fn(),
        onConversationCreated,
        conversationUuid,
      }), { initialProps: { conversationUuid: 'conv-a' } });
    return { ...view, input, onAttachFiles, onConversationCreated };
  }
  const refused = { success: false, editMessage: true };

  it('restores the text and the attachments', async () => {
    const composer = renderComposer(vi.fn().mockResolvedValue(refused));
    act(() => composer.result.current.handleSend('~Triage hello'));
    await waitFor(() => expect(composer.input.setValue).toHaveBeenCalledWith('~Triage hello'));
    expect(composer.onAttachFiles).toHaveBeenCalledWith([file]);
  });

  it('restores the text before a chat this send created is announced, so its draft carries the text', async () => {
    const composer = renderComposer(vi.fn().mockResolvedValue({ ...refused, createdConversation: { id: '1' } }));
    act(() => composer.result.current.handleSend('~Triage hello'));
    await waitFor(() => expect(composer.onConversationCreated).toHaveReturnedWith('~Triage hello'));
  });

  it('leaves the composer alone after another failure, over newer text, and in another conversation', async () => {
    const other = renderComposer(vi.fn().mockResolvedValue({ success: false }));
    await act(async () => { other.result.current.handleSend('~Triage hello'); await Promise.resolve(); });
    expect(other.input.setValue).not.toHaveBeenCalled();

    const typing = renderComposer(vi.fn().mockResolvedValue(refused), 'the next one');
    await act(async () => { typing.result.current.handleSend('~Triage hello'); await Promise.resolve(); });
    expect(typing.input.setValue).not.toHaveBeenCalled();
    expect(typing.onAttachFiles).not.toHaveBeenCalled();

    let refuse: (value: unknown) => void = () => undefined;
    const moved = renderComposer(vi.fn(() => new Promise((resolve) => { refuse = resolve; })));
    act(() => moved.result.current.handleSend('~Triage hello'));
    moved.rerender({ conversationUuid: 'conv-b' });
    await act(async () => { refuse(refused); await Promise.resolve(); });
    expect(moved.input.setValue).not.toHaveBeenCalled();
  });
});

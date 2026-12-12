/**
 * Names a new chat from its first exchange (client contract 1.24,
 * `generateConversationName`). A chat is called after the start of its
 * first message when it is made (`New Chat` without one); once its first
 * answer is in, the server asks the project's default model for a short
 * title and renames the chat, but only while its name is still that
 * automatic one, so a person's rename is never overwritten. Asked at most
 * once per chat and page load; the rail reads the new name again.
 *
 * The chat page hands the conversation over with its messages as
 * `message_groups` (the adapted rows of the message list, `role`/`content`),
 * and a desktop thread as `chat_history`: both are read. Reading only
 * `chat_history` made the page's conversation look empty, so no chat was ever
 * renamed (issue 3471). The stored rows are read once, when the chat opens,
 * and nothing reads them again after the first answer, so the live transcript
 * counts too: the hook hands back a sink for ChatBox's history mirror
 * (`setChatHistory`) and keeps only the first question of a settled single
 * exchange. The rail lists `['folder', 'list']`, so that is read again too.
 */
import { useCallback, useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import { generateConversationName, getListConversationsQueryKey } from '@/shared/api/generated/chat/chat';
import { t } from '@/shared/i18n';
import { WELCOME_MESSAGE_ID } from '@/shared/lib/enums';

interface HistoryRow {
  readonly id?: unknown;
  readonly role?: unknown;
  readonly content?: unknown;
  readonly isStreaming?: unknown;
  readonly isLoading?: unknown;
}

interface ConversationLike {
  readonly id?: unknown;
  readonly name?: unknown;
  readonly chat_history?: readonly unknown[];
  readonly message_groups?: readonly unknown[];
}

const asked = new Set<string>();

/** The names a client gives a new conversation from its first message: the web's, the desktop's, the default. */
function automaticNames(question: string): string[] {
  return [question.slice(0, 50), question.trim().slice(0, 80), t('widgets.chatBox.defaultConversationName', 'New Chat')];
}

type HistorySink = Dispatch<SetStateAction<readonly unknown[]>>;

/** The question of a history that holds exactly one question, answered and settled; else `undefined`. */
function settledFirstQuestion(messages: readonly unknown[] | undefined): string | undefined {
  if (messages === undefined) return undefined;
  // The agent's client-side welcome row is not an answer.
  const rows = (messages as readonly HistoryRow[]).filter((row) => row.id !== WELCOME_MESSAGE_ID);
  const questions = rows.filter((row) => row.role === 'user');
  const answered = rows.some((row) => row.role !== 'user' && typeof row.content === 'string' && row.content.trim() !== '');
  const busy = rows.some((row) => row.isStreaming === true || row.isLoading === true);
  const question = questions[0]?.content;
  if (questions.length !== 1 || !answered || busy || typeof question !== 'string') return undefined;
  return question;
}

/**
 * The chat's name when it is still an automatic one and its first exchange is complete; else `undefined`.
 * `liveQuestion` is the live transcript's (`settledFirstQuestion` of ChatBox's history), used when the stored rows are not complete yet.
 */
export function nameToReplace(conversation: unknown, liveQuestion?: string): string | undefined {
  const { name, chat_history: history, message_groups: groups } = (conversation ?? {}) as ConversationLike;
  if (typeof name !== 'string') return undefined;
  const question = settledFirstQuestion(history ?? groups) ?? liveQuestion;
  if (question === undefined) return undefined;
  return automaticNames(question).includes(name) ? name : undefined;
}

/** Names the open chat once its first exchange settles; returns the sink for ChatBox's history mirror, which also feeds `forward`. */
export function useAutoConversationName(projectId: string | undefined, conversation: unknown, forward?: HistorySink): HistorySink {
  const queryClient = useQueryClient();
  const id = (conversation as ConversationLike | undefined)?.id;
  const conversationId = typeof id === 'string' || typeof id === 'number' ? String(id) : undefined;
  const openRef = useRef(conversationId);
  openRef.current = conversationId;
  // The live question belongs to the chat open when it was seen: a new chat's (no id yet) carries over to the row its send created, another chat's never does.
  const [live, setLive] = useState<{ readonly of: string | undefined; readonly question: string | undefined }>({ of: undefined, question: undefined });
  const last = useRef<readonly unknown[]>([]);
  const onHistory = useCallback<HistorySink>((next) => {
    const messages = typeof next === 'function' ? next(last.current) : next;
    last.current = messages;
    const question = settledFirstQuestion(messages);
    // Unchanged state when nothing changed: a streamed chunk re-renders nothing here.
    setLive((prev) => (prev.of === openRef.current && prev.question === question ? prev : { of: openRef.current, question }));
    forward?.(messages);
  }, [forward]);
  const liveQuestion = live.of === undefined || live.of === conversationId ? live.question : undefined;
  const expected = nameToReplace(conversation, liveQuestion);
  useEffect(() => {
    // Conversation ids are per project.
    const key = `${projectId ?? ''}:${conversationId ?? ''}`;
    if (projectId === undefined || conversationId === undefined || expected === undefined || asked.has(key)) return;
    asked.add(key);
    generateConversationName(projectId, conversationId, { expected_name: expected })
      .then(() => {
        void queryClient.invalidateQueries({ queryKey: getListConversationsQueryKey(projectId).slice(0, 1) });
        void queryClient.invalidateQueries({ queryKey: ['conversation', 'details', projectId] });
        void queryClient.invalidateQueries({ queryKey: ['folder', 'list'] });
      })
      .catch(() => undefined);
  }, [projectId, conversationId, expected, queryClient]);
  return onHistory;
}

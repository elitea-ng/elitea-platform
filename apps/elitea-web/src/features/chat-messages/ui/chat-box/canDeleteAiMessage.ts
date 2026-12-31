import type { ChatMessage } from '../../lib/convertMessagesToChatHistory';
import { isOwnMessage } from './messageAuthorship';

/** Baseline `ChatMessageWrapper.jsx`'s `canDeleteThisAIMessage` — whether `userId` authored the question this AI answer replies to. */
export function canDeleteAiMessage(
  chatHistory: readonly ChatMessage[],
  message: ChatMessage,
  userId: string | undefined,
): boolean {
  const question = chatHistory.find((item) => item.id === message.questionId);
  return isOwnMessage(userId, question?.userId);
}

import { WELCOME_MESSAGE_ID } from '@/shared/lib/enums';

import type { ChatMessage } from '../../lib/convertMessagesToChatHistory';
import type { ChatMessageListActions } from './ChatMessageList.types';

/** The two copy handlers of a message row (issue 4336): the markdown, and the plain text. */
export function copyHandlers(onCopyToClipboard: ChatMessageListActions['onCopyToClipboard'], message: ChatMessage): { readonly handleCopy: (() => void) | undefined; readonly handleCopyText: (() => void) | undefined } {
  return {
    handleCopy: onCopyToClipboard ? () => { onCopyToClipboard(message); } : undefined,
    handleCopyText: onCopyToClipboard ? () => { onCopyToClipboard(message, 'text'); } : undefined,
  };
}

/** "Fork from here": offered on a settled message only: not streaming, not loading, not waiting for an approval, and stored (not the welcome row). */
export function forkHandler(onFork: ChatMessageListActions['onForkFromMessage'], message: ChatMessage, messageId: string, streaming: boolean): (() => void) | undefined {
  const isSettled = !streaming && !message.isLoading && !message.isRegenerating && message.hitlInterrupt === undefined && (message.hitlInterrupts?.length ?? 0) === 0 && message.staticPause === undefined;
  return onFork && isSettled && message.id !== WELCOME_MESSAGE_ID ? () => { onFork(messageId); } : undefined;
}

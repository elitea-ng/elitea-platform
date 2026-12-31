/** The chat's short notices, out of the message flow: a copy (issue 4336), a refused participant pick, a refused model choice; and the toolkits that were deleted. */
import type { ReactNode } from 'react';

import type { Participant } from '@/entities/participant';
import { ErrorToast } from '@/shared/ui/ErrorToast';
import { NoticeToast } from '@/shared/ui/NoticeToast';

import { DeletedToolkitsNotice } from './DeletedToolkitsNotice';
import type { CopyNotice } from './hooks/useCopyNotice';
import { ChatStreamNotice, type ChatStreamNoticeProps } from './ChatStreamNotice';

interface ChatBoxNoticesProps {
  readonly participants?: readonly Participant[] | undefined;
  readonly copy: CopyNotice;
  readonly selectionError: { readonly message: string | undefined; readonly onDismiss: () => void };
  readonly model: { readonly error?: string | undefined; readonly clearError?: (() => void) | undefined };
  /** The stream's lost-connection state and its other reasons (#4861). */
  readonly stream?: ChatStreamNoticeProps | undefined;
}

export function ChatBoxNotices({ participants, copy, selectionError, model, stream }: ChatBoxNoticesProps): ReactNode {
  return (
    <>
      <DeletedToolkitsNotice participants={participants} />
      <NoticeToast message={copy.copied} onClose={copy.onDismiss} testId="chat-copied-toast" />
      <ErrorToast message={copy.error} onClose={copy.onDismiss} testId="chat-copy-error-toast" />
      <ErrorToast message={selectionError.message} onClose={selectionError.onDismiss} testId="chat-participant-selection-error" />
      {stream !== undefined && <ChatStreamNotice {...stream} />}
      <ErrorToast message={model.error} onClose={() => model.clearError?.()} testId="chat-public-agent-model-error" />
    </>
  );
}

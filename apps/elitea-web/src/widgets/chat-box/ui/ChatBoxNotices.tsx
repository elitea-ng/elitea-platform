/** The chat's short notices, out of the message flow: a copy (issue 4336), a refused participant pick, a refused model choice. */
import type { ReactNode } from 'react';

import { ErrorToast } from '@/shared/ui/ErrorToast';
import { NoticeToast } from '@/shared/ui/NoticeToast';

import type { CopyNotice } from './hooks/useCopyNotice';

interface ChatBoxNoticesProps {
  readonly copy: CopyNotice;
  readonly selectionError: { readonly message: string | undefined; readonly onDismiss: () => void };
  readonly model: { readonly error?: string | undefined; readonly clearError?: (() => void) | undefined };
}

export function ChatBoxNotices({ copy, selectionError, model }: ChatBoxNoticesProps): ReactNode {
  return (
    <>
      <NoticeToast message={copy.copied} onClose={copy.onDismiss} testId="chat-copied-toast" />
      <ErrorToast message={copy.error} onClose={copy.onDismiss} testId="chat-copy-error-toast" />
      <ErrorToast message={selectionError.message} onClose={selectionError.onDismiss} testId="chat-participant-selection-error" />
      <ErrorToast message={model.error} onClose={() => model.clearError?.()} testId="chat-public-agent-model-error" />
    </>
  );
}

import type { ReactNode } from 'react';

import { ErrorToast } from '@/shared/ui/ErrorToast';

/** Why a Chat from an Agents card did not start (issue 3133), with the failed request's support reference. */
export function AgentChatError({ message, onClose }: { readonly message: string | undefined; readonly onClose: () => void }): ReactNode {
  return (
    <ErrorToast
      message={message}
      onClose={onClose}
      autoHideDuration={8000}
      testId="agent-card-chat-error"
      variant="standard"
      horizontal="center"
    />
  );
}

/**
 * What the chat tells a person about its stream: the connection is lost and
 * is being retried (with a Retry button that reopens it now), or one reason
 * the run's rows do not carry (ADR-0076 S7a, #4861). Before this the
 * transport reported both to nobody, and a person watched a spinner.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Button from '@mui/material/Button';
import Snackbar from '@mui/material/Snackbar';

import { ErrorToast } from '@/shared/ui/ErrorToast';
import { t } from '@/shared/i18n';

import type { ChatStreamNotice as StreamNoticeState } from './hooks/useChatStreamNotice';

const ANCHOR = { vertical: 'top', horizontal: 'center' } as const;

export interface ChatStreamNoticeProps {
  readonly notice: StreamNoticeState;
  /** A stream is open or between a drop and its reopen: the lost state means nothing otherwise. */
  readonly streaming: boolean;
  readonly onRetry: () => void;
}

export function ChatStreamNotice({ notice, streaming, onRetry }: ChatStreamNoticeProps): ReactNode {
  return (
    <>
      <Snackbar open={notice.lost && streaming} anchorOrigin={ANCHOR} data-testid="chat-stream-lost-notice">
        <Alert
          severity="warning"
          variant="filled"
          action={
            <Button color="inherit" size="small" onClick={onRetry} data-testid="chat-stream-retry">
              {t('common.retry', 'Retry')}
            </Button>
          }
        >
          {t('chatMessages.stream.reconnecting', 'Connection interrupted. Reconnecting to the existing run.')}
        </Alert>
      </Snackbar>
      <ErrorToast message={notice.message} onClose={notice.dismiss} testId="chat-stream-error" />
    </>
  );
}

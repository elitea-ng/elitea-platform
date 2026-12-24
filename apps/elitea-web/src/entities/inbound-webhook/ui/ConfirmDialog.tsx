import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { BaseModal } from '@/shared/ui/BaseModal';

import { WebhookError } from './WebhookError';

export interface ConfirmDialogProps {
  readonly title: string;
  /** The question, in plain words: what happens and what it costs. */
  readonly body: string;
  readonly confirmText: string;
  /** The action cannot be undone, or cuts something at once: the button is red. */
  readonly alarm?: boolean;
  readonly busy: boolean;
  readonly error: unknown;
  readonly confirmDisabled?: boolean;
  readonly onConfirm: () => void;
  readonly onClose: () => void;
  readonly testId: string;
  /** Fields the question needs, such as the overlap or a signing token. */
  readonly children?: ReactNode;
}

/** One question with a confirm button; the error of a refused call stays inside it, so the dialog does not close on a failure. */
export function ConfirmDialog(props: ConfirmDialogProps): ReactNode {
  const { title, body, confirmText, alarm = false, busy, error, confirmDisabled = false, onConfirm, onClose, testId, children } = props;
  return (
    <BaseModal
      open
      variant="simple"
      title={title}
      onClose={onClose}
      onConfirm={onConfirm}
      actions={{ confirmText, alarm, confirming: busy, confirmDisabled }}
      data-testid={testId}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2, padding: 2 }}>
          <Typography variant="bodyMedium">{body}</Typography>
          {children}
          <WebhookError error={error} />
        </Box>
      }
    />
  );
}

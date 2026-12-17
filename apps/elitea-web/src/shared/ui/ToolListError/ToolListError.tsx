import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';

import { t } from '@/shared/i18n';

import { BaseBtn, BUTTON_VARIANTS } from '../BaseBtn';

/**
 * The state a tool picker shows when its tool list did not load (#440).
 *
 * WHY THIS COMPONENT EXISTS. Before #381 both tool-catalogue routes answered
 * a failed database read with `200 {"tools":[],"total":0}`, so every picker
 * drew one empty list for three different causes: the toolkit offers no
 * tools, the toolkit publishes its tools at run time, or the read failed.
 * The server tells the three causes apart now. The screen must do the same,
 * so a failed read replaces the picker with this error and a retry, and an
 * empty picker keeps its one meaning.
 *
 * A deployment can turn tool discovery off. That is not a failure a retry can
 * fix, so `discoveryDisabled` swaps the message for one that says so and drops
 * the retry button.
 *
 * `testId` is a prop, not a constant, because each picker already owns a
 * distinct test id (`tool-list-error`, `loop-tool-list-error`, ...) and one
 * screen can hold more than one picker.
 */
export interface ToolListErrorProps {
  /** Reads the tool list again. Connect it to the read's own `refetch`. */
  readonly onRetry: () => void;
  /** The `data-testid` of the alert. The default is the toolkit picker id. */
  readonly testId?: string;
  /** Replaces the default sentence. Use it when the failed read is not a tool list. */
  readonly message?: string;
  /** Tool discovery is turned off on this deployment (`useToolkitTools().isDiscoveryDisabled`). Names that, and offers no retry. */
  readonly discoveryDisabled?: boolean;
  /**
   * The read was refused for a stated reason (`useToolkitTools().failure`, issue 3954): its sentence
   * replaces the default one, and a failure that a read again cannot fix offers no retry.
   */
  readonly failure?: { readonly message: string; readonly retryable: boolean } | undefined;
}

export function ToolListError({ onRetry, testId = 'tool-list-error', message, discoveryDisabled = false, failure }: ToolListErrorProps): ReactNode {
  if (discoveryDisabled) {
    return (
      <Alert
        severity="info"
        // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role -- a standing notice, not a failure: `status`, not MUI Alert's default `alert`
        role="status"
        data-testid={testId}
      >
        {t('shared.ui.toolListError.discoveryDisabled', 'Tool discovery is turned off on this deployment. Ask an administrator to enable it.')}
      </Alert>
    );
  }
  return (
    <Alert
      severity="error"
      data-testid={testId}
      action={failure?.retryable === false ? undefined : (
        <BaseBtn
          variant={BUTTON_VARIANTS.tertiary}
          size="small"
          onClick={onRetry}
        >
          {t('shared.ui.toolListError.retry', 'Retry')}
        </BaseBtn>
      )}
    >
      {failure?.message ?? message ?? t('shared.ui.toolListError.message', 'The tool list did not load. Try again.')}
    </Alert>
  );
}

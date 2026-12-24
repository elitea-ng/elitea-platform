import type { ReactNode } from 'react';

import { ErrorToast } from '@/shared/ui/ErrorToast';
import { NoticeToast } from '@/shared/ui/NoticeToast';

export interface ResultToastValue {
  readonly severity: 'success' | 'error';
  readonly message: string;
}

interface ResultToastProps {
  /** The outcome to show; `undefined` hides the toast. */
  readonly toast: ResultToastValue | undefined;
  readonly onClose: () => void;
  readonly autoHideDuration?: number;
  /** Test ids of the toast, by outcome. */
  readonly testIds?: { readonly success?: string; readonly error?: string };
}

/**
 * The toast of an action that can work or fail. A failure shows in
 * `ErrorToast`, with the support reference of the failed request; a success
 * shows in `NoticeToast`. Only one of the two is open at a time.
 */
export function ResultToast({ toast, onClose, autoHideDuration, testIds }: ResultToastProps): ReactNode {
  const failed = toast?.severity === 'error';
  return (
    <>
      <NoticeToast
        message={toast !== undefined && !failed ? toast.message : undefined}
        onClose={onClose}
        {...(autoHideDuration === undefined ? {} : { autoHideDuration })}
        {...(testIds?.success === undefined ? {} : { testId: testIds.success })}
      />
      <ErrorToast
        message={failed ? toast.message : undefined}
        onClose={onClose}
        {...(autoHideDuration === undefined ? {} : { autoHideDuration })}
        {...(testIds?.error === undefined ? {} : { testId: testIds.error })}
      />
    </>
  );
}

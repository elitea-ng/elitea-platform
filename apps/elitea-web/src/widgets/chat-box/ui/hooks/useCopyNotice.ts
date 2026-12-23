/** Copies a message and says so (issue 4336): the text of the "Copied" notice, or of the error when the browser refused. */
import { useCallback, useMemo, useState } from 'react';

import { t } from '@/shared/i18n';

export interface CopyNotice {
  readonly copied: string | undefined;
  readonly error: string | undefined;
  readonly onDismiss: () => void;
}

export function useCopyNotice<M>(copy: (message: M, format?: 'markdown' | 'text') => Promise<boolean>): { readonly handleCopy: (message: M, format?: 'markdown' | 'text') => void; readonly copyNotice: CopyNotice } {
  const [state, setState] = useState<Pick<CopyNotice, 'copied' | 'error'>>({ copied: undefined, error: undefined });
  const handleCopy = useCallback(
    (message: M, format?: 'markdown' | 'text') => {
      void (format === undefined ? copy(message) : copy(message, format)).then((done) => setState(done
        ? { copied: t('widgets.chatBox.messageCopied', 'Copied'), error: undefined }
        : { copied: undefined, error: t('widgets.chatBox.messageCopyFailed', 'The message was not copied. Select its text and copy it.') }));
    },
    [copy],
  );
  const onDismiss = useCallback(() => setState({ copied: undefined, error: undefined }), []);
  const copyNotice = useMemo(() => ({ ...state, onDismiss }), [state, onDismiss]);
  return { handleCopy, copyNotice };
}

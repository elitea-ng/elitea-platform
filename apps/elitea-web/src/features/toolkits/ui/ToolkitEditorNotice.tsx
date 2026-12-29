/**
 * What the toolkit editor tells the person about a Save they pressed (#2016).
 *
 * Save used to answer a click with nothing at all in three cases: a form that
 * still had invalid fields (it only asked the form to validate, which paints
 * fields that may be scrolled away in a narrow editor such as the chat side
 * panel), a refusal the server did not key to a field (the page's banner does
 * not exist in the chat editor), and a toolkit without an id. Each is now said
 * in words, in a snackbar over the editor; a successful save is confirmed too.
 */
import { useCallback, useMemo, useState } from 'react';
import type { ReactNode } from 'react';


import { EliteaApiError } from '@/shared/api/generated/mutator';
import { serverErrorSentence } from '@/shared/api/serverErrorMessage';
import { ResultToast } from '@/shared/ui/ResultToast';
import { t } from '@/shared/i18n';

import type { SecretHostWarning } from '../lib/helpers/secretHostWarnings';

interface Notice {
  readonly severity: 'success' | 'error';
  readonly message: string;
}

export interface ToolkitEditorNotice {
  readonly saved: (warnings?: readonly SecretHostWarning[]) => void;
  readonly blocked: () => void;
  /** `keyed`: the refusal was painted on form fields already. */
  readonly failed: (error: unknown, keyed: boolean) => void;
  readonly view: ReactNode;
}

export function useToolkitEditorNotice(): ToolkitEditorNotice {
  const [notice, setNotice] = useState<Notice | undefined>(undefined);
  const dismiss = useCallback(() => setNotice(undefined), []);
  const saved = useCallback((warnings: readonly SecretHostWarning[] = []) => {
    const [first] = warnings;
    // A secret that does not allow a host the toolkit uses is a warning, not a block: the save went through.
    const message =
      first === undefined
        ? t('toolkits.editor.saved', 'Toolkit saved.')
        : warnings.length === 1
          ? t(
              'toolkits.editor.savedSecretHost',
              'Toolkit saved. The secret {{secret}} does not allow the host {{host}}. The toolkit cannot use the secret until you add the host to it.',
              { secret: first.secret, host: first.host },
            )
          : t(
              'toolkits.editor.savedSecretHosts',
              'Toolkit saved. {{count}} hosts are not allowed by their secrets, for example {{host}} by {{secret}}. The toolkit cannot use these secrets until you add the hosts to them.',
              { count: warnings.length, secret: first.secret, host: first.host },
            );
    setNotice({ severity: 'success', message });
  }, []);
  const blocked = useCallback(
    () => setNotice({ severity: 'error', message: t('toolkits.editor.blocked', 'The toolkit was not saved: some fields are not valid. Fix the highlighted fields and try again.') }),
    [],
  );
  const failed = useCallback((error: unknown, keyed: boolean) => {
    const explained = error instanceof EliteaApiError && error.failure.kind === 'http' ? serverErrorSentence(error.failure.body) : undefined;
    const fallback = keyed
      ? t('toolkits.editor.refusedFields', 'The toolkit was not saved: some settings were refused. Check the highlighted fields.')
      : t('toolkits.editor.saveFailed', 'The toolkit could not be saved. Try again.');
    setNotice({ severity: 'error', message: keyed ? fallback : (explained ?? fallback) });
  }, []);
  const view = useMemo(
    () => (
      <ResultToast toast={notice} onClose={dismiss} />
    ),
    [notice, dismiss],
  );
  return { saved, blocked, failed, view };
}

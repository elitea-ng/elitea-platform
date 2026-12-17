/**
 * What the toolkit / MCP detail page does around Delete (issue 3958): after a
 * delete it leaves the page, whose subject no longer exists, for the list,
 * and the list says the delete worked; a refused delete says why and stays.
 */
import { useCallback, useState } from 'react';

import { useQueryClient } from '@tanstack/react-query';
import { useNavigate } from '@tanstack/react-router';

import { serverErrorOf } from '@/shared/api/serverErrorMessage';
import type { ToolkitInstance } from '@/shared/api/generated/model';
import { getListToolkitInstancesQueryKey } from '@/shared/api/generated/toolkits/toolkits';
import { t } from '@/shared/i18n';
import { disarmUnsavedChangesNavBlocker } from '@/widgets/app-shell';

import { announceToolkitDeleted } from './toolkitDeletedNotice';

interface ToolkitDeleteFlow {
  readonly onDeleted: () => void;
  readonly onError: (error: unknown) => void;
  /** Why the delete was refused; `undefined` while there is nothing to say. */
  readonly error: string | undefined;
  readonly clearError: () => void;
}

export function useToolkitDeleteFlow(isMCP: boolean, projectId: string | undefined, detail: ToolkitInstance | undefined): ToolkitDeleteFlow {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [error, setError] = useState<string | undefined>(undefined);
  const name = detail?.name;

  const onDeleted = useCallback(() => {
    // The edits still in the form belong to a toolkit that no longer exists:
    // leaving must not ask about unsaved changes.
    disarmUnsavedChangesNavBlocker();
    // The list must not show the deleted row from its cache.
    void queryClient.invalidateQueries({ queryKey: getListToolkitInstancesQueryKey(projectId ?? '') }).catch(() => undefined);
    announceToolkitDeleted(name, isMCP);
    void navigate({ to: isMCP ? '/mcps/$tab' : '/toolkits/$tab', params: { tab: 'all' } });
  }, [queryClient, projectId, navigate, isMCP, name]);

  const onError = useCallback(
    (failure: unknown) => {
      setError(
        serverErrorOf(failure) ??
          (isMCP
            ? t('pages.toolkits.deleteFailedMcp', 'The MCP could not be deleted.')
            : t('pages.toolkits.deleteFailedToolkit', 'The toolkit could not be deleted.')),
      );
    },
    [isMCP],
  );
  const clearError = useCallback(() => setError(undefined), []);

  return { onDeleted, onError, error, clearError };
}

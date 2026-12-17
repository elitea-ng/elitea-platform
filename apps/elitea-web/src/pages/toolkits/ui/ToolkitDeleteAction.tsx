import type { ReactNode } from 'react';

import { DeleteToolkitButton } from '@/features/toolkits';
import type { ToolkitInstance } from '@/shared/api/generated/model';
import { ErrorToast } from '@/shared/ui/ErrorToast';

import { useToolkitDeleteFlow } from '../lib/useToolkitDeleteFlow';

interface ToolkitDeleteActionProps {
  readonly toolkitId: string;
  readonly detail: ToolkitInstance | undefined;
  readonly isMCP: boolean;
  readonly projectId: string | undefined;
  readonly disabled: boolean;
}

/**
 * The detail page's Delete (issue 3958): the shared button, and what happens
 * after it. A delete goes back to the list, which says it worked; a refused
 * delete stays on the page and says why.
 */
export function ToolkitDeleteAction({ toolkitId, detail, isMCP, projectId, disabled }: ToolkitDeleteActionProps): ReactNode {
  const flow = useToolkitDeleteFlow(isMCP, projectId, detail);
  return (
    <>
      <DeleteToolkitButton
        toolkitId={toolkitId}
        name={detail?.name}
        disabled={disabled}
        onDeleted={flow.onDeleted}
        onError={flow.onError}
      />
      <ErrorToast
        message={flow.error}
        onClose={flow.clearError}
        testId="toolkit-delete-error"
      />
    </>
  );
}

import type { ReactNode } from 'react';

import { DeleteToolkitButton } from '@/features/toolkits';
import type { ToolkitInstance } from '@/shared/api/generated/model';
import { ErrorToast } from '@/shared/ui/ErrorToast';

import { useSelectedProjectId } from '../lib/useSelectedProjectId';
import { useToolkitActionPermissions } from '../lib/useToolkitHeaderActions';
import { useToolkitDeleteFlow } from '../lib/useToolkitDeleteFlow';

interface ToolkitDeleteActionProps {
  readonly toolkitId: string;
  readonly detail: ToolkitInstance | undefined;
  readonly isMCP: boolean;
}

/**
 * The detail page's Delete (issue 3958): the shared button, gated on the
 * delete permissions (`useToolkitActionPermissions`), and what happens after
 * it. A delete goes back to the list, which says it worked; a refused delete
 * stays on the page and says why.
 */
export function ToolkitDeleteAction({ toolkitId, detail, isMCP }: ToolkitDeleteActionProps): ReactNode {
  const projectId = useSelectedProjectId();
  const { canDelete } = useToolkitActionPermissions(projectId);
  const flow = useToolkitDeleteFlow(isMCP, projectId, detail);
  return (
    <>
      <DeleteToolkitButton
        toolkitId={toolkitId}
        name={detail?.name}
        disabled={!canDelete}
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

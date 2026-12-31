import { type ReactNode, useCallback, useState } from 'react';

import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';

import { useToolkitDelete } from '../../api/toolkits';
import { useSelectedProjectId } from './useSelectedProjectId';

/** @public */
export interface DeleteToolkitParams {
  readonly toolkitId: string;
  readonly name: string | undefined;
  /** Fired after a successful delete — the caller decides where to navigate (baseline: `navigate(-1)` or the Toolkits/MCPs list, `DeleteToolkitButton.jsx:26-38`). */
  readonly onDeleted?: () => void;
  readonly onError?: (error: unknown) => void;
}

export interface DeleteToolkit {
  /** Opens the confirmation: the delete asks for the name of the toolkit to be typed. */
  readonly requestDelete: () => void;
  readonly isDeleting: boolean;
  /** The confirmation dialog, to render beside the menu that calls `requestDelete`. */
  readonly modal: ReactNode;
}

/**
 * The toolkit page's Delete, as an action a menu row calls, with the dialog that
 * asks for the toolkit's name. It was an icon button on the page; the page's
 * More actions menu holds it now (#4978).
 *
 * Ported from `apps/elitea-ui/src/pages/Toolkits/DeleteToolkitButton.jsx`
 * (structurally the mirror of `features/agents/ui/DeleteApplicationButton.tsx`):
 * no ambient Formik context (explicit `toolkitId` and `name`), `onError`
 * instead of a toast, no `useCheckPermission` port. The caller gates the row
 * on the delete permissions.
 */
export function useDeleteToolkit({ toolkitId, name, onDeleted, onError }: DeleteToolkitParams): DeleteToolkit {
  const projectId = useSelectedProjectId();
  const { deleteToolkit } = useToolkitDelete();
  const [open, setOpen] = useState(false);
  const [isDeleting, setIsDeleting] = useState(false);

  const requestDelete = useCallback(() => setOpen(true), []);
  const closeModal = useCallback(() => setOpen(false), []);

  const confirmDelete = useCallback(async () => {
    if (projectId === undefined) return;
    setIsDeleting(true);
    try {
      await deleteToolkit({ projectId, toolkitId });
      setOpen(false);
      onDeleted?.();
    } catch (error) {
      onError?.(error);
    } finally {
      setIsDeleting(false);
    }
  }, [projectId, toolkitId, deleteToolkit, onDeleted, onError]);

  const modal = (
    <DeleteEntityModal
      open={open}
      onClose={closeModal}
      onConfirm={() => {
        void confirmDelete();
      }}
      shouldRequestInputName
      confirming={isDeleting}
      {...(name !== undefined ? { name } : {})}
    />
  );
  return { requestDelete, isDeleting, modal };
}

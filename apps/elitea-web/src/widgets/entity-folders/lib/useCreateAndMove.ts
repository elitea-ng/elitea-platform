import { useCallback } from 'react';

import { useEntityFolderMutations, type EntityFolderKind } from '@/entities/entity-folder';
import { serverErrorOf } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import type { EntityId } from '@elitea/client-core/ids';

/**
 * "Create folder" in a card's Move to folder menu (issue 4046): makes the folder, then moves the item into it. Resolves with the
 * server's refusal of the create (the name dialog shows it and stays open), or undefined once the dialog may close. A refused
 * move, after the folder exists, is said apart: the item did not move, and the person must not think it did.
 */
export function useCreateAndMove(
  projectId: string | undefined,
  kind: EntityFolderKind,
  onMoved: (message: string) => void,
  onNotMoved: (message: string) => void,
): (entityName: string, entityId: EntityId, folderName: string) => Promise<string | undefined> {
  const { create, moveQuiet, refreshEntities } = useEntityFolderMutations(projectId, kind);
  const { mutateAsync: createFolder } = create;
  return useCallback(
    async (entityName, entityId, folderName) => {
      let folderId: string | undefined;
      try {
        folderId = await createFolder(folderName);
      } catch (error) {
        return serverErrorOf(error) ?? t('widgets.entityFolders.saveFailed', 'The folder could not be saved.');
      }
      try {
        if (folderId === undefined) throw new Error('the server named no folder');
        await moveQuiet(entityId, folderId);
        onMoved(
          t('widgets.entityFolders.createdMovedNotice', 'Folder "{{folder}}" has been created and "{{name}}" has been moved to it.', {
            folder: folderName,
            name: entityName,
          }),
        );
      } catch {
        onNotMoved(
          t(
            'widgets.entityFolders.createdNotMovedNotice',
            'Folder "{{folder}}" has been created, but "{{name}}" has not been moved to it. It is still where it was.',
            { folder: folderName, name: entityName },
          ),
        );
      }
      refreshEntities();
      return undefined;
    },
    [createFolder, moveQuiet, refreshEntities, onMoved, onNotMoved],
  );
}

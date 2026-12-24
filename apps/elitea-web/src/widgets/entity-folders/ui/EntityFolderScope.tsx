import { useMemo, useState, type ReactNode } from 'react';

import FolderOutlinedIcon from '@mui/icons-material/FolderOutlined';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Snackbar from '@mui/material/Snackbar';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import {
  folderOfEntity,
  useEntityFolderMutations,
  useEntityFolders,
  useEntityPins,
  type EntityFolder,
  type EntityFolderKind,
} from '@/entities/entity-folder';
import { serverErrorOf } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { EntityRowSlotProvider, type EntityListItem, type EntityRowSlot } from '@/shared/ui/EntityCardList';
import { NoticeToast } from '@/shared/ui/NoticeToast';

import { entityFolderAccess } from '../lib/access';
import { useCreateAndMove } from '../lib/useCreateAndMove';
import { useEntityFolderDnd } from '../lib/entityDnd';
import type { FolderReorder } from '../lib/useFolderReorder';

import { DragHandle } from './DragHandle';
import { MoveToFolderControl, type StepControl } from './MoveToFolderControl';
import { PinToggle } from './PinToggle';
import { type EntityId, parseObjectId } from '@elitea/client-core/ids';

export interface EntityFolderScopeProps {
  readonly projectId: string | undefined;
  readonly kind: EntityFolderKind;
  /** The caller's project permissions: moving an entity needs the list's update permission, and without it the table still shows the folder, read-only. */
  readonly permissions: ReadonlySet<string>;
  readonly children: ReactNode;
}

/**
 * Wrap a list page's own list (not its public tabs) and every card and every
 * table row below it gets the project's folders: a "Move to folder" control
 * in the card's corner, and a "Folder" column in the table. One scope serves
 * the five lists; the page only says which kind it is.
 */
export function EntityFolderScope({ projectId, kind, permissions, children }: EntityFolderScopeProps): ReactNode {
  // No project (the public project's own lists pass none) means no folders to move into.
  const rights = entityFolderAccess(kind, permissions);
  const canUpdate = rights.canUpdate && projectId !== undefined;
  const access = useMemo(() => ({ update: canUpdate, create: rights.canCreate && canUpdate, project: projectId !== undefined }), [canUpdate, rights.canCreate, projectId]);
  const folders = useEntityFolders(projectId, kind).data;
  const { move, pin } = useEntityFolderMutations(projectId, kind);
  const { mutate: moveEntity } = move;
  const { mutate: pinEntity } = pin;
  const pinnedIds = useEntityPins(projectId, kind).data;
  const reorder = useEntityFolderDnd()?.reorder;
  // A move from the card's folder menu says it worked, as the old app did (issue 3958).
  const [notice, setNotice] = useState<string | undefined>(undefined);
  // A new folder whose move then failed: the folder exists, the item did not move, and the person must not think it did.
  const [halfDone, setHalfDone] = useState<string | undefined>(undefined);
  const createAndMove = useCreateAndMove(projectId, kind, setNotice, setHalfDone);
  const slot = useMemo<EntityRowSlot>(() => {
    const known = folders ?? [];
    const pinned = new Set((pinnedIds ?? []).map(String));
    const control = (item: EntityListItem, current: EntityFolder | undefined): ReactNode => {
      const entityId = parseObjectId(item.id);
      if (entityId === null) return null;
      return (
        <Box sx={controlsSx}>
          <DragHandle entityId={entityId} entityName={item.name} />
          {access.project && (
            <PinToggle
              entityName={item.name}
              pinned={pinned.has(String(entityId))}
              onToggle={(next) => {
                pinEntity({ entityId, pinned: next });
              }}
            />
          )}
          {access.update && (
            <MoveToFolderControl
              entityName={item.name}
              folders={known}
              current={current}
              onMove={(folderId) => {
                moveEntity({ entityId, folderId }, { onSuccess: () => setNotice(movedNotice(item.name, folderId, known, current)) });
              }}
              onCreate={access.create ? (name) => createAndMove(item.name, entityId, name) : undefined}
              step={stepOf(reorder, entityId)}
            />
          )}
        </Box>
      );
    };
    return {
      columnLabel: t('widgets.entityFolders.column', 'Folder'),
      renderCardAction: (item) => control(item, folderOfEntity(known, item.id)),
      isPinned: (item) => pinned.has(String(item.id)),
      renderCell: (item) => {
        const current = folderOfEntity(known, item.id);
        return (
          <Box sx={cellSx}>
            {current !== undefined && (
              <Typography variant="bodyMedium" data-testid="entity-folder-cell-name" sx={nameSx}>
                <FolderOutlinedIcon sx={iconSx} />
                {current.name}
              </Typography>
            )}
            {control(item, current)}
          </Box>
        );
      },
    };
  }, [folders, pinnedIds, access, moveEntity, pinEntity, createAndMove, reorder]);
  return (
    <EntityRowSlotProvider value={slot}>
      {children}
      <Snackbar
        open={move.isError || pin.isError}
        autoHideDuration={6000}
        onClose={() => {
          move.reset();
          pin.reset();
        }}
      >
        <Alert
          severity="error"
          data-testid="entity-folder-move-error"
          onClose={() => {
            move.reset();
          pin.reset();
          }}
        >
          {serverErrorOf(move.error ?? pin.error) ?? t('widgets.entityFolders.moveFailed', 'The item could not be moved to that folder.')}
        </Alert>
      </Snackbar>
      <Snackbar
        open={halfDone !== undefined}
        autoHideDuration={10000}
        onClose={(_event, reason) => {
          if (reason !== 'clickaway') setHalfDone(undefined);
        }}
      >
        <Alert
          severity="warning"
          data-testid="entity-folder-half-done"
          onClose={() => {
            setHalfDone(undefined);
          }}
        >
          {halfDone}
        </Alert>
      </Snackbar>
      <NoticeToast
        message={notice}
        onClose={() => setNotice(undefined)}
        testId="entity-folder-notice"
      />
    </EntityRowSlotProvider>
  );
}

/** What a move from the folder menu says: where the item went, or which folder it left. */
function movedNotice(name: string, folderId: string | null, folders: readonly EntityFolder[], current: EntityFolder | undefined): string {
  if (folderId === null) {
    return t('widgets.entityFolders.removedNotice', '"{{name}}" has been removed from "{{folder}}".', { name, folder: current?.name ?? '' });
  }
  const target = folders.find((folder) => folder.id === folderId)?.name ?? '';
  return t('widgets.entityFolders.movedNotice', '"{{name}}" has been moved to "{{folder}}".', { name, folder: target });
}

/** Move up / Move down for a card of the open folder in its own order; undefined otherwise. */
function stepOf(reorder: FolderReorder | undefined, entityId: EntityId): StepControl | undefined {
  const index = reorder?.indexOf(entityId) ?? -1;
  if (reorder === undefined || index === -1) return undefined;
  return {
    canUp: index > 0,
    canDown: index < reorder.count - 1,
    onStep: (direction) => {
      reorder.step(entityId, direction);
    },
  };
}

const controlsSx: SxProps<Theme> = { display: 'flex', alignItems: 'center' };

const cellSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing(0.5),
  minWidth: 0,
});

const nameSx: SxProps<Theme> = {
  display: 'flex',
  alignItems: 'center',
  gap: '0.25rem',
  minWidth: 0,
  overflow: 'hidden',
  textOverflow: 'ellipsis',
  whiteSpace: 'nowrap',
};

const iconSx: SxProps<Theme> = { width: '1rem', height: '1rem', flexShrink: 0 };

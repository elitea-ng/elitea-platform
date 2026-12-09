/**
 * The two confirmation dialogs of the artifacts page, split out of
 * `Artifacts.tsx` to keep it under the 400-line budget.
 */
import { useState, type ReactNode } from 'react';

import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import type { SxProps, Theme } from '@mui/material/styles';

import type { ArtifactListItem } from '@/features/artifacts';
import { i18n, t } from '@/shared/i18n';

/** How many names a multi-item delete lists before "and N more". */
const NAMED_ITEMS = 3;

interface DeleteCopy {
  readonly title: string;
  readonly description: string;
}

function singleDeleteCopy(item: ArtifactListItem): DeleteCopy {
  if (item.kind === 'folder') {
    return {
      title: t('artifacts.page.deleteFolderTitle', 'Delete folder {{name}}?', { name: item.name }),
      description: t(
        'artifacts.page.deleteFolderDescription',
        'This will permanently remove the folder {{name}} and all files in it. This action cannot be undone.',
        { name: item.name },
      ),
    };
  }
  return {
    title: t('artifacts.page.deleteFileTitle', 'Delete {{name}}?', { name: item.name }),
    description: t(
      'artifacts.page.deleteFileDescription',
      'This will permanently remove {{name}}. This action cannot be undone.',
      { name: item.name },
    ),
  };
}

/** The names joined the current language's way ("a, b and c"), falling back to commas. */
function joinNames(names: readonly string[], type: 'conjunction' | 'unit'): string {
  try {
    return new Intl.ListFormat(i18n.language, { type, style: 'short' }).format(names);
  } catch {
    return names.join(', ');
  }
}

function namedList(items: readonly ArtifactListItem[]): string {
  const names = items.map((item) => item.name);
  const rest = names.length - NAMED_ITEMS;
  if (rest <= 0) return joinNames(names, 'conjunction');
  return t('artifacts.page.deleteManyMore', '{{names}} and {{rest}} more', {
    names: joinNames(names.slice(0, NAMED_ITEMS), 'unit'),
    rest,
  });
}

/**
 * The dialog's copy (issue 3384): one item is named (a folder as a folder,
 * with its files), several give the count and the first few names, as the
 * baseline's row delete and this app's editor delete name the file.
 */
function deleteArtifactsCopy(items: readonly ArtifactListItem[]): DeleteCopy {
  const [first] = items;
  if (first === undefined) {
    return {
      title: t('artifacts.page.deleteTitle', 'Delete selected artifacts?'),
      description: t('artifacts.page.deleteDescription', 'This action cannot be undone.'),
    };
  }
  if (items.length === 1) return singleDeleteCopy(first);
  const description = items.some((item) => item.kind === 'folder')
    ? t(
        'artifacts.page.deleteManyIncludingFoldersDescription',
        'This will permanently remove {{names}}. Folders are removed with all files in them. This action cannot be undone.',
        { names: namedList(items) },
      )
    : t(
        'artifacts.page.deleteManyDescription',
        'This will permanently remove {{names}}. This action cannot be undone.',
        { names: namedList(items) },
      );
  return {
    title: t('artifacts.page.deleteManyTitle', 'Delete {{total}} items?', { total: items.length }),
    description,
  };
}

function itemsSignature(items: readonly ArtifactListItem[]): string {
  return items.map((item) => item.key).join('\n');
}

export function DeleteArtifactsDialog(props: {
  readonly items: readonly ArtifactListItem[];
  readonly pending: boolean;
  readonly onClose: () => void;
  readonly onConfirm: () => void;
}): ReactNode {
  // The page clears its targets to close the dialog; the closing dialog keeps
  // the names it showed instead of flashing the generic copy while it fades.
  // Compared by keys, not identity, so a caller that builds a new array on
  // every render does not set state on every render.
  const [shown, setShown] = useState(props.items);
  if (props.items.length > 0 && itemsSignature(props.items) !== itemsSignature(shown)) setShown(props.items);
  const copy = deleteArtifactsCopy(shown);
  return (
    <Dialog open={props.items.length > 0} onClose={props.onClose}>
      <DialogTitle sx={wrapNamesSx}>{copy.title}</DialogTitle>
      <DialogContent sx={wrapNamesSx}>{copy.description}</DialogContent>
      <DialogActions>
        <Button onClick={props.onClose}>{t('common.cancel', 'Cancel')}</Button>
        <Button color="error" variant="contained" disabled={props.pending} onClick={props.onConfirm}>
          {t('common.delete', 'Delete')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

export function DiscardChangesDialog(props: {
  readonly open: boolean;
  readonly onKeepEditing: () => void;
  readonly onDiscard: () => void;
}): ReactNode {
  return (
    <Dialog open={props.open} onClose={props.onKeepEditing}>
      <DialogTitle>{t('artifacts.page.unsavedTitle', 'Discard unsaved changes?')}</DialogTitle>
      <DialogContent>{t('artifacts.page.unsavedDescription', 'Your current file edits will be lost.')}</DialogContent>
      <DialogActions>
        <Button onClick={props.onKeepEditing}>{t('artifacts.preview.keepEditing', 'Keep editing')}</Button>
        <Button color="warning" onClick={props.onDiscard}>
          {t('common.discard', 'Discard')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

// A name can be a long unbroken token: it wraps instead of running past the paper.
const wrapNamesSx: SxProps<Theme> = { overflowWrap: 'anywhere' };

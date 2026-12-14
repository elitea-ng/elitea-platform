import type { ReactNode } from 'react';
import { useCallback, useState } from 'react';

import Box from '@mui/material/Box';
import MuiButton from '@mui/material/Button';
import Tooltip from '@mui/material/Tooltip';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

/**
 * The "Reindex" button and its "Reindex confirmation", split out of
 * `IndexActionsParts.tsx` (400-line budget) so "Save & Reindex" can ask the
 * very same confirmation (issue 3689).
 */

interface ReindexButtonProps {
  readonly indexName: string;
  readonly disabled: boolean;
  /** Why a reindex cannot start now (the view, or issue 3474's Index data gate); `null` when it can. */
  readonly reindexDisabledReason: string | null;
  readonly onIndexData: () => void;
}

interface ReindexConfirmModalProps {
  readonly open: boolean;
  readonly indexName: string;
  readonly confirmText: string;
  readonly onClose: () => void;
  readonly onConfirm: () => void;
}

/** The one "Reindex confirmation" both "Reindex" and "Save & Reindex" (issue 3689) ask before a run replaces the index data. */
export function ReindexConfirmModal(props: ReindexConfirmModalProps): ReactNode {
  const { open, indexName, confirmText, onClose, onConfirm } = props;
  return (
    <BaseModal
      variant="simple"
      open={open}
      onClose={onClose}
      onConfirm={onConfirm}
      title={t('features.toolkits.indexActions.reindexConfirmTitle', 'Reindex confirmation')}
      content={t(
        'features.toolkits.indexActions.reindexConfirmContent',
        "Are you sure to reindex the {{indexName}} index? This will replace all current index data and can't be undone once started.",
        { indexName },
      )}
      actions={{ confirmText }}
    />
  );
}

/**
 * elitea_issues: #5984 — reindexing must be confirmed before it starts:
 * "Reindex confirmation / Are you sure to reindex the [index name] index?
 * This will replace all current index data and can't be undone once
 * started." Previously `onClick` called `onIndexData` directly with no
 * confirmation step. `shared/ui`'s `DiscardButton` covers the identical
 * confirm-then-fire shape but hardcodes `confirmText: 'Discard'` and
 * `alarm: true` (a destructive-action look wrong for a constructive
 * "Reindex"), so this composes `BaseModal` directly instead of widening
 * that shared component's API for one caller.
 */
export function ReindexButton(props: ReindexButtonProps): ReactNode {
  const { indexName, disabled, reindexDisabledReason, onIndexData } = props;
  const [confirmOpen, setConfirmOpen] = useState(false);

  const onOpenConfirm = useCallback(() => setConfirmOpen(true), []);
  const onCloseConfirm = useCallback(() => setConfirmOpen(false), []);
  const onConfirmReindex = useCallback(() => {
    onCloseConfirm();
    onIndexData();
  }, [onCloseConfirm, onIndexData]);

  return (
    <>
      <Tooltip title={reindexDisabledReason ?? ''}>
        <Box component="span">
          <MuiButton
            variant="elitea"
            color="secondary"
            onClick={onOpenConfirm}
            disabled={disabled || reindexDisabledReason !== null}
            sx={{ minWidth: '4.875rem' }}
          >
            {t('features.toolkits.indexActions.reindex', 'Reindex')}
          </MuiButton>
        </Box>
      </Tooltip>
      <ReindexConfirmModal
        open={confirmOpen}
        indexName={indexName}
        confirmText={t('features.toolkits.indexActions.reindex', 'Reindex')}
        onClose={onCloseConfirm}
        onConfirm={onConfirmReindex}
      />
    </>
  );
}

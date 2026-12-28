/**
 * The global-vault table for the admin Secrets page (unit A14).
 *
 * Reference: `frontends/admin_ui/frontend/src/pages/SecretsPage/SecretsTable.jsx`
 * (read-only). A rewrite, not a copy: the console's shared `DataTable`
 * (issue 4789), as `AdminUsersTable` and `AdminProjectsTable`.
 *
 * ## The value cell is REUSED, not rewritten
 *
 * `features/settings/ui/secrets/SecretValueCell` already implements exactly this
 * cell for the PROJECT vault: masked by default, a reveal toggle gated on a
 * permission, and a copy button whose plaintext the caller fetches fresh rather
 * than reading off the rendered DOM. That last property is the one worth
 * inheriting — copying `displayText` would copy the mask whenever the value is
 * hidden — so the component is imported rather than reimplemented. The data
 * behind it differs (a different vault, a different endpoint); the cell does not.
 *
 * ## Revealed values live here and nowhere else
 *
 * The plaintext a reveal returns is held in this component's state, keyed by
 * name, and dropped whenever the row set changes. It is never written to the
 * query cache (see `./api/adminSecretsApi`), never persisted, and never included
 * in a row object that something else might serialise.
 */
import { memo, useCallback, useEffect, useMemo, useState } from 'react';

import Typography from '@mui/material/Typography';

import { secretsFeature } from '@/features/settings';
import { monoFontFamily } from '@/shared/brand/typeScale';
import { t } from '@/shared/i18n';
import {
  DataTable,
  RowActions,
  type DataTableError,
  type GridTableColumn,
  type RowAction,
} from '@/shared/ui/grid-table';

import type { AdminSecret } from './api/adminSecretsApi';
import { viewOnlyReason } from './adminWriteAccess';

const { SecretValueCell } = secretsFeature;

/** What a masked value renders as before the operator reveals it. */
const MASK = '••••••••';

export interface AdminSecretsTableProps {
  readonly secrets: readonly AdminSecret[];
  readonly isLoading: boolean;
  /**
   * Fetches one plaintext value. `null` means the server does not hold that
   * name; a rejection means it refused, and the row simply stays masked.
   */
  readonly onReveal: (name: string) => Promise<string | null>;
  /** Absent ⇒ the reveal/copy affordances are not rendered at all. */
  readonly canReveal: boolean;
  /** Absent ⇒ the control is not rendered: the Internal tab, read-only for everyone. */
  readonly onEdit: ((name: string) => void) | undefined;
  readonly onDelete: ((name: string) => void) | undefined;
  /** Shown but disabled: view-only mode, or an action the roles lack (R3.4b). */
  readonly editDisabled?: boolean;
  readonly deleteDisabled?: boolean;
  /** The list failed to load: the message and the way to ask again. */
  readonly error?: DataTableError | undefined;
}

interface AdminSecretGridRow {
  readonly id: string;
  readonly name: string;
}

const secretKey = (row: AdminSecretGridRow): string => row.id;

export const AdminSecretsTable = memo(function AdminSecretsTable({
  secrets,
  isLoading,
  onReveal,
  canReveal,
  onEdit,
  onDelete,
  editDisabled = false,
  deleteDisabled = false,
  error,
}: AdminSecretsTableProps) {
  // name → plaintext. Presence in this map is what "revealed" means.
  const [revealed, setRevealed] = useState<Record<string, string>>({});

  // Drop every revealed value when the row set changes — after a create, an
  // edit or a delete, a value held here is stale and may belong to a name that
  // no longer exists.
  // Comma-joined: secret names match `[A-Za-z0-9_]+`, so no name can contain
  // the separator and two different row sets cannot produce the same key.
  const rowKey = secrets.map((secret) => secret.name).join(',');
  useEffect(() => {
    setRevealed({});
  }, [rowKey]);

  const handleToggle = useCallback(
    (name: string) => {
      if (name in revealed) {
        setRevealed((current) => {
          const next = { ...current };
          delete next[name];
          return next;
        });
        return;
      }
      void onReveal(name)
        .then((value) => {
          if (value !== null) setRevealed((current) => ({ ...current, [name]: value }));
        })
        .catch(() => {
          // A refused reveal leaves the row masked. The page renders the
          // server's reason; a thrown error here would take the table down.
        });
    },
    [onReveal, revealed],
  );

  const handleCopy = useCallback(
    async (name: string): Promise<void> => {
      // Always fetched fresh, never read off `revealed`: the reference does the
      // same, and it means Copy works on a masked row without unmasking it.
      const value = await onReveal(name);
      if (value === null) return;
      await navigator.clipboard.writeText(value);
    },
    [onReveal],
  );

  const columns = useMemo<GridTableColumn<AdminSecretGridRow>[]>(
    () => [
      {
        field: 'name',
        label: t('pages.admin.secrets.column.name', 'Name'),
        width: 'minmax(10rem, 1fr)',
        render: (row) => (
          <Typography variant="bodySmall" sx={{ fontFamily: monoFontFamily, overflowWrap: 'anywhere' }}>
            {row.name}
          </Typography>
        ),
      },
      {
        field: 'value',
        label: t('pages.admin.secrets.column.value', 'Value'),
        width: 'minmax(12rem, 2fr)',
        render: (row) => (
          <SecretValueCell
            label={MASK}
            value={revealed[row.name] ?? ''}
            isVisible={row.name in revealed}
            onCopy={() => handleCopy(row.name)}
            onToggleVisibility={() => handleToggle(row.name)}
            canToggleVisibility={canReveal}
            // Copy fetches the plaintext through the same route the reveal
            // uses, so it carries the same permission. This prop's contract
            // already said "absent ⇒ the reveal/copy affordances are not
            // rendered at all"; only the reveal half was wired (#402).
            canCopy={canReveal}
          />
        ),
      },
      {
        field: 'actions',
        label: t('pages.admin.secrets.column.actions', 'Actions'),
        width: '6rem',
        align: 'right',
        render: (row) => {
          const actions: RowAction[] = [];
          if (onEdit)
            actions.push({
              kind: 'edit',
              disabled: editDisabled,
              disabledReason: viewOnlyReason(editDisabled),
              onClick: () => onEdit(row.name),
            });
          if (onDelete)
            actions.push({
              kind: 'delete',
              disabled: deleteDisabled,
              disabledReason: viewOnlyReason(deleteDisabled),
              onClick: () => onDelete(row.name),
            });
          return <RowActions rowName={row.name} actions={actions} />;
        },
      },
    ],
    [revealed, canReveal, handleCopy, handleToggle, onEdit, onDelete, editDisabled, deleteDisabled],
  );

  const rows = useMemo<AdminSecretGridRow[]>(
    () => secrets.map((secret) => ({ id: secret.name, name: secret.name })),
    [secrets],
  );

  return (
    <DataTable
      label={t('pages.admin.secrets.table', 'Global secrets')}
      columns={columns}
      rows={rows}
      getRowKey={secretKey}
      isLoading={isLoading && rows.length === 0}
      isFetching={isLoading && rows.length > 0}
      error={error}
      emptyMessage={t('pages.admin.secrets.empty', 'No secrets found')}
      data-testid="admin-secrets-table"
    />
  );
});

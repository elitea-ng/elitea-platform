/**
 * The Providers panel's presentational parts: its alert stack, its table, its
 * three terminal states and its delete confirmation.
 *
 * Their own file so `./LlmProxyProvidersPanel.tsx` stays the panel's STATE —
 * what is being edited, what failed, what is pending — and these stay markup
 * with one decision each. The split was forced by the file-length gate and is
 * the right seam regardless: every function here is pure in its props.
 */
import type { ReactNode } from 'react';

import CancelOutlinedIcon from '@mui/icons-material/CancelOutlined';
import CheckCircleOutlineIcon from '@mui/icons-material/CheckCircleOutlineOutlined';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import DownloadOutlinedIcon from '@mui/icons-material/DownloadOutlined';
import ScienceOutlinedIcon from '@mui/icons-material/ScienceOutlined';
import SyncOutlinedIcon from '@mui/icons-material/SyncOutlined';

import { t } from '@/shared/i18n';
import { DataTable, RowActions, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { useAdminWriteControl } from './adminWriteAccess';
import { providerTypeLabel } from './llmProviderForm';
import { configFailureReason } from './api/adminConfigurationApi';
import type { LlmProvider, LlmProviderCheckResult } from './api/adminLlmProvidersApi';

/**
 * The Test/Re-validate actions and their per-row state, grouped into one prop
 * so `ProviderTable`/`ProviderResults` stay under the §3.5 component-props
 * budget as these two actions grew the row — the same collapse
 * `useCredentialConnectionTest.ts`'s `request` object makes for its own hook,
 * and for the same reason.
 */
export interface ProviderRowActions {
  /** Runs the live provider round trip (`POST /{id}/check`) — writes nothing. */
  readonly onCheck: (row: LlmProvider) => void;
  /** Re-runs admission (`POST /{id}/revalidate`) and patches `status_ok`. */
  readonly onRevalidate: (row: LlmProvider) => void;
  /**
   * Opens the adopt-models dialog for this credential — the successor to
   * legacy's `import_llm_models`. It reads the provider's own catalogue; it
   * publishes nothing until the operator picks.
   */
  readonly onAdopt: (row: LlmProvider) => void;
  /** This session's own live-check verdicts, keyed by row id. Absent for a row = Test has not been pressed since the panel loaded. */
  readonly checkResults: Readonly<Record<string, LlmProviderCheckResult>>;
  readonly checkingId: string | undefined;
  readonly revalidatingId: string | undefined;
}

/**
 * The four things that can be wrong at once, each its own statement.
 *
 * Extracted so the panel stays its own state machine rather than a stack of
 * conditionals — the same complexity-gate split made for
 * `ModelCatalogueAlerts`, for the same reason.
 */
export function ProviderAlerts({
  loadError,
  saveError,
  deleteError,
  revalidateError,
  unsealed,
}: {
  readonly loadError: unknown;
  readonly saveError: string | undefined;
  readonly deleteError: unknown;
  readonly revalidateError: unknown;
  readonly unsealed: readonly LlmProvider[];
}): ReactNode {
  return (
    <>
      {loadError != null ? (
        <Alert severity="warning" data-testid="llm-providers-load-error">
          {configFailureReason(loadError) ??
            t('pages.admin.llmProviders.loadError', 'Failed to load the platform providers.')}
        </Alert>
      ) : null}

      {saveError !== undefined ? (
        <Alert severity="error" data-testid="llm-providers-save-error">
          {saveError}
        </Alert>
      ) : null}

      {deleteError != null ? (
        <Alert severity="error" data-testid="llm-providers-delete-error">
          {configFailureReason(deleteError) ??
            t('pages.admin.llmProviders.deleteError', 'Failed to delete the provider.')}
        </Alert>
      ) : null}

      {/* Re-validate re-runs ADMISSION only — a failure here means the row
          could not be re-derived, never that the provider is unreachable. */}
      {revalidateError != null ? (
        <Alert severity="error" data-testid="llm-providers-revalidate-error">
          {configFailureReason(revalidateError) ??
            t('pages.admin.llmProviders.revalidateError', 'Failed to re-validate the provider.')}
        </Alert>
      ) : null}

      {/* A finding, not a footnote: the value is readable by every holder of the
          project-scoped configuration permissions on the public project, and
          re-saving the credential is what fixes it. */}
      {unsealed.length > 0 ? (
        <Alert severity="warning" data-testid="llm-providers-unsealed">
          {t(
            'pages.admin.llmProviders.unsealed',
            'Some platform providers store their key directly in the configuration row rather than in the vault. Re-save each one to seal it: {{names}}',
            { names: unsealed.map((row) => row.elitea_title).join(', ') },
          )}
        </Alert>
      ) : null}
    </>
  );
}
/**
 * One row's live-check verdict, rendered UNDER the stored `status_ok` chip —
 * never inside it. `status_ok` is the ADMISSION decision this platform
 * already made; this is a fresh provider round trip the operator just asked
 * for, and the two can disagree (a credential can be admitted and still
 * unreachable right now, or briefly unreachable and still correctly admitted)
 * — collapsing them into one indicator would hide exactly the case an
 * operator presses Test to find.
 */
function ProviderCheckResult({
  id,
  result,
}: {
  readonly id: string;
  readonly result: LlmProviderCheckResult;
}): ReactNode {
  return (
    <Box
      data-testid={`admin-provider-check-result-${String(id)}`}
      sx={{ display: 'flex', alignItems: 'center', gap: '0.25rem', marginTop: '0.25rem' }}
    >
      {result.success ? (
        <CheckCircleOutlineIcon fontSize="inherit" color="success" />
      ) : (
        <CancelOutlinedIcon fontSize="inherit" color="error" />
      )}
      <Typography variant="bodySmall" color={result.success ? 'success.main' : 'error.main'}>
        {result.success
          ? t('pages.admin.llmProviders.checkSuccess', 'Live check: connected')
          : (result.message ?? t('pages.admin.llmProviders.checkFailed', 'Live check failed'))}
      </Typography>
    </Box>
  );
}

function providerColumns(
  rowActions: ProviderRowActions,
  viewOnly: boolean,
  onEdit: (row: LlmProvider) => void,
  onDelete: (row: LlmProvider) => void,
): GridTableColumn<LlmProvider>[] {
  const { onCheck, onRevalidate, onAdopt, checkResults, checkingId, revalidatingId } = rowActions;
  return [
    {
      field: 'status',
      label: t('pages.admin.llmProviders.column.status', 'Status'),
      width: 'minmax(10rem, 1fr)',
      render: (row) => {
        const checkResult = checkResults[row.id];
        return (
          <div>
            {/* The words matter. "Inactive" would read as a switch someone
                turned off; the credential did not RESOLVE, and re-saving it
                with a corrected endpoint or key is the action. */}
            <StatusChip
              variant="chip"
              tone={row.status_ok ? 'success' : 'warning'}
              label={
                row.status_ok
                  ? t('pages.admin.llmProviders.status.live', 'In use')
                  : t('pages.admin.llmProviders.status.unresolved', 'Not resolving')
              }
            />
            {/* The LIVE result, distinct from the chip above: see
                ProviderCheckResult's own header for why they never merge. */}
            {checkResult !== undefined ? <ProviderCheckResult id={row.id} result={checkResult} /> : null}
          </div>
        );
      },
    },
    {
      field: 'name',
      label: t('pages.admin.llmProviders.column.name', 'Name'),
      width: 'minmax(10rem, 1.4fr)',
      render: (row) => row.elitea_title,
    },
    {
      field: 'provider',
      label: t('pages.admin.llmProviders.column.provider', 'Provider'),
      width: '8rem',
      hideBelow: 760,
      render: (row) => providerTypeLabel(row.type),
    },
    {
      field: 'endpoint',
      label: t('pages.admin.llmProviders.column.endpoint', 'Endpoint'),
      width: 'minmax(10rem, 1.2fr)',
      hideBelow: 900,
      render: (row) => (row.endpoint === '' ? '—' : row.endpoint),
    },
    {
      field: 'actions',
      label: t('pages.admin.llmProviders.column.actions', 'Actions'),
      width: '12rem',
      align: 'right',
      render: (row) => (
        <RowActions
          rowName={row.elitea_title}
          actions={[
            { kind: 'edit', disabled: viewOnly, onClick: () => onEdit(row) },
            {
              kind: 'custom',
              label:
                checkingId === row.id
                  ? t('pages.admin.llmProviders.checking', 'Testing…')
                  : t('pages.admin.llmProviders.check', 'Test'),
              icon: <ScienceOutlinedIcon fontSize="small" />,
              disabled: viewOnly || checkingId === row.id,
              onClick: () => onCheck(row),
              'data-testid': `admin-provider-check-${String(row.id)}`,
            },
            {
              kind: 'custom',
              label:
                revalidatingId === row.id
                  ? t('pages.admin.llmProviders.revalidating', 'Re-validating…')
                  : t('pages.admin.llmProviders.revalidate', 'Re-validate'),
              icon: <SyncOutlinedIcon fontSize="small" />,
              disabled: viewOnly || revalidatingId === row.id,
              onClick: () => onRevalidate(row),
              'data-testid': `admin-provider-revalidate-${String(row.id)}`,
            },
            {
              kind: 'custom',
              label: t('pages.admin.llmProviders.adopt', 'Adopt models…'),
              icon: <DownloadOutlinedIcon fontSize="small" />,
              disabled: viewOnly,
              onClick: () => onAdopt(row),
              'data-testid': `admin-provider-adopt-${String(row.id)}`,
            },
            { kind: 'delete', disabled: viewOnly, onClick: () => onDelete(row) },
          ]}
        />
      ),
    },
  ];
}

export function ProviderTable({
  items,
  onEdit,
  onDelete,
  rowActions,
}: {
  readonly items: readonly LlmProvider[];
  readonly onEdit: (row: LlmProvider) => void;
  readonly onDelete: (row: LlmProvider) => void;
  readonly rowActions: ProviderRowActions;
}): ReactNode {
  // View-only mode (R3.4b, issue 2613): every row action is disabled, not hidden.
  const viewOnly = useAdminWriteControl().disabled;
  return (
    <DataTable
      label={t('pages.admin.llmProviders.tableLabel', 'Platform providers')}
      columns={providerColumns(rowActions, viewOnly, onEdit, onDelete)}
      rows={items}
      getRowKey={(row) => String(row.id)}
      data-testid="llm-providers-table"
    />
  );
}

/**
 * The listing's three terminal states: loading, empty, or a table.
 *
 * The empty state is suppressed when the read FAILED, because "no platform
 * providers yet" and "this could not be read" are different facts and the first
 * is the one an operator would act on — by publishing a duplicate of a
 * credential that already exists.
 */
export function ProviderResults({
  isPending,
  failed,
  items,
  onEdit,
  onDelete,
  rowActions,
}: {
  readonly isPending: boolean;
  readonly failed: boolean;
  readonly items: readonly LlmProvider[];
  readonly onEdit: (row: LlmProvider) => void;
  readonly onDelete: (row: LlmProvider) => void;
  readonly rowActions: ProviderRowActions;
}): ReactNode {
  if (isPending) {
    return <LinearProgress aria-label={t('pages.admin.llmProviders.loading', 'Loading providers')} />;
  }
  if (items.length > 0) {
    return <ProviderTable items={items} onEdit={onEdit} onDelete={onDelete} rowActions={rowActions} />;
  }
  if (failed) return null;
  return (
    <Typography variant="bodyMedium" color="text.secondary" data-testid="llm-providers-empty">
      {t(
        'pages.admin.llmProviders.empty',
        'No platform providers yet. Until one is published, every project must configure its own provider credentials.',
      )}
    </Typography>
  );
}

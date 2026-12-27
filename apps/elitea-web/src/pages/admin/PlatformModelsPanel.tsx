/**
 * Admin › Configuration › LLM Proxy — platform **models**.
 *
 * Rendered under the providers on the same tab, because a model names a
 * credential and the most common mistake is a model naming one that is not
 * there. Two screens would put the cause and the effect a click apart.
 *
 * ## Two states nothing else shows, reported here
 *
 *  - `status_ok = false` — the gateway dispatches only `status_ok = true`, so
 *    such a model is stored, listed and never served.
 *  - `credential_resolves = false` — the row names a provider this platform
 *    does not publish, or names none at all. Both fail provider admission, so
 *    both end as the state above; this screen is the only place the REASON is
 *    visible, and the reason is what says what to change.
 */
import type { ReactNode } from 'react';
import { useMemo, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DataTable, RowActions, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { PlatformModelDialog } from './PlatformModelDialog';
import { shareScopeChipColour, shareScopeChipLabel, shareScopeOf, sharedWithOf } from './platformModelGrant';
import { PlatformDefaultModelCard, PlatformModelDeleteImpact } from './PlatformDefaultModelCard';
import { AdminDangerousActionDialog } from './AdminDangerousActionDialog';
import type { AdminReason } from './adminDangerousAction';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable, useAdminWriteControl } from './adminWriteAccess';
import { configFailureReason } from './api/adminConfigurationApi';
import {
  platformModelTypeLabel,
  useAdminPlatformModels,
  useCreatePlatformModel,
  useDeletePlatformModel,
  useUpdatePlatformModel,
  type PlatformModel,
  type PlatformModelDraft,
} from './api/adminLlmPlatformModelsApi';

const EMPTY_MODELS: readonly PlatformModel[] = [];

const SCOPE_TONE = { warning: 'warning', info: 'info', default: 'neutral' } as const;

/** One row's "Available to" chip. */
function GrantChip({ row }: { readonly row: PlatformModel }): ReactNode {
  const scope = shareScopeOf(row);
  return (
    <span data-testid="platform-model-scope">
      <StatusChip
        variant="chip"
        tone={SCOPE_TONE[shareScopeChipColour(scope)]}
        label={shareScopeChipLabel(scope, sharedWithOf(row).length)}
      />
    </span>
  );
}

function modelColumns(
  viewOnly: boolean,
  onEdit: (row: PlatformModel) => void,
  onDelete: (row: PlatformModel) => void,
): GridTableColumn<PlatformModel>[] {
  return [
    {
      field: 'status',
      label: t('pages.admin.platformModels.column.status', 'Status'),
      width: '9rem',
      render: (row) => (
        <StatusChip
          variant="chip"
          tone={row.status_ok ? 'success' : 'warning'}
          label={
            row.status_ok
              ? t('pages.admin.platformModels.status.live', 'In use')
              : t('pages.admin.platformModels.status.unresolved', 'Not resolving')
          }
        />
      ),
    },
    {
      field: 'id',
      label: t('pages.admin.platformModels.column.id', 'Model ID'),
      width: 'minmax(10rem, 1.4fr)',
      render: (row) => row.elitea_title,
    },
    {
      field: 'kind',
      label: t('pages.admin.platformModels.column.kind', 'Kind'),
      width: '8rem',
      hideBelow: 900,
      render: (row) => platformModelTypeLabel(row.type),
    },
    {
      field: 'wireName',
      label: t('pages.admin.platformModels.column.wireName', 'Provider model'),
      width: 'minmax(9rem, 1fr)',
      hideBelow: 1000,
      render: (row) => (row.model_name === '' ? '—' : row.model_name),
    },
    {
      field: 'provider',
      label: t('pages.admin.platformModels.column.provider', 'Provider'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 760,
      // A row with no link at all is a leftover, and it needs the words that
      // say so: admission refuses an unlinked model and every reader selects
      // on `status_ok`.
      render: (row) =>
        row.credential_name === '' ? (
          <Typography variant="bodySmall" color="error">
            {t('pages.admin.platformModels.noProvider', 'no provider linked')}
          </Typography>
        ) : (
          <Typography variant="bodySmall" color={row.credential_resolves ? 'inherit' : 'error'}>
            {row.credential_name}
          </Typography>
        ),
    },
    {
      field: 'availableTo',
      label: t('pages.admin.platformModels.column.availableTo', 'Available to'),
      width: 'minmax(9rem, 1fr)',
      // The grant, on the row rather than only in the dialog: the question this
      // table is read to answer is which model a project is missing.
      render: (row) => <GrantChip row={row} />,
    },
    {
      field: 'actions',
      label: t('pages.admin.platformModels.column.actions', 'Actions'),
      width: '6rem',
      align: 'right',
      render: (row) => (
        <RowActions
          rowName={row.elitea_title}
          actions={[
            { kind: 'edit', disabled: viewOnly, onClick: () => onEdit(row) },
            { kind: 'delete', disabled: viewOnly, onClick: () => onDelete(row) },
          ]}
        />
      ),
    },
  ];
}

function ModelRows({
  items,
  onEdit,
  onDelete,
}: {
  readonly items: readonly PlatformModel[];
  readonly onEdit: (row: PlatformModel) => void;
  readonly onDelete: (row: PlatformModel) => void;
}): ReactNode {
  const viewOnly = useAdminWriteControl().disabled;
  return (
    <DataTable
      label={t('pages.admin.platformModels.tableLabel', 'Platform models')}
      columns={modelColumns(viewOnly, onEdit, onDelete)}
      rows={items}
      getRowKey={(row) => String(row.id)}
      data-testid="platform-models-table"
    />
  );
}

/** The listing's three terminal states. */
function ModelResults({
  isPending,
  failed,
  items,
  onEdit,
  onDelete,
}: {
  readonly isPending: boolean;
  readonly failed: boolean;
  readonly items: readonly PlatformModel[];
  readonly onEdit: (row: PlatformModel) => void;
  readonly onDelete: (row: PlatformModel) => void;
}): ReactNode {
  if (isPending) {
    return <LinearProgress aria-label={t('pages.admin.platformModels.loading', 'Loading models')} />;
  }
  if (items.length > 0) return <ModelRows items={items} onEdit={onEdit} onDelete={onDelete} />;
  if (failed) return null;
  return (
    <Typography variant="bodyMedium" color="text.secondary" data-testid="platform-models-empty">
      {t(
        'pages.admin.platformModels.empty',
        'No platform models yet. Until one is published, every project must configure its own models.',
      )}
    </Typography>
  );
}

/** The failures this panel can carry at once, each its own statement. */
function ModelAlerts({
  loadError,
  saveError,
  deleteError,
  credentialError,
  unresolved,
}: {
  readonly loadError: unknown;
  readonly saveError: string | undefined;
  readonly deleteError: unknown;
  readonly credentialError: string | undefined;
  readonly unresolved: readonly PlatformModel[];
}): ReactNode {
  return (
    <>
      {loadError != null ? (
        <Alert severity="warning" data-testid="platform-models-load-error">
          {configFailureReason(loadError) ??
            t('pages.admin.platformModels.loadError', 'Failed to load the platform models.')}
        </Alert>
      ) : null}
      {saveError !== undefined ? (
        <Alert severity="error" data-testid="platform-models-save-error">
          {saveError}
        </Alert>
      ) : null}
      {deleteError != null ? (
        <Alert severity="error" data-testid="platform-models-delete-error">
          {configFailureReason(deleteError) ??
            t('pages.admin.platformModels.deleteError', 'Failed to delete the model.')}
        </Alert>
      ) : null}
      {/* Stated, because an empty provider list otherwise reads as "no
          providers are published" — which would send an operator to create a
          duplicate, and would explain every model showing as unresolved. */}
      {credentialError !== undefined ? (
        <Alert severity="warning" data-testid="platform-models-credential-error">
          {credentialError}
        </Alert>
      ) : null}
      {unresolved.length > 0 ? (
        <Alert severity="warning" data-testid="platform-models-unresolved">
          {t(
            'pages.admin.platformModels.unresolved',
            'These models do not resolve to a platform provider — they name one this platform does not publish, or name none at all. They are stored, listed here and served to nobody: {{names}}',
            { names: unresolved.map((row) => row.elitea_title).join(', ') },
          )}
        </Alert>
      ) : null}
    </>
  );
}

/**
 * Deleting a platform model withdraws it from every project at once, and the
 * next call from any of them answers model_not_found: a dangerous action with
 * a reason (ADR-0059 R3.8b).
 */
function ConfirmModelDelete({
  model,
  pending,
  onClose,
  onConfirm,
}: {
  readonly model: PlatformModel | undefined;
  readonly pending: boolean;
  readonly onClose: () => void;
  readonly onConfirm: (model: PlatformModel, reason: AdminReason) => void;
}): ReactNode {
  if (model === undefined) return null;
  return (
    <AdminDangerousActionDialog
      open
      action="DELETE /api/v2/admin/gateway/platform_models/{configID}"
      title={t('pages.admin.platformModels.confirm.deleteTitle', 'Delete the platform model')}
      change={t(
        'pages.admin.platformModels.confirmDelete',
        'Deleting “{{name}}” withdraws it from every project at once. Calls addressing it then fail with model_not_found.',
        { name: model.elitea_title },
      )}
      reach={{ count: undefined, unit: 'projects' }}
      target={model.elitea_title}
      confirmLabel={t('pages.admin.platformModels.delete', 'Delete')}
      pending={pending}
      onClose={onClose}
      onConfirm={(reason) => onConfirm(model, reason)}
    >
      <PlatformModelDeleteImpact modelId={model.id} />
    </AdminDangerousActionDialog>
  );
}

export function PlatformModelsPanel(): ReactNode {
  const [editor, setEditor] = useState<{ readonly open: boolean; readonly row: PlatformModel | undefined }>({
    open: false,
    row: undefined,
  });
  const [pendingDelete, setPendingDelete] = useState<PlatformModel | undefined>(undefined);
  const { data, isPending, error } = useAdminPlatformModels();
  const access = useAdminWritable(ADMIN_ITEM.providersModels);
  const createModel = access.guard(useCreatePlatformModel());
  const updateModel = access.guard(useUpdatePlatformModel());
  const deleteModel = access.guard(useDeletePlatformModel());

  const items = useMemo(() => data?.items ?? EMPTY_MODELS, [data?.items]);
  const unresolved = useMemo(() => items.filter((row) => !row.credential_resolves), [items]);

  const saveFailure = createModel.error ?? updateModel.error;
  const saveError =
    saveFailure != null
      ? (configFailureReason(saveFailure) ?? t('pages.admin.platformModels.saveError', 'Failed to save the model.'))
      : undefined;

  const onSubmit = (draft: PlatformModelDraft) => {
    const onSuccess = () => setEditor({ open: false, row: undefined });
    if (editor.row !== undefined) {
      updateModel.mutate(
        { id: editor.row.id, draft: { elitea_title: draft.elitea_title, data: draft.data } },
        { onSuccess },
      );
      return;
    }
    createModel.mutate(draft, { onSuccess });
  };

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '1rem' }}>
      <PlatformDefaultModelCard />
      <Typography variant="headingSmall">{t('pages.admin.platformModels.title', 'Platform models')}</Typography>
      <Typography variant="bodySmall" color="text.secondary">
        {t(
          'pages.admin.platformModels.intro',
          'Models published here are offered to every project. Each names a platform provider — a project’s own provider cannot back a platform model, because a published model must resolve the same way for everyone.',
        )}
      </Typography>

      <ModelAlerts
        loadError={error}
        saveError={saveError}
        deleteError={deleteModel.error}
        credentialError={data?.credential_error}
        unresolved={unresolved}
      />

      <Box>
        <Button
          variant="elitea"
          color="primary"
          size="small"
          data-testid="platform-models-add"
          disabled={!access.writable}
          onClick={() => setEditor({ open: true, row: undefined })}
        >
          {t('pages.admin.platformModels.add', 'Add a platform model')}
        </Button>
      </Box>

      <ModelResults
        isPending={isPending}
        failed={error != null}
        items={items}
        onEdit={(row) => setEditor({ open: true, row })}
        onDelete={setPendingDelete}
      />

      <ConfirmModelDelete
        model={pendingDelete}
        pending={deleteModel.isPending}
        onClose={() => setPendingDelete(undefined)}
        onConfirm={(model, reason) => {
          deleteModel.mutate({ id: model.id, reason }, { onSuccess: () => setPendingDelete(undefined) });
        }}
      />

      <PlatformModelDialog
        open={editor.open}
        editing={editor.row}
        modelTypes={data?.model_types ?? []}
        credentialNames={data?.credential_names ?? []}
        credentialTypes={data?.credential_types}
        isSaving={createModel.isPending || updateModel.isPending}
        serverError={saveError}
        onClose={() => {
          setEditor({ open: false, row: undefined });
          createModel.reset();
          updateModel.reset();
        }}
        onSubmit={onSubmit}
      />
    </Box>
  );
}

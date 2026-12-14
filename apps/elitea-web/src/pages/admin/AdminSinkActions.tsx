/**
 * The write actions of the Export tab (ADR-0058 section 6, E4.17 issue
 * 2666): "Add sink" above the list, and Edit, Backfill and Delete on each
 * ADMINISTRATOR sink. An operator sink is changed in the chart values
 * (`sink_not_administrator`), so it gets none of them. Each opens its own
 * dialog (`AdminSinkDialog`, `AdminSinkBackfillDialog`, the delete
 * confirmation here); a dialog is mounted only while open, so nothing typed
 * outlives it.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { useAdminConsole } from './api/adminConsoleApi';
import type { AuditExportSink } from './api/adminSecurityExportApi';
import { sinkRefusalOf, useDeleteExportSink } from './api/adminExportSinkWriteApi';
import { adminWritableWhen } from './adminWriteAccess';
import { routeRefusalText } from './adminSinkCopy';
import { AdminSinkBackfillDialog } from './AdminSinkBackfillDialog';
import { AdminSinkDialog } from './AdminSinkDialog';
import { exportActionsWritable } from './securityExportModel';

function useExportWriteAccess() {
  return adminWritableWhen('security-signals', exportActionsWritable(useAdminConsole()));
}

/** "Add sink": the create dialog over the platform sinks listed. */
export function AdminSinkAddButton({ sinks }: { readonly sinks: readonly AuditExportSink[] }): ReactNode {
  const access = useExportWriteAccess();
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button
        variant="elitea"
        color="primary"
        disabled={!access.writable}
        onClick={() => setOpen(true)}
        data-testid="security-export-add"
      >
        {t('pages.admin.sinkForm.add', 'Add sink')}
      </Button>
      {open ? <AdminSinkDialog editing={undefined} sinks={sinks} onClose={() => setOpen(false)} /> : null}
    </>
  );
}

function DeleteDialog({ sink, onClose }: { readonly sink: AuditExportSink; readonly onClose: () => void }): ReactNode {
  const access = useExportWriteAccess();
  const remove = access.guard(useDeleteExportSink());
  const refusal = sinkRefusalOf(remove.error);
  return (
    <BaseModal
      open
      data-testid="sink-delete-dialog"
      title={t('pages.admin.sinkForm.delete.title', 'Delete {{name}}?', { name: sink.name })}
      onClose={onClose}
      onConfirm={() => remove.mutate(sink.id, { onSuccess: onClose })}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
          <Typography variant="bodyMedium">
            {t(
              'pages.admin.sinkForm.delete.body',
              'The sink, its positions, checkpoints and secrets are deleted; its dead letters stay. Nothing more is sent to this receiver. The delete is audited and raises a platform.control_disabled signal.',
            )}
          </Typography>
          {remove.isError ? (
            <Alert severity="error" data-testid="sink-delete-refusal">
              {routeRefusalText(
                refusal.code,
                refusal.sentence,
                t('pages.admin.sinkForm.delete.error', 'The sink could not be deleted.'),
              )}
            </Alert>
          ) : null}
        </Box>
      }
      actions={{
        confirmText: t('pages.admin.sinkForm.delete.confirm', 'Delete'),
        alarm: true,
        confirming: remove.isPending,
        confirmDisabled: !access.writable,
      }}
    />
  );
}

type OpenDialog = 'edit' | 'backfill' | 'delete' | undefined;

export interface AdminSinkRowActionsProps {
  readonly sink: AuditExportSink;
  /** The platform sinks listed, for the edit dialog's mixed-mode warning. */
  readonly sinks: readonly AuditExportSink[];
}

/** The row's actions, in order: the dialog each opens and its label. */
const ROW_ACTIONS: readonly { readonly dialog: Exclude<OpenDialog, undefined>; readonly label: () => string }[] = [
  { dialog: 'edit', label: () => t('pages.admin.sinkForm.edit', 'Edit') },
  { dialog: 'backfill', label: () => t('pages.admin.sinkForm.backfill.action', 'Backfill') },
  { dialog: 'delete', label: () => t('pages.admin.sinkForm.delete.action', 'Delete') },
];

/** Edit, Backfill and Delete of one administrator sink; nothing for an operator sink. */
export function AdminSinkRowActions({ sink, sinks }: AdminSinkRowActionsProps): ReactNode {
  const access = useExportWriteAccess();
  const [open, setOpen] = useState<OpenDialog>(undefined);
  if (sink.origin !== 'administrator') return null;
  const close = () => setOpen(undefined);
  return (
    <Box sx={{ display: 'flex', gap: 1, flexWrap: 'wrap' }}>
      {ROW_ACTIONS.map(({ dialog, label }) => (
        <Button
          key={dialog}
          variant="outlined"
          size="small"
          disabled={!access.writable}
          onClick={() => setOpen(dialog)}
          data-testid={`security-export-${dialog}`}
        >
          {label()}
        </Button>
      ))}
      {open === 'edit' ? <AdminSinkDialog editing={sink} sinks={sinks} onClose={close} /> : null}
      {open === 'backfill' ? <AdminSinkBackfillDialog sink={sink} onClose={close} /> : null}
      {open === 'delete' ? <DeleteDialog sink={sink} onClose={close} /> : null}
    </Box>
  );
}

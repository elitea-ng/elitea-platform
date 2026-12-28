/**
 * Console > Security signals > Export: create or edit an administrator sink
 * (ADR-0058 section 6 and decision 7, E4.17 issue 2666) over the routes of
 * E4.3b (issue 2662). Reads `GET /console/audit_export/settings` for the
 * operator switch, the deployment default identity mode and the allowed
 * target hosts; renders the shared `SinkFormDialog`.
 *
 * - The operator switch off (`administrator_sinks_enabled: false`) disables
 *   the whole form with the reason.
 * - The mixed-mode warning reads the identity modes of the platform sinks
 *   the Export tab lists (operator and administrator), the edited one left out.
 * - A route refusal (`reidentify_forbidden`, `sink_target_not_allowed`, …)
 *   is shown with its stable code; the dialog stays open with what was typed.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import LinearProgress from '@mui/material/LinearProgress';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { useAdminConsole } from './api/adminConsoleApi';
import type { AuditExportSink } from './api/adminSecurityExportApi';
import { sinkRefusalOf, useExportSinkSettings, useSaveExportSink } from './api/adminExportSinkWriteApi';
import { adminWritableWhen } from './adminWriteAccess';
import { ADMIN_SINK_PROFILE } from './adminSinkCatalog';
import { refusalSentence, routeRefusalText } from './adminSinkCopy';
import { exportActionsWritable } from './securityExportModel';
import { SinkFormDialog } from './SinkFormDialog';

export interface AdminSinkDialogProps {
  /** `undefined` creates a sink. */
  readonly editing: AuditExportSink | undefined;
  /** The platform sinks the Export tab lists, for the mixed-mode warning. */
  readonly sinks: readonly AuditExportSink[];
  readonly onClose: () => void;
}

/** The refusal of a failed save, with its stable code. */
export function saveRefusalText(error: unknown): string {
  const refusal = sinkRefusalOf(error);
  return routeRefusalText(
    refusal.code,
    refusal.sentence,
    t('pages.admin.sinkForm.saveError', 'The sink could not be saved.'),
  );
}

interface SettingsPendingProps {
  readonly failed: boolean;
  /** The name of the sink being edited; `undefined` for a new one. */
  readonly editing: string | undefined;
  readonly onClose: () => void;
}

function SettingsPending({ failed, editing, onClose }: SettingsPendingProps): ReactNode {
  return (
    <BaseModal
      open
      data-testid="sink-dialog"
      title={
        editing === undefined
          ? t('pages.admin.sinkForm.createTitle', 'Add export sink')
          : t('pages.admin.sinkForm.editTitle', 'Edit export sink {{name}}', { name: editing })
      }
      onClose={onClose}
      content={
        failed ? (
          <Alert severity="error" data-testid="sink-settings-error">
            {t('pages.admin.sinkForm.settingsError', 'The export sink settings could not be read.')}
          </Alert>
        ) : (
          <LinearProgress />
        )
      }
    />
  );
}

export function AdminSinkDialog({ editing, sinks, onClose }: AdminSinkDialogProps): ReactNode {
  const access = adminWritableWhen('security-signals', exportActionsWritable(useAdminConsole()));
  const settings = useExportSinkSettings(true);
  const save = access.guard(useSaveExportSink());
  if (!settings.isSuccess)
    return <SettingsPending failed={settings.isError} editing={editing?.name} onClose={onClose} />;
  const platformModes = sinks.filter((sink) => sink.id !== editing?.id).map((sink) => sink.identity_mode);
  const disabledReason = settings.data.administrator_sinks_enabled
    ? undefined
    : refusalSentence('administrator_sinks_disabled');
  return (
    <SinkFormDialog
      profile={ADMIN_SINK_PROFILE}
      record={editing}
      deploymentMode={settings.data.deployment_identity_mode}
      platformModes={platformModes}
      disabledReason={disabledReason}
      saving={save.isPending}
      refusal={save.isError ? saveRefusalText(save.error) : undefined}
      onClose={onClose}
      onSubmit={(body) => save.mutate({ id: editing?.id, body }, { onSuccess: onClose })}
    />
  );
}

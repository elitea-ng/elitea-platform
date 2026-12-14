/**
 * Settings › General › SIEM export (ADR-0058 section 6 "Project sinks",
 * E4.13b issue 2664): the project admin's own export sinks, over the routes
 * of E4.13a (issue 2400).
 *
 * - Rendered only for `models.project_settings.edit` (the page passes
 *   `canEdit`) and only while the platform setting
 *   `security_signals.project_sinks_enabled` is on. Without the permission
 *   nothing is requested; with it, only the settings are read until they say
 *   project sinks are allowed.
 * - The list (name, format, state, identity mode), "Add sink", and per sink
 *   Edit, Send test event and Delete (`./ProjectSinkRow`).
 * - The create and edit dialog is the administrator form's
 *   (`pages/admin/SinkFormDialog`) under the project profile: a webhook of
 *   format elitea or ocsf, the identity mode shown always, starting at
 *   pseudonymous, and no mode or content level above the platform ceilings.
 * - A notice: the receiver is outside the platform administrator's control,
 *   and pseudonymous data is still personal data.
 */
import { memo, useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { projectSinkProfile } from '@/pages/admin/adminSinkCatalog';
import { saveRefusalText } from '@/pages/admin/AdminSinkDialog';
import { SinkFormDialog } from '@/pages/admin/SinkFormDialog';
import { t } from '@/shared/i18n';
import { AccordionConstants } from '@/shared/lib/constants';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';

import { ProjectSinkRow } from './ProjectSinkRow';
import {
  useProjectSinks,
  useProjectSinkSettings,
  useSaveProjectSink,
  type ProjectAuditExportSettings,
  type ProjectAuditExportSink,
} from './projectSiemExportApi';

export interface ProjectSiemExportProps {
  readonly projectId: string;
  /** `models.project_settings.edit` in the project. */
  readonly canEdit: boolean;
}

function ReceiverNotice(): ReactNode {
  return (
    <Alert severity="info" data-testid="project-siem-notice">
      {t(
        'settings.siemExport.notice',
        "The receiver is outside the platform administrator's control: what this project sends there is governed by the receiver's owner. Pseudonymous data is still personal data.",
      )}
    </Alert>
  );
}

interface DialogState {
  readonly open: boolean;
  readonly editing: ProjectAuditExportSink | undefined;
}

function ProjectSinkDialog({
  projectId,
  settings,
  editing,
  onClose,
}: {
  readonly projectId: string;
  readonly settings: ProjectAuditExportSettings;
  readonly editing: ProjectAuditExportSink | undefined;
  readonly onClose: () => void;
}): ReactNode {
  const save = useSaveProjectSink(projectId);
  return (
    <SinkFormDialog
      profile={projectSinkProfile(settings.identity_ceiling, settings.content_ceiling)}
      record={editing}
      deploymentMode={settings.identity_ceiling}
      platformModes={undefined}
      disabledReason={undefined}
      saving={save.isPending}
      refusal={save.isError ? saveRefusalText(save.error) : undefined}
      notice={<ReceiverNotice />}
      onClose={onClose}
      onSubmit={(body) => save.mutate({ id: editing?.id, body }, { onSuccess: onClose })}
    />
  );
}

function SinkList({
  projectId,
  onEdit,
}: {
  readonly projectId: string;
  readonly onEdit: (sink: ProjectAuditExportSink) => void;
}): ReactNode {
  const sinks = useProjectSinks(projectId, true);
  if (sinks.isPending) return <LinearProgress />;
  if (sinks.isError) {
    return (
      <Alert severity="error" data-testid="project-siem-error">
        {t('settings.siemExport.error', "The project's export sinks could not be read.")}
      </Alert>
    );
  }
  if (sinks.data.length === 0) {
    return (
      <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid="project-siem-empty">
        {t('settings.siemExport.empty', 'This project sends its events to no receiver.')}
      </Typography>
    );
  }
  return (
    <Box component="ul" sx={{ listStyle: 'none', m: 0, p: 0 }} data-testid="project-siem-sinks">
      {sinks.data.map((sink) => (
        <ProjectSinkRow key={sink.id} projectId={projectId} sink={sink} onEdit={onEdit} />
      ))}
    </Box>
  );
}

function SectionBody({
  projectId,
  settings,
}: {
  readonly projectId: string;
  readonly settings: ProjectAuditExportSettings;
}): ReactNode {
  const [dialog, setDialog] = useState<DialogState>({ open: false, editing: undefined });
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="project-siem-export">
      <ReceiverNotice />
      <Box>
        <Button
          variant="outlined"
          size="small"
          onClick={() => setDialog({ open: true, editing: undefined })}
          data-testid="project-siem-add"
        >
          {t('settings.siemExport.add', 'Add sink')}
        </Button>
      </Box>
      <SinkList projectId={projectId} onEdit={(sink) => setDialog({ open: true, editing: sink })} />
      {dialog.open ? (
        <ProjectSinkDialog
          projectId={projectId}
          settings={settings}
          editing={dialog.editing}
          onClose={() => setDialog({ open: false, editing: undefined })}
        />
      ) : null}
    </Box>
  );
}

export const ProjectSiemExport = memo(function ProjectSiemExport({ projectId, canEdit }: ProjectSiemExportProps) {
  const settings = useProjectSinkSettings(projectId, canEdit && projectId !== '');
  if (!canEdit || settings.data?.project_sinks_enabled !== true) return null;
  return (
    <BasicAccordion
      data-testid="siem-export-section"
      showMode={AccordionConstants.AccordionShowMode.LeftMode}
      defaultExpanded
      slotSx={{ details: { padding: '0 0 0 2.25rem' } }}
      items={[
        {
          title: t('settings.siemExport.section', 'SIEM export'),
          content: <SectionBody projectId={projectId} settings={settings.data} />,
        },
      ]}
    />
  );
});

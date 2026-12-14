/**
 * One export sink of the project (ADR-0058 section 6, E4.13b issue 2664) on
 * Settings › General › SIEM export: its name, format, state and identity
 * mode, and its actions: Edit, Send test event (the receiver's answer is
 * shown) and Delete with a confirmation. No secret is shown: the route
 * returns only the names of the set secrets.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { routeRefusalText } from '@/pages/admin/adminSinkCopy';
import { sinkRefusalOf } from '@/pages/admin/api/adminExportSinkWriteApi';
import { identityModeLabel, testOutcomeLabel } from '@/pages/admin/securityExportCopy';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import { useDeleteProjectSink, useTestProjectSink, type ProjectAuditExportSink } from './projectSiemExportApi';

type SinkState = 'ok' | 'paused' | 'off';

function stateOf(sink: ProjectAuditExportSink): SinkState {
  if (sink.delivery !== 'active') return 'off';
  return sink.health === 'paused' ? 'paused' : 'ok';
}

const TONE: Record<SinkState, StatusTone> = { ok: 'success', paused: 'danger', off: 'neutral' };

function stateLabel(state: SinkState): string {
  if (state === 'ok') return t('settings.siemExport.state.ok', 'Delivering');
  if (state === 'paused') return t('settings.siemExport.state.paused', 'Paused: the receiver refused the credential');
  return t('settings.siemExport.state.off', 'Not delivering');
}

function TestAction({
  projectId,
  sink,
}: {
  readonly projectId: string;
  readonly sink: ProjectAuditExportSink;
}): ReactNode {
  const test = useTestProjectSink(projectId);
  const refusal = sinkRefusalOf(test.error);
  return (
    <>
      <Button
        variant="outlined"
        size="small"
        disabled={test.isPending}
        onClick={() => test.mutate(sink.id)}
        data-testid="project-siem-test"
      >
        {t('settings.siemExport.test', 'Send test event')}
      </Button>
      {test.data === undefined ? null : (
        <Alert
          severity={test.data.outcome === 'delivered' ? 'success' : 'error'}
          data-testid="project-siem-test-result"
          data-outcome={test.data.outcome}
        >
          {t('settings.siemExport.testResult', '{{outcome}}: the receiver answered {{status}}. {{message}}', {
            outcome: testOutcomeLabel(test.data.outcome),
            status: test.data.status === 0 ? t('settings.siemExport.noAnswer', 'nothing') : String(test.data.status),
            message: test.data.message,
          })}
        </Alert>
      )}
      {test.isError ? (
        <Alert severity="error" data-testid="project-siem-test-error">
          {routeRefusalText(
            refusal.code,
            refusal.sentence,
            t('settings.siemExport.testError', 'The test event could not be sent.'),
          )}
        </Alert>
      ) : null}
    </>
  );
}

function DeleteDialog({
  projectId,
  sink,
  onClose,
}: {
  readonly projectId: string;
  readonly sink: ProjectAuditExportSink;
  readonly onClose: () => void;
}): ReactNode {
  const remove = useDeleteProjectSink(projectId);
  const refusal = sinkRefusalOf(remove.error);
  return (
    <BaseModal
      open
      data-testid="project-siem-delete-dialog"
      title={t('settings.siemExport.deleteTitle', 'Delete {{name}}?', { name: sink.name })}
      onClose={onClose}
      onConfirm={() => remove.mutate(sink.id, { onSuccess: onClose })}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
          <Typography variant="bodyMedium">
            {t(
              'settings.siemExport.deleteBody',
              'The sink and its secrets are deleted and nothing more is sent to this receiver. The delete is audited.',
            )}
          </Typography>
          {remove.isError ? (
            <Alert severity="error" data-testid="project-siem-delete-refusal">
              {routeRefusalText(
                refusal.code,
                refusal.sentence,
                t('settings.siemExport.deleteError', 'The sink could not be deleted.'),
              )}
            </Alert>
          ) : null}
        </Box>
      }
      actions={{ confirmText: t('settings.siemExport.delete', 'Delete'), alarm: true, confirming: remove.isPending }}
    />
  );
}

export interface ProjectSinkRowProps {
  readonly projectId: string;
  readonly sink: ProjectAuditExportSink;
  readonly onEdit: (sink: ProjectAuditExportSink) => void;
}

export function ProjectSinkRow({ projectId, sink, onEdit }: ProjectSinkRowProps): ReactNode {
  const [deleting, setDeleting] = useState(false);
  const state = stateOf(sink);
  return (
    <Box
      component="li"
      sx={{ display: 'flex', flexDirection: 'column', gap: 1, py: 1.5 }}
      data-testid={`project-siem-sink-${sink.name}`}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
        <Typography variant="bodyMedium" component="h4">
          {sink.name}
        </Typography>
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="project-siem-format">
          {`${sink.format} · ${identityModeLabel(sink.identity_mode)}`}
        </Typography>
        <StatusChip tone={TONE[state]} label={stateLabel(state)} data-testid="project-siem-state" />
      </Box>
      <Box sx={{ display: 'flex', gap: 1, flexWrap: 'wrap', alignItems: 'flex-start' }}>
        <Button variant="outlined" size="small" onClick={() => onEdit(sink)} data-testid="project-siem-edit">
          {t('settings.siemExport.edit', 'Edit')}
        </Button>
        <Button variant="outlined" size="small" onClick={() => setDeleting(true)} data-testid="project-siem-delete">
          {t('settings.siemExport.delete', 'Delete')}
        </Button>
        {/* Keyed by the last change, so a result for the sink as it was does not stay beside the edited one. */}
        <TestAction key={sink.updated_at} projectId={projectId} sink={sink} />
      </Box>
      {deleting ? <DeleteDialog projectId={projectId} sink={sink} onClose={() => setDeleting(false)} /> : null}
    </Box>
  );
}

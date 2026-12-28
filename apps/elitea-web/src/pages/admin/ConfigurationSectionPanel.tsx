/**
 * The one layout of a schema-driven section (#4201): the view-only note, the
 * description, the server's notice, the section's own status and extra panel,
 * and the form over its fields. Configuration shows one section's panel at a
 * time under its actions; Agent rules stacks one panel per section under a
 * group heading. Both render THIS component, so a section reads the same on
 * either page and a new per-section extra is added once.
 */
import type { ComponentType } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { ConfigurationDelegationStatus } from './ConfigurationDelegationStatus';
import { ConfigurationSectionForm } from './ConfigurationSectionForm';
import { WorkerEgressHostsPanel } from './WorkerEgressHostsPanel';
import type { AdminConfigSection, AdminConfigStatus } from './api/adminConfigurationApi';

/** Per-section panels shown under the form, keyed on the section id. */
const SECTION_ID_EXTRAS: Readonly<Record<string, ComponentType>> = {
  worker_egress: WorkerEgressHostsPanel,
  // Where the provider keys are set (#4199): the section has no key field.
};

/** True when the assistant is switched on in a section whose main switch is off: the panel cannot open. */
function assistantWaitsForMainSwitch(sectionId: string, values: Readonly<Record<string, unknown>>): boolean {
  return sectionId === 'agentic_administration' && values['assistant_enabled'] === true && values['enabled'] !== true;
}

export interface ConfigurationSectionPanelProps {
  readonly section: AdminConfigSection;
  readonly values: Readonly<Record<string, unknown>>;
  readonly status: AdminConfigStatus | undefined;
  readonly disabled: boolean;
  /** The section alone is view only on a page the caller may write. */
  readonly sectionReadOnly: boolean;
  readonly onChange: (key: string, next: unknown) => void;
}

export function ConfigurationSectionPanel({
  section,
  values,
  status,
  disabled,
  sectionReadOnly,
  onChange,
}: ConfigurationSectionPanelProps) {
  const Extra = SECTION_ID_EXTRAS[section.id];
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
      {sectionReadOnly ? (
        <Alert severity="info" data-testid="admin-configuration-section-view-only">
          {t('pages.admin.configuration.sectionViewOnly', 'View only. Your roles can see this section but not change it.')}
        </Alert>
      ) : null}
      {section.description !== undefined && section.description !== '' ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {section.description}
        </Typography>
      ) : null}
      {section.notice !== undefined && section.notice !== '' ? (
        <Alert severity="info" data-testid="admin-configuration-notice">
          {section.notice}
        </Alert>
      ) : null}
      {section.id === 'delegation' ? <ConfigurationDelegationStatus status={status} /> : null}
      {assistantWaitsForMainSwitch(section.id, values) ? (
        <Alert severity="warning" data-testid="admin-configuration-assistant-waits">
          {t(
            'pages.admin.configuration.assistantWaitsForMainSwitch',
            'The assistant panel stays closed while agentic administration is off. Turn that switch on as well.',
          )}
        </Alert>
      ) : null}
      <ConfigurationSectionForm fields={section.fields ?? []} values={values} disabled={disabled} onChange={onChange} />
      {Extra === undefined ? null : <Extra />}
    </Box>
  );
}

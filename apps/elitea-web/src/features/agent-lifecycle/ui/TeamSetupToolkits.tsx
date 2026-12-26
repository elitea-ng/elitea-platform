/**
 * The toolkits of a team import (#4113): a credential per toolkit, chosen with
 * the toolkit page's own picker (which lists only the credentials the person may
 * use and of the type the toolkit needs), and the always-draft setting of a
 * GitHub toolkit. A toolkit with no credential is marked, never left looking set.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Typography from '@mui/material/Typography';

import type { TeamImportSetupPlan } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { useImportCredentialPicker } from '@/shared/lib/importCredentialPicker';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';

import type { TeamSetupChoices } from '../model/useTeamSetupChoices';
import { mutedSx, TeamSetupSection } from './TeamSetupSection';

type PlanToolkit = TeamImportSetupPlan['toolkits'][number];

interface ToolkitRowProps {
  readonly toolkit: PlanToolkit;
  readonly projectId: string | undefined;
  readonly choices: TeamSetupChoices;
  readonly reused: boolean;
  readonly testIdPrefix: string;
}

function CredentialFields({ toolkit, projectId, choices, testIdPrefix }: Omit<ToolkitRowProps, 'reused'>): ReactNode {
  const render = useImportCredentialPicker();
  return toolkit.credential_fields.map((field) => {
    const chosen = choices.credentialOf(toolkit.import_uuid, field.field);
    return (
      <Box key={field.field} data-testid={`${testIdPrefix}-setup-credential`}>
        {render?.({
          projectId,
          label: t('features.agentLifecycle.import.setup.credentialLabel', 'Credential for {{toolkit}}', { toolkit: toolkit.name }),
          configurationTypes: field.types,
          value: chosen === undefined ? undefined : { elitea_title: chosen.eliteaTitle, private: chosen.isPrivate },
          onChange: (value) => {
            const record = typeof value === 'object' && value !== null ? (value as Record<string, unknown>) : undefined;
            const title = record?.['elitea_title'];
            choices.setCredential(toolkit.import_uuid, field.field, typeof title === 'string' && title !== '' ? { eliteaTitle: title, isPrivate: Boolean(record?.['private']) } : undefined);
          },
        })}
        {render === undefined && (
          <Typography variant="bodySmall" sx={mutedSx}>
            {t('features.agentLifecycle.import.setup.chooseLater', 'Choose the credential on the toolkit after the import.')}
          </Typography>
        )}
        {chosen === undefined && (
          <Typography variant="bodySmall" role="note" sx={{ color: 'role.warning' }} data-testid={`${testIdPrefix}-setup-no-credential`}>
            {t('features.agentLifecycle.import.setup.noCredential', 'No credential chosen. This toolkit cannot call its service until one is set.')}
          </Typography>
        )}
      </Box>
    );
  });
}

function ToolkitRow({ toolkit, projectId, choices, reused, testIdPrefix }: ToolkitRowProps): ReactNode {
  return (
    <Box data-testid={`${testIdPrefix}-setup-toolkit`}>
      <Typography variant="labelMedium">{toolkit.name === toolkit.type ? toolkit.name : `${toolkit.name} (${toolkit.type})`}</Typography>
      {reused ? (
        <Typography variant="bodySmall" sx={mutedSx}>
          {t('features.agentLifecycle.import.setup.reusedToolkit', 'The existing toolkit is used. Its credential stays as it is.')}
        </Typography>
      ) : (
        <CredentialFields toolkit={toolkit} projectId={projectId} choices={choices} testIdPrefix={testIdPrefix} />
      )}
      {toolkit.supports_always_draft && !reused && (
        <FormControlLabel
          control={<BaseSwitch checked={choices.draftOf(toolkit.import_uuid)} onChange={(event) => choices.setDraft(toolkit.import_uuid, event.target.checked)} />}
          label={t('features.agentLifecycle.import.setup.alwaysDraft', 'Open every pull request as a draft')}
          data-testid={`${testIdPrefix}-setup-always-draft`}
        />
      )}
    </Box>
  );
}

export interface TeamSetupToolkitsProps {
  readonly plan: TeamImportSetupPlan;
  readonly choices: TeamSetupChoices;
  readonly projectId: string | undefined;
  readonly reused: ReadonlySet<string>;
  readonly testIdPrefix: string;
}

export function TeamSetupToolkits({ plan, choices, projectId, reused, testIdPrefix }: TeamSetupToolkitsProps): ReactNode {
  const rows = plan.toolkits.filter((toolkit) => toolkit.credential_fields.length > 0 || toolkit.supports_always_draft);
  if (rows.length === 0) return null;
  return (
    <TeamSetupSection
      title={t('features.agentLifecycle.import.setup.toolkitsTitle', 'Toolkits')}
      hint={t('features.agentLifecycle.import.setup.toolkitsHint', 'The file carries no credentials. Choose one of yours for each toolkit.')}
      testId={`${testIdPrefix}-setup-toolkits`}
    >
      {rows.map((toolkit) => (
        <ToolkitRow key={toolkit.import_uuid} toolkit={toolkit} projectId={projectId} choices={choices} reused={reused.has(toolkit.import_uuid)} testIdPrefix={testIdPrefix} />
      ))}
    </TeamSetupSection>
  );
}

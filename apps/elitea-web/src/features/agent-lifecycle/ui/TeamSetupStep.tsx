/**
 * The setup step of a team import (#4113): one place for the delegation grants,
 * the credentials, the tiers and the models, before the import writes anything.
 * The file suggests; the person confirms. Nothing in the file approves a grant.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import type { TeamSetupPlanState } from '../model/useTeamSetupPlan';
import type { TeamSetupChoices } from '../model/useTeamSetupChoices';
import { TeamSetupAgents } from './TeamSetupAgents';
import { TeamSetupDelegations } from './TeamSetupDelegations';
import { TeamSetupToolkits } from './TeamSetupToolkits';

export interface TeamSetupStepProps {
  readonly state: TeamSetupPlanState;
  readonly choices: TeamSetupChoices;
  readonly projectId: string | undefined;
  /** Import uuids of the toolkits the person replaced with an existing one. */
  readonly reused: ReadonlySet<string>;
  readonly testIdPrefix: string;
}

export function TeamSetupStep({ state, choices, projectId, reused, testIdPrefix }: TeamSetupStepProps): ReactNode {
  if (state.status === 'idle') return null;
  if (state.status === 'loading') {
    return (
      <Typography component="output" variant="bodySmall" sx={noteSx} data-testid={`${testIdPrefix}-setup-loading`}>
        {t('features.agentLifecycle.import.setup.loading', 'Reading what this team needs…')}
      </Typography>
    );
  }
  if (state.status === 'failed') {
    return (
      <Alert severity="warning" data-testid={`${testIdPrefix}-setup-failed`}>
        {state.message}{' '}
        {t('features.agentLifecycle.import.setup.planFailedContinue', 'You can import without this step. Nothing is approved and no credential is chosen. Approve the delegations afterwards with "Review delegation" on the Tools row.')}
      </Alert>
    );
  }
  return (
    <Box sx={listSx} data-testid={`${testIdPrefix}-setup`}>
      <TeamSetupDelegations plan={state.plan} choices={choices} testIdPrefix={testIdPrefix} />
      <TeamSetupToolkits plan={state.plan} choices={choices} projectId={projectId} reused={reused} testIdPrefix={testIdPrefix} />
      <TeamSetupAgents plan={state.plan} choices={choices} testIdPrefix={testIdPrefix} />
    </Box>
  );
}

const noteSx: SxProps<Theme> = { color: 'role.textMuted' };
const listSx: SxProps<Theme> = (theme: Theme) => ({ display: 'flex', flexDirection: 'column', gap: theme.spacing(1.5), minWidth: 0 });

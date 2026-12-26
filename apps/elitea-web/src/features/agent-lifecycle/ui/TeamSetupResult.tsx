/**
 * What the setup step did, after a team import (#4113): the grants that are
 * still pending and who must act, and the toolkits that have no credential.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { TeamImportSetupResult } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

type ResultDelegation = TeamImportSetupResult['delegations'][number];

function delegationText(row: ResultDelegation, names: ReadonlyMap<string, string>): string {
  const caller = names.get(row.caller_application_id) ?? row.caller_application_id;
  if (row.state === 'approved') return t('features.agentLifecycle.import.setup.doneApproved', 'Approved: the grant of {{caller}}.', { caller });
  if (row.state === 'approval_requested') {
    return t('features.agentLifecycle.import.setup.doneRequested', 'Approval requested for {{caller}}. A different person decides.', { caller });
  }
  if (row.reason === 'items_withheld') {
    return t('features.agentLifecycle.import.setup.doneWithheld', 'Pending for {{caller}}: you hold only part of what the agent it calls holds, so the grant covers only that part. A person who holds the rest approves it with "Review delegation".', { caller });
  }
  if (row.reason === 'target_list_required') {
    return t('features.agentLifecycle.import.setup.doneTargets', 'Pending for {{caller}}: add a list of allowed targets to the toolkit, then request the approval.', { caller });
  }
  if (row.approver_hint === 'another_person') {
    return t('features.agentLifecycle.import.setup.doneOther', 'Pending for {{caller}}: a second person must approve it with "Review delegation" on the Tools row.', { caller });
  }
  return t('features.agentLifecycle.import.setup.donePending', 'Pending for {{caller}}: a person who can edit it approves it with "Review delegation" on its Tools row.', { caller });
}

export interface TeamSetupResultProps {
  readonly result: TeamImportSetupResult;
  /** Agent names by application id, from the same answer. */
  readonly names: ReadonlyMap<string, string>;
  readonly toolkitNames: ReadonlyMap<string, string>;
  readonly testIdPrefix: string;
}

export function TeamSetupResult({ result, names, toolkitNames, testIdPrefix }: TeamSetupResultProps): ReactNode {
  const missing = result.toolkits.filter((row) => row.credential_state === 'missing');
  if (result.delegations.length === 0 && missing.length === 0) return null;
  return (
    <Box data-testid={`${testIdPrefix}-setup-result`} sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      {result.delegations.map((row) => (
        <Alert key={`${row.caller_application_id}-${row.callee_application_id}`} severity={row.state === 'approved' ? 'success' : 'warning'} data-testid={`${testIdPrefix}-setup-delegation-${row.state}`}>
          {delegationText(row, names)}
        </Alert>
      ))}
      {missing.length > 0 && (
        <Box data-testid={`${testIdPrefix}-setup-missing`}>
          <Typography variant="labelMedium">{t('features.agentLifecycle.import.setup.missingTitle', 'These toolkits have no credential yet:')}</Typography>
          <Box component="ul" sx={{ m: 0, paddingLeft: 3 }}>
            {missing.map((row) => (
              <Typography key={row.toolkit_id} component="li" variant="bodySmall">
                {toolkitNames.get(row.import_uuid) ?? row.import_uuid}
              </Typography>
            ))}
          </Box>
        </Box>
      )}
    </Box>
  );
}

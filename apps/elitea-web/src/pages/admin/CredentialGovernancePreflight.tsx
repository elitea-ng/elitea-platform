/**
 * The preflight of a move to a target mode, and what Enforce would refuse
 * (ADR-0039 Amendment 2, issue 4133). Shown in the change dialog and again to
 * the second person before they confirm. A rise to Enforce lists the
 * would-deny groups of the last 7 days with their reasons, so the person
 * decides on what would be refused, and acknowledges their number.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';

import {
  useCredentialGovernancePreflight,
  useCredentialGovernanceWouldDeny,
  type CredentialGovernancePreflight as Preflight,
  type GovernanceMode,
} from './api/credentialGovernanceApi';
import { checkLabel, reasonLabel, statusLabel, statusTone } from './credentialGovernanceCopy';

const STEM = 'credential-governance-preflight';

/** The count a rise to Enforce must acknowledge, or `undefined` when none is owed. */
export function owedAcknowledgement(preflight: Preflight | undefined): number | undefined {
  return preflight?.acknowledgement_required === true ? preflight.would_deny_count : undefined;
}

/** Whether the person has typed the number they owe. */
export function acknowledgedCount(preflight: Preflight | undefined, typed: string): number | undefined {
  const owed = owedAcknowledgement(preflight);
  return owed !== undefined && typed.trim() === String(owed) ? owed : undefined;
}

function Checks({ preflight }: { readonly preflight: Preflight }): ReactNode {
  return (
    <Stack component="ul" spacing={0.75} sx={{ listStyle: 'none', m: 0, p: 0 }} data-testid={`${STEM}-checks`}>
      {preflight.checks.map((check) => (
        <Box
          component="li"
          key={check.id}
          data-testid={`${STEM}-check-${check.id}`}
          data-status={check.status}
          sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}
        >
          <StatusChip variant="chip" tone={statusTone(check.status)} label={statusLabel(check.status)} />
          <Typography variant="bodyMedium" component="span">
            {checkLabel(check.id)}
            {check.count === undefined || check.count === null ? '' : `: ${check.count}`}
          </Typography>
          {check.blocking && check.status === 'fail' ? (
            <Typography variant="bodySmall" component="span" sx={{ color: 'role.textMuted' }}>
              {t('pages.admin.credentialGovernance.preflight.blocks', 'This blocks the change.')}
            </Typography>
          ) : null}
        </Box>
      ))}
    </Stack>
  );
}

/** What Enforce would refuse: the number to acknowledge, and the rows per reason. */
function WouldRefuse({ count }: { readonly count: number }): ReactNode {
  const list = useCredentialGovernanceWouldDeny(0, '');
  if (count === 0) {
    return (
      <Typography variant="bodyMedium" data-testid={`${STEM}-nothing-refused`}>
        {t(
          'pages.admin.credentialGovernance.preflight.nothing',
          'No run that Enforce would refuse was recorded in the last 7 days. This is no proof: see the note below.',
        )}
      </Typography>
    );
  }
  const reasons = Object.entries(list.data?.reason_count ?? {});
  return (
    <Stack spacing={1} data-testid={`${STEM}-would-refuse`}>
      <Typography variant="bodyMedium">
        {t(
          'pages.admin.credentialGovernance.preflight.wouldRefuse',
          'Enforce would refuse runs of {{count}} groups of agent version and toolkit seen in the last 7 days.',
          { count },
        )}
      </Typography>
      <Stack component="ul" spacing={0.25} sx={{ m: 0, pl: 2.5 }}>
        {reasons.map(([reason, groups]) => (
          <Typography key={reason} component="li" variant="bodySmall" data-testid={`${STEM}-reason-${reason}`}>
            {reasonLabel(reason)}: {groups}
          </Typography>
        ))}
      </Stack>
    </Stack>
  );
}

export interface CredentialGovernancePreflightProps {
  readonly target: GovernanceMode;
  /** The count the person typed to say they read what Enforce would refuse. */
  readonly acknowledged: string;
  readonly onAcknowledged: (value: string) => void;
}

export function CredentialGovernancePreflight({
  target,
  acknowledged,
  onAcknowledged,
}: CredentialGovernancePreflightProps): ReactNode {
  const query = useCredentialGovernancePreflight(target);
  const preflight = query.data;
  if (query.isLoading)
    return (
      <LinearProgress
        aria-label={t('pages.admin.credentialGovernance.preflight.title', 'Preflight')}
        data-testid={`${STEM}-loading`}
      />
    );
  if (query.error !== null || preflight === undefined) {
    return (
      <Alert severity="error" data-testid={`${STEM}-error`}>
        {serverErrorMessage(
          query.error,
          t('pages.admin.credentialGovernance.preflight.error', 'The preflight could not run.'),
        )}
      </Alert>
    );
  }
  const owed = owedAcknowledgement(preflight);
  return (
    <Stack spacing={1.5} data-testid={STEM}>
      <Typography variant="headingSmall" component="h3">
        {t('pages.admin.credentialGovernance.preflight.title', 'Preflight')}
      </Typography>
      <Checks preflight={preflight} />
      {preflight.blocked ? (
        <Alert severity="error" data-testid={`${STEM}-blocked`}>
          {t(
            'pages.admin.credentialGovernance.preflight.blocked',
            'A check fails, so this change cannot be made. Fix it and run the preflight again.',
          )}
        </Alert>
      ) : null}
      {target === 'enforce' ? (
        <>
          <Typography variant="headingSmall" component="h3">
            {t('pages.admin.credentialGovernance.preflight.refusedTitle', 'What Enforce would refuse')}
          </Typography>
          <WouldRefuse count={preflight.would_deny_count} />
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
            {t(
              'pages.admin.credentialGovernance.preflight.limits',
              'The list covers what is known when a run is admitted. It does not cover the operation and resource scope of each call, so Enforce can still refuse a call that Audit only did not report.',
            )}
          </Typography>
        </>
      ) : null}
      {owed === undefined ? null : (
        <TextField
          size="small"
          label={t(
            'pages.admin.credentialGovernance.preflight.acknowledge',
            'Type {{count}} to confirm that you read what Enforce would refuse',
            { count: owed },
          )}
          value={acknowledged}
          onChange={(event) => onAcknowledged(event.target.value)}
          error={acknowledged !== '' && acknowledged.trim() !== String(owed)}
          slotProps={{ htmlInput: { inputMode: 'numeric', 'data-testid': `${STEM}-acknowledge` } }}
        />
      )}
    </Stack>
  );
}

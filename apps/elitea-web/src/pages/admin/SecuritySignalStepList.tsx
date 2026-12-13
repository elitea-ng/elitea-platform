/**
 * A run's step list in the signal drawer (E5.4b, issue 2669): seq, kind,
 * and per side the status, digest and size, never content. The step the
 * signal references is marked. Read for a project member who reads
 * evidence there; the first page only.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';
import type { UseQueryResult } from '@tanstack/react-query';

import { t } from '@/shared/i18n';

import type { RunStep, RunStepPage } from './api/securitySignalTriageApi';
import { stepKindLabel } from './securitySignalTriageCopy';

type Side = RunStep['inputs'];

function sideText(side: Side): string {
  const digest = side.digest ? side.digest.slice(0, 12) : '—';
  return t('pages.admin.securitySignals.evidence.side', '{{status}}, {{size}} B, {{digest}}', { status: side.status, size: side.size, digest });
}

export interface SecuritySignalStepListProps {
  readonly steps: UseQueryResult<RunStepPage, Error>;
  /** The locator's step reference, "<step id>:<side>". */
  readonly referencedStep: string | undefined;
}

export function SecuritySignalStepList({ steps, referencedStep }: SecuritySignalStepListProps): ReactNode {
  if (steps.isPending) return <LinearProgress />;
  if (steps.data === undefined) {
    return (
      <Alert severity="error" data-testid="security-signal-steps-error">
        {t('pages.admin.securitySignals.evidence.stepsError', 'The run’s steps could not be read.')}
      </Alert>
    );
  }
  const referenced = referencedStep?.split(':')[0];
  const { steps: rows, more } = steps.data;
  const shown = rows.some((step) => step.step_id === referenced);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      <Box component="ol" sx={{ m: 0, pl: 2, display: 'flex', flexDirection: 'column', gap: 0.5 }} data-testid="security-signal-steps">
        {rows.map((step) => (
          <Box component="li" key={step.step_id} data-testid={`security-signal-step-${step.seq}`} data-referenced={step.step_id === referenced}>
            <Typography variant="bodySmall" component="span" sx={{ fontWeight: step.step_id === referenced ? 600 : undefined }}>
              {`#${step.seq} ${stepKindLabel(step.kind)} · ${step.name}`}
            </Typography>
            <Typography variant="bodySmall" component="span" sx={{ display: 'block', color: 'role.textMuted', overflowWrap: 'anywhere' }}>
              {t('pages.admin.securitySignals.evidence.sides', 'In: {{inputs}}. Out: {{outputs}}.', { inputs: sideText(step.inputs), outputs: sideText(step.outputs) })}
            </Typography>
          </Box>
        ))}
      </Box>
      {more ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-signal-steps-more">
          {shown
            ? t('pages.admin.securitySignals.evidence.moreSteps', 'The run has more steps than shown here.')
            : t('pages.admin.securitySignals.evidence.moreStepsReferenced', 'The run has more steps than shown here; the referenced step is among them.')}
        </Typography>
      ) : null}
    </Box>
  );
}

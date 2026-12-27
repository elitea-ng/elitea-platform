/**
 * The card of a plan the assistant made (ADR-0064 section 4): what the plan is,
 * its steps, what to take care of, until when it can be applied, and one
 * button to its own page. The panel never applies a plan; the plan stays
 * usable on its page for its own time, whether the panel is open or not.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Paper from '@mui/material/Paper';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { formatTimestamp } from '../auditFormat';
import type { PlanCardData } from './planOutput';

interface PlanCardProps {
  readonly plan: PlanCardData;
  /** Opens the page of the plan in this window. */
  readonly onReview: (planId: string) => void;
}

export function PlanCard({ plan, onReview }: PlanCardProps): ReactNode {
  return (
    <Paper
      variant="outlined"
      sx={{ padding: 2, display: 'flex', flexDirection: 'column', gap: 1.5 }}
      data-testid="assistant-plan-card"
    >
      <Typography variant="headingSmall" component="h3" sx={{ overflowWrap: 'anywhere' }}>
        {plan.title}
      </Typography>
      {plan.steps.length === 0 ? null : (
        <Box
          component="ol"
          sx={{ margin: 0, paddingInlineStart: 3 }}
          aria-label={t('pages.admin.assistant.plan.steps', 'Steps of the plan')}
        >
          {plan.steps.map((step, index) => (
            <Typography key={index} variant="bodyMedium" component="li" sx={{ overflowWrap: 'anywhere' }}>
              {step}
            </Typography>
          ))}
        </Box>
      )}
      {plan.warnings.map((warning) => (
        <Alert key={warning} severity="warning">
          {warning}
        </Alert>
      ))}
      {plan.expiresAt === null ? null : (
        <Typography variant="bodySmall" color="role.text" component="p" data-testid="assistant-plan-expires">
          {t(
            'pages.admin.assistant.plan.expires',
            'Open until {{time}} at the latest. Nothing changes until you apply it on its page.',
            {
              time: formatTimestamp(plan.expiresAt),
            },
          )}
        </Typography>
      )}
      <Box>
        <Button variant="elitea" color="primary" onClick={() => onReview(plan.id)} data-testid="assistant-plan-review">
          {t('pages.admin.assistant.plan.review', 'Review plan')}
        </Button>
      </Box>
    </Paper>
  );
}

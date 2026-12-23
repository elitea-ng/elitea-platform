/** The secrets the steps of an agent's plan wait for, each with its page (ADR-0064 section 6, issue 3824). */
import { Link as RouterLink } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { AgentPlan } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';

export function AgentPlanSlots({ plan }: { readonly plan: AgentPlan }) {
  if (plan.slots.length === 0) return null;
  return (
    <Stack spacing={1} component="section" data-testid="agent-plan-slots">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.agentPlan.slots', 'Secrets')}
      </Typography>
      {plan.slots.map((slot) => (
        <Box
          key={slot.step}
          sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, alignItems: 'center' }}
          data-testid={`agent-plan-slot-${String(slot.step)}`}
        >
          <Typography variant="bodyMedium">
            {t('pages.admin.agentPlan.slot', 'Step {{step}}: {{label}}', { step: slot.step + 1, label: slot.label })}
          </Typography>
          <StatusChip
            tone={slot.filled ? 'success' : 'warning'}
            label={slot.filled ? t('pages.admin.agentPlan.slot.set', 'Set') : t('pages.admin.agentPlan.slot.empty', 'Not set')}
          />
          {slot.filled ? (
            <Typography variant="bodySmall" color="role.text" sx={{ overflowWrap: 'anywhere' }}>
              {slot.fingerprint}
            </Typography>
          ) : null}
          <Link component={RouterLink} color="inherit" to={`/plans/${plan.id}/slots/${String(slot.step)}`}>
            {slot.filled ? t('pages.admin.agentPlan.slot.change', 'Change') : t('pages.admin.agentPlan.slot.enter', 'Enter the secret')}
          </Link>
        </Box>
      ))}
    </Stack>
  );
}

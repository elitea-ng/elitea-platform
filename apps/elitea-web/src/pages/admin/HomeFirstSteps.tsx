/**
 * "First steps" on Home (issue 4616): the pages a new installation needs, as
 * links, only for the pages the caller can change. "Hide" is remembered
 * in this browser for that person (`./adminFirstSteps`).
 */
import { useState, type ReactNode } from 'react';

import { Link as RouterLink } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { ConsoleItemLevel } from './adminConsoleAreas';
import { firstStepsFor, firstStepsHidden, hideFirstSteps } from './adminFirstSteps';

export function HomeFirstSteps({ itemLevel }: { readonly itemLevel: ConsoleItemLevel }): ReactNode {
  const [hidden, setHidden] = useState(firstStepsHidden);
  const steps = firstStepsFor(itemLevel);
  if (hidden || steps.length === 0) return null;
  return (
    <Box
      component="section"
      aria-labelledby="admin-home-first-steps-label"
      sx={{ display: 'flex', flexDirection: 'column', gap: '0.5rem', alignItems: 'flex-start' }}
      data-testid="admin-home-first-steps"
    >
      <Typography id="admin-home-first-steps-label" variant="headingMedium" component="h2" sx={{ margin: 0 }}>
        {t('pages.admin.home.firstSteps.title', 'First steps')}
      </Typography>
      <Box component="ol" sx={{ margin: 0, paddingInlineStart: '1.25rem', display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
        {steps.map((step) => (
          <li key={step.id}>
            <Link component={RouterLink} to={step.path} variant="bodyMedium" data-testid={`admin-home-first-step-${step.id}`}>
              {step.label}
            </Link>
          </li>
        ))}
      </Box>
      <Button
        size="small"
        onClick={() => {
          hideFirstSteps();
          setHidden(true);
        }}
        data-testid="admin-home-first-steps-hide"
      >
        {t('pages.admin.home.firstSteps.hide', 'Hide')}
      </Button>
    </Box>
  );
}

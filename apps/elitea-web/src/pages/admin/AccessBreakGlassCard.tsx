/**
 * Access > the card that links to Security > Break-glass (issue 4200).
 *
 * Break-glass has one home, `/security/break-glass`: the requests, the
 * reserved account and the sealed credentials. Access used to carry a tab of
 * its own for the account (ADR-0059 decision 5, R3.9c); it shows this link
 * card instead, never a second editor. Like the tab it replaces, it shows
 * only for a stated holder of `access.breakglass.manage`: the sealed
 * credential list is a security audit event on every read, so a caller the
 * document does not state is not pointed at it.
 */
import type { ReactNode } from 'react';

import { Link as RouterLink } from '@tanstack/react-router';

import Button from '@mui/material/Button';
import Paper from '@mui/material/Paper';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { BREAK_GLASS_ACTION, useConsoleActionAccess } from './breakGlassPermissions';

export function AccessBreakGlassCard(): ReactNode {
  const { holds } = useConsoleActionAccess();
  if (!holds(BREAK_GLASS_ACTION.manage)) return null;
  return (
    <Paper
      variant="outlined"
      sx={{ padding: 2, display: 'flex', flexDirection: 'column', gap: 1, alignItems: 'flex-start' }}
      data-testid="admin-access-break-glass-card"
    >
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.access.breakGlassCard.title', 'Break-glass account')}
      </Typography>
      <Typography variant="bodySmall" color="role.text">
        {t(
          'pages.admin.access.breakGlassCard.body',
          'The reserved account, its sealed credentials and the policy of break-glass elevations are on Security > Break-glass.',
        )}
      </Typography>
      <Button
        component={RouterLink}
        to="/security/break-glass"
        size="small"
        variant="elitea"
        color="primary"
        data-testid="admin-access-break-glass-link"
      >
        {t('pages.admin.access.breakGlassCard.open', 'Open Break-glass')}
      </Button>
    </Paper>
  );
}

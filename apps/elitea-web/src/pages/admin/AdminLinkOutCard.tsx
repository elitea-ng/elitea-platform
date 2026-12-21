/**
 * The one card a Configuration section shows when its editor lives on a page
 * of its own (ADR-0059 decision 6; #4201): what the page is, and a button to
 * open it. A section never carries a second editor beside the page that owns
 * it, so the identity, client, gateway, service descriptor, E-mail and
 * Branding sections all render this card and nothing else.
 *
 * `reachable` is whether the caller's console document opens the page. When
 * it does not, the card says so instead of offering a link that would answer
 * with an access-denied page.
 */
import { Link } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

export type AdminLinkTarget =
  | '/identity-providers'
  | '/client-applications'
  | '/models/providers'
  | '/governance'
  | '/service-descriptors'
  | '/email'
  | '/branding'
  | '/security/break-glass';

export interface AdminLinkOutCardProps {
  /** The page's name, as the console's navigation spells it. */
  readonly page: string;
  readonly to: AdminLinkTarget;
  readonly reachable: boolean;
}

export function AdminLinkOutCard({ page, to, reachable }: AdminLinkOutCardProps) {
  return (
    <Box
      data-testid="admin-configuration-moved"
      sx={(theme) => ({
        display: 'flex',
        flexDirection: 'column',
        gap: 1.5,
        padding: 2,
        border: `0.0625rem solid ${theme.vars.palette.border.lines}`,
        borderRadius: theme.vars.shape.radiusMd,
        maxWidth: '36rem',
      })}
    >
      <Typography variant="bodyMedium" sx={{ color: 'role.textMuted' }}>
        {t('pages.admin.configuration.moved.body', 'These settings have a page of their own: {{page}}.', { page })}
      </Typography>
      {reachable ? null : (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="admin-configuration-moved-closed">
          {t('pages.admin.configuration.moved.closed', 'Your roles do not open {{page}}.', { page })}
        </Typography>
      )}
      <Box hidden={!reachable}>
        <Button
          component={Link}
          to={to}
          size="small"
          variant="elitea"
          color="primary"
          data-testid="admin-configuration-moved-link"
        >
          {t('pages.admin.configuration.moved.open', 'Open {{page}}', { page })}
        </Button>
      </Box>
    </Box>
  );
}

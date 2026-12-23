/**
 * The work views on Home (ADR-0059, work views): one card per view the
 * capability document opens something in, with one line of text and the
 * number of pages the person can open there. A card opens the page last used
 * in that view, else its first page. A view is a label on pages, not a mode:
 * the card changes nothing but the page that opens.
 */
import type { ReactNode } from 'react';

import { Link as RouterLink } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { workViewTarget } from './AdminNavViews';
import type { OpenWorkView } from './adminWorkViews';

const cardSx = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: '0.5rem',
  padding: '1rem',
  borderRadius: theme.vars.shape.radiusMd,
  border: `0.0625rem solid ${theme.vars.palette.border.lines}`,
  background: theme.vars.palette.background.secondary,
});

const gridSx = {
  display: 'grid',
  gridTemplateColumns: 'repeat(auto-fill, minmax(16rem, 1fr))',
  gap: '1rem',
  margin: 0,
  padding: 0,
  listStyle: 'none',
} as const;

function ViewCard({ view }: { readonly view: OpenWorkView }): ReactNode {
  const headingId = `admin-home-view-label-${view.id}`;
  const target = workViewTarget(view);
  return (
    <Box component="li" sx={cardSx} data-testid={`admin-home-view-${view.id}`} data-pages={view.items.length}>
      <Typography id={headingId} variant="headingSmall" component="h3" sx={{ margin: 0 }}>
        <Link component={RouterLink} to={target?.path ?? '/'} data-testid={`admin-home-view-link-${view.id}`} underline="hover" color="inherit">
          {view.label}
        </Link>
      </Typography>
      <Typography variant="bodyMedium" component="p" sx={(theme: Theme) => ({ color: theme.vars.palette.text.secondary, margin: 0 })}>
        {view.line}
      </Typography>
      <Typography variant="bodySmall" component="p" sx={(theme: Theme) => ({ color: theme.vars.palette.text.metrics, margin: 0 })}>
        {t('pages.admin.home.view.pages', '{{count}} pages', { count: view.items.length })}
      </Typography>
    </Box>
  );
}

export function HomeViews({ views }: { readonly views: readonly OpenWorkView[] }): ReactNode {
  if (views.length === 0) return null;
  return (
    <Box component="section" aria-labelledby="admin-home-views-label" sx={{ display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
      <Typography id="admin-home-views-label" variant="headingMedium" component="h2" sx={{ margin: 0 }}>
        {t('pages.admin.nav.views', 'Work views')}
      </Typography>
      <Box component="ul" sx={gridSx} data-testid="admin-home-views">
        {views.map((view) => (
          <ViewCard key={view.id} view={view} />
        ))}
      </Box>
    </Box>
  );
}

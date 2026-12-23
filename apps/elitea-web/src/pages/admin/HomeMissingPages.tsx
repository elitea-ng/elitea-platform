/**
 * The "Some pages need another role" line of Home (issue 4616): the answer to
 * "why can I not see X?". A missing page cannot be told from a broken one
 * without it.
 *
 * It gives the number of missing pages and lists them by work view, folded until
 * the person opens it. It names no person: it links to Access when the
 * document opens it, and shows the deployment's support contact when not.
 * When Kill switch is among the missing pages it says whom to ask to stop an
 * agent.
 */
import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { AdminAccessLink } from './AdminAccessLink';
import { AdminSupportContact } from './AdminItemAccessDenied';
import type { AdminConsoleNavArea } from './adminConsoleAreas';
import { ADMIN_ITEM } from './adminItemIds';
import { missingPageCount, missingPagesByView } from './adminMissingPages';

const mutedSx = (theme: Theme) => ({ color: theme.vars.palette.text.secondary, margin: 0 });

export function HomeMissingPages({ areas }: { readonly areas: readonly AdminConsoleNavArea[] }): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const missing = missingPagesByView(areas);
  const count = missingPageCount(missing);
  if (count === 0) return null;
  const opensAccess = areas.some((area) => area.items.some((entry) => entry.id === ADMIN_ITEM.access));
  const killSwitchMissing = missing.some((view) => view.pages.some((page) => page.id === ADMIN_ITEM.killSwitch));
  return (
    <Box
      component="section"
      aria-labelledby="admin-home-missing-label"
      sx={{ display: 'flex', flexDirection: 'column', gap: '0.5rem', alignItems: 'flex-start' }}
      data-testid="admin-home-missing"
      data-count={count}
    >
      <Typography id="admin-home-missing-label" variant="headingSmall" component="h2" sx={{ margin: 0 }}>
        {t('pages.admin.home.missing.title', 'Some pages need another role ({{count}})', { count })}
      </Typography>
      <Typography variant="bodyMedium" component="p" sx={mutedSx}>
        {t('pages.admin.home.missing.explain', 'Your roles do not open these pages. To use one, ask for a role that opens it.')}
      </Typography>
      <Button
        size="small"
        aria-expanded={expanded}
        aria-controls="admin-home-missing-list"
        onClick={() => setExpanded((open) => !open)}
        data-testid="admin-home-missing-toggle"
      >
        {expanded ? t('pages.admin.home.missing.hide', 'Hide the pages') : t('pages.admin.home.missing.show', 'Show the pages')}
      </Button>
      <Box id="admin-home-missing-list" hidden={!expanded} data-testid="admin-home-missing-list">
        {missing.map((view) => (
          <Typography key={view.id} variant="bodyMedium" component="p" sx={{ margin: 0 }} data-testid={`admin-home-missing-${view.id}`}>
            <strong>{view.label}:</strong> {view.pages.map((page) => page.label).join(', ')}
          </Typography>
        ))}
      </Box>
      {killSwitchMissing ? (
        <Typography variant="bodyMedium" component="p" sx={mutedSx} data-testid="admin-home-missing-kill-switch">
          {t('pages.admin.home.missing.killSwitch', 'To stop an agent, ask an administrator who can open {{page}}.', {
            page: t('pages.admin.nav.killSwitch', 'Kill switch'),
          })}
        </Typography>
      ) : null}
      {opensAccess ? (
        <AdminAccessLink />
      ) : (
        <AdminSupportContact
          lead={t('pages.admin.noAccess.askSupport', 'To ask for administration access, contact your IT support:')}
          fallback={t(
            'pages.admin.noAccess.askFallback',
            'To ask for administration access, contact the people who manage this deployment.',
          )}
        />
      )}
    </Box>
  );
}

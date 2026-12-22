/**
 * What the Web Search section says about provider keys (#4199): the section
 * holds the policy and has no key field, so it points at the panel that does.
 * When the caller's roles do not open that page the sentence stays, without a
 * link that would answer with an access-denied page.
 */
import type { ReactNode } from 'react';

import { Link } from '@tanstack/react-router';

import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { ADMIN_ITEM } from './adminItemIds';
import { useAdminItemAccess } from './adminWriteAccess';

export function ConfigurationWebSearchLink(): ReactNode {
  const reachable = useAdminItemAccess(ADMIN_ITEM.providersModels) !== 'none';
  const page = t('pages.admin.webProviders.pageName', 'Search and web providers');
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="admin-web-search-keys-note">
      {t('pages.admin.webProviders.configNote', 'Provider keys are not set here. They are set under Models and spend, Providers and models:')}{' '}
      {reachable ? (
        <Button size="small" component={Link} to="/models/web-providers" data-testid="admin-web-search-keys-link">
          {page}
        </Button>
      ) : (
        page
      )}
    </Typography>
  );
}

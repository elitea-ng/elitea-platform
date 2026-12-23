/**
 * The line under the Configuration title that says where the agent rules are
 * (issue 4617): they have one home, the Agent rules page, so Configuration
 * lists none of them and links there. When the caller's roles do not open
 * that page the sentence stays, without a link that would be refused.
 */
import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { AdminPageLink } from './AdminPageLink';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminItemAccess } from './adminWriteAccess';

export function ConfigurationAgentRulesLink(): ReactNode {
  const level = useAdminItemAccess(ADMIN_ITEM.agentPolicies);
  const page = t('pages.admin.nav.agentPolicies', 'Agent rules');
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="admin-configuration-agent-rules-note">
      {t('pages.admin.configuration.agentRulesNote', 'The rules for agents are not set here. They are on the page:')}{' '}
      {level === 'none' ? (
        page
      ) : (
        <AdminPageLink to="/agent-policies" testId="admin-configuration-agent-rules-link">
          {page}
        </AdminPageLink>
      )}
    </Typography>
  );
}

/**
 * Admin › Agent policies (#4201, story E of the console redesign #4196).
 *
 * The small agent controls used to be fifteen-odd rows of the Configuration
 * list, most of them one to three fields each. They are one page now, under
 * four headings, each with ONE Save for the group.
 *
 * What did not move: a section keeps its id, its keys, its storage and its
 * permission pair (ADR-0059 personas). The server lists a section for a caller
 * only when the caller may read it, so a persona that reads two of the
 * sections sees two blocks, and a group with none of the caller's sections is
 * not drawn. What moved is placement, and the server declares it: a section
 * tagged `page: "agent_policies"` with a `group` lands here, so the client
 * holds no list of section ids. A section whose group this build has no
 * heading for is listed under "Other policies" rather than dropped.
 */
import { useEffect, useMemo, useRef, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { AgentPolicyGroup } from './AgentPolicyGroup';
import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { useAdminDeepLink } from './adminDeepLink';
import { ADMIN_ITEM } from './adminItemIds';
import {
  ADMIN_CONFIG_PAGE_AGENT_POLICIES,
  configFailureReason,
  useAdminConfigSections,
  type AdminConfigSection,
} from './api/adminConfigurationApi';

const OTHER_GROUP = 'other';

/** The headings, in page order, with the server's group word each answers to. */
function groupHeadings(): readonly { readonly id: string; readonly label: string }[] {
  return [
    { id: 'limits', label: t('pages.admin.agentPolicies.group.limits', 'Limits and delegation') },
    { id: 'approvals', label: t('pages.admin.agentPolicies.group.approvals', 'Approvals and notices') },
    { id: 'content', label: t('pages.admin.agentPolicies.group.content', 'Instructions and lifecycle') },
    { id: 'runtime', label: t('pages.admin.agentPolicies.group.runtime', 'Runtime and connectors') },
    { id: OTHER_GROUP, label: t('pages.admin.agentPolicies.group.other', 'Other policies') },
  ];
}

/** The page's sections under their headings, in the server's order; empty groups are dropped. */
export function groupPolicySections(
  sections: readonly AdminConfigSection[],
): readonly { readonly id: string; readonly label: string; readonly sections: readonly AdminConfigSection[] }[] {
  const headings = groupHeadings();
  const known = new Set(headings.map((heading) => heading.id));
  const groupOf = (section: AdminConfigSection): string =>
    section.group !== undefined && known.has(section.group) ? section.group : OTHER_GROUP;
  return headings
    .map((heading) => ({ ...heading, sections: sections.filter((section) => groupOf(section) === heading.id) }))
    .filter((group) => group.sections.length > 0);
}

export function AdminAgentPolicies() {
  return (
    <AdminWritable itemId={ADMIN_ITEM.agentPolicies}>
      <AgentPoliciesPage />
    </AdminWritable>
  );
}

function AgentPoliciesPage() {
  const query = useAdminConfigSections();
  const sections = useMemo(
    () => (query.data ?? []).filter((section) => section.page === ADMIN_CONFIG_PAGE_AGENT_POLICIES),
    [query.data],
  );
  const groups = useMemo(() => groupPolicySections(sections), [sections]);
  // A hit of the command palette scrolls to its section (issue 4202), once the list is drawn.
  const [anchor, setAnchor] = useState('');
  useAdminDeepLink(({ hash }) => setAnchor(hash));
  // Once per link: a refetch that redraws the groups must not pull the page back mid-edit.
  const scrolledTo = useRef('');
  useEffect(() => {
    if (anchor === '' || groups.length === 0 || scrolledTo.current === anchor) return;
    scrolledTo.current = anchor;
    document.getElementById(`admin-agent-policy-${anchor}`)?.scrollIntoView({ block: 'start' });
  }, [anchor, groups]);
  const failure = query.error == null ? undefined : (configFailureReason(query.error) ?? 'load');

  return (
    <DrawerPage sx={{ paddingY: 2, paddingX: 3, gap: 1.5 }}>
      <Typography variant="headingLarge" component="h1">
        {t('pages.admin.agentPolicies.title', 'Agent policies')}
      </Typography>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t(
          'pages.admin.agentPolicies.subtitle',
          'The limits, approvals, notices and connectors that govern every agent on the platform. Each group saves on its own.',
        )}
      </Typography>
      <AdminViewOnlyNotice />
      {query.isLoading ? <LinearProgress /> : null}
      {failure === undefined ? null : (
        <Alert severity="warning" data-testid="admin-agent-policies-sections-error">
          {failure === 'load'
            ? t('pages.admin.agentPolicies.error.sections', 'Failed to load the agent policies.')
            : failure}
        </Alert>
      )}
      {!query.isLoading && failure === undefined && groups.length === 0 ? (
        <Typography variant="bodyMedium" sx={{ color: 'role.textMuted' }} data-testid="admin-agent-policies-empty">
          {t('pages.admin.agentPolicies.empty', 'Your roles open none of the agent policies.')}
        </Typography>
      ) : null}
      <Box sx={{ display: 'flex', flexDirection: 'column', gap: 3, maxWidth: '52rem' }}>
        {groups.map((group) => (
          <AgentPolicyGroup key={group.id} id={group.id} label={group.label} sections={group.sections} />
        ))}
      </Box>
    </DrawerPage>
  );
}

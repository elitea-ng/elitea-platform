/**
 * Admin › Agent rules (#4201, #4788).
 *
 * The rules that govern every agent: limits, approvals, notices, connectors,
 * guardrails and the publishing rules. Under four headings, each section is the
 * shared form (`ConfigSectionView`) with its own Save and Discard.
 *
 * What did not move: a section keeps its id, its keys, its storage and its
 * permission pair. The server lists a section for a caller only when the
 * caller may read it, and each carries the caller's `level`. Placement is
 * `configurationPlacement.ts` plus the server's `page: "agent_policies"` tag. A
 * section whose group this build has no heading for is listed under "Other
 * rules" rather than dropped.
 */
import { useEffect, useMemo, useRef, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { ConfigSectionEditor } from './ConfigSectionEditor';
import { useAdminDeepLink } from './adminDeepLink';
import { sectionsAt } from './configurationPlacement';
import {
  configFailureReason,
  useAdminConfigSections,
  type AdminConfigSection,
} from './api/adminConfigurationApi';

const OTHER_GROUP = 'other';

/** The heading of the sections that joined this page without a server group. */
const GROUP_OF_MOVED: Readonly<Record<string, string>> = {
  guardrails: 'runtime',
  agent_publishing: 'content',
  skill_publishing: 'content',
};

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
  const groupOf = (section: AdminConfigSection): string => {
    const word = section.group ?? GROUP_OF_MOVED[section.id];
    return word !== undefined && known.has(word) ? word : OTHER_GROUP;
  };
  return headings
    .map((heading) => ({ ...heading, sections: sections.filter((section) => groupOf(section) === heading.id) }))
    .filter((group) => group.sections.length > 0);
}

export function AdminAgentPolicies() {
  const query = useAdminConfigSections();
  const sections = useMemo(() => sectionsAt(query.data ?? [], 'agent-rules'), [query.data]);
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
        {t('pages.admin.agentPolicies.title', 'Agent rules')}
      </Typography>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t(
          'pages.admin.agentPolicies.subtitleRules',
          'The rules that govern every agent on the platform. Each one saves on its own.',
        )}
      </Typography>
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
      <Box sx={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
        {groups.map((group) => (
          <Box
            key={group.id}
            component="section"
            aria-labelledby={`admin-agent-policies-group-${group.id}`}
            data-testid={`admin-agent-policies-group-${group.id}`}
            sx={{ display: 'flex', flexDirection: 'column', gap: 4 }}
          >
            <Typography id={`admin-agent-policies-group-${group.id}`} variant="headingMedium" component="h2">
              {group.label}
            </Typography>
            {group.sections.map((section) => (
              <ConfigSectionEditor key={section.id} section={section} heading="h3" />
            ))}
          </Box>
        ))}
      </Box>
    </DrawerPage>
  );
}

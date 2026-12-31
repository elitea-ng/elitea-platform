/**
 * Console › Agent rules (#4201, #4788).
 *
 * The rules that govern every agent: limits, approvals, instructions and
 * publishing, toolkits and runtime. One tab for each server group, the chosen
 * tab in the address (`?tab=`), and in a tab each section is the shared form
 * (`ConfigSectionView`) with its own Save and Discard, which show only while
 * that section has changes. A tab holds about six sections at most.
 *
 * What did not move: a section keeps its id, its keys, its storage and its
 * permission pair. The server lists a section for a caller only when the
 * caller may read it, and each carries the caller's `level`. Placement is
 * `configurationPlacement.ts` plus the server's `page: "agent_policies"` tag. A
 * section whose group this build has no tab for is listed under "Other"
 * rather than dropped. A link to a section (`#id`, from the palette or an old
 * Configuration address) opens the tab that holds it.
 */
import { useEffect, useMemo, useRef, useState } from 'react';

import { useNavigate, useSearch } from '@tanstack/react-router';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Tab from '@mui/material/Tab';
import Tabs from '@mui/material/Tabs';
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
  circuit_breaker: 'limits',
  chat_discovery: 'approvals',
  agent_publishing: 'content',
  skill_publishing: 'content',
};

/** The headings, in page order, with the server's group word each answers to. */
function groupHeadings(): readonly { readonly id: string; readonly label: string }[] {
  return [
    { id: 'limits', label: t('pages.admin.agentPolicies.group.limits', 'Limits') },
    { id: 'approvals', label: t('pages.admin.agentPolicies.group.approvals', 'Approvals') },
    { id: 'content', label: t('pages.admin.agentPolicies.group.content', 'Publishing and instructions') },
    { id: 'runtime', label: t('pages.admin.agentPolicies.group.runtime', 'Toolkits and runtime') },
    { id: OTHER_GROUP, label: t('pages.admin.agentPolicies.group.other', 'Other') },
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

/** The group of a section, as the tabs know it. */
function groupIdOf(section: AdminConfigSection, known: ReadonlySet<string>): string {
  const word = section.group ?? GROUP_OF_MOVED[section.id];
  return word !== undefined && known.has(word) ? word : OTHER_GROUP;
}

/**
 * Scrolls to a section and keeps it there while the sections above it fill in
 * their values and grow (they load one by one), until the person scrolls or
 * three seconds have passed. Returns the stop.
 */
function keepInView(id: string): () => void {
  let stopped = false;
  const reveal = (): void => {
    if (stopped) return;
    document.getElementById(id)?.scrollIntoView?.({ block: 'start' });
  };
  reveal();
  const body = document.getElementById(id)?.parentElement;
  if (body === null || body === undefined || typeof ResizeObserver === 'undefined') return () => undefined;
  const observer = new ResizeObserver(reveal);
  observer.observe(body);
  const stop = (): void => {
    stopped = true;
    observer.disconnect();
    window.clearTimeout(timer);
    for (const type of ['wheel', 'touchstart', 'keydown', 'pointerdown']) window.removeEventListener(type, stop, true);
  };
  const timer = window.setTimeout(stop, 3000);
  for (const type of ['wheel', 'touchstart', 'keydown', 'pointerdown']) window.addEventListener(type, stop, { capture: true, once: true });
  return stop;
}

type PolicyGroups = ReturnType<typeof groupPolicySections>;

/** The tab that is open: the one a link names, else the one in the address, else the first. */
function useOpenTab(sections: readonly AdminConfigSection[], groups: PolicyGroups) {
  const search: { readonly tab?: unknown } = useSearch({ strict: false });
  // A link to a section (`#id`) opens its tab, and scrolls to it once drawn (issue 4202).
  const [anchor, setAnchor] = useState('');
  useAdminDeepLink(({ hash }) => setAnchor(hash));
  const anchorGroup = useMemo(() => {
    const known = new Set(groups.map((group) => group.id));
    const target = sections.find((section) => section.id === anchor);
    return target === undefined ? undefined : groupIdOf(target, known);
  }, [anchor, groups, sections]);
  const selected =
    groups.find((group) => group.id === anchorGroup) ?? groups.find((group) => group.id === search.tab) ?? groups[0];
  // Once per link: a refetch that redraws the tab must not pull the page back mid-edit.
  const scrolledTo = useRef('');
  const shown = selected?.id ?? '';
  useEffect(() => {
    if (anchor === '' || anchorGroup !== shown || scrolledTo.current === anchor) return;
    scrolledTo.current = anchor;
    return keepInView(`admin-section-${anchor}`);
  }, [anchor, anchorGroup, shown]);
  return { selected, clearAnchor: () => setAnchor('') };
}

export function AdminAgentPolicies() {
  const query = useAdminConfigSections();
  const sections = useMemo(() => sectionsAt(query.data ?? [], 'agent-rules'), [query.data]);
  const groups = useMemo(() => groupPolicySections(sections), [sections]);
  const navigate = useNavigate();
  const { selected, clearAnchor } = useOpenTab(sections, groups);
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
      {selected === undefined ? null : (
        <>
          <Tabs
            value={selected.id}
            onChange={(_event, next: string) => {
              clearAnchor();
              void navigate({ to: '/agent-policies' as never, search: { tab: next } as never });
            }}
            variant="scrollable"
            aria-label={t('pages.admin.agentPolicies.title', 'Agent rules')}
            data-testid="admin-agent-policies-tabs"
            sx={{ minHeight: '2.5rem', flexShrink: 0 }}
          >
            {groups.map((group) => (
              <Tab
                key={group.id}
                value={group.id}
                label={group.label}
                data-testid={`admin-agent-policies-tab-${group.id}`}
                sx={{ textTransform: 'none', minHeight: '2.5rem' }}
              />
            ))}
          </Tabs>
          <Box
            role="tabpanel"
            data-testid={`admin-agent-policies-group-${selected.id}`}
            sx={{ display: 'flex', flexDirection: 'column', gap: 4 }}
          >
            {selected.sections.map((section) => (
              <ConfigSectionEditor key={section.id} section={section} />
            ))}
          </Box>
        </>
      )}
    </DrawerPage>
  );
}

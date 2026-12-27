/**
 * The tab strips of a console item that spans more than one page (ADR-0059
 * decision 6). Each page keeps its own path, and the strip above it links
 * the item's pages, so the one navigation item reaches all of them:
 *
 *  - "Schedules and tasks" (R3.2, issue 2532): `/schedules` (the recurring
 *    routines) and `/tasks` (what is running now);
 *  - Usage (R3.5a, issue 2535): `/models/usage` and the gateway's Status,
 *    `/models/status`, which decision 6 gives no item of its own;
 *  - "Budgets and alerts" (R3.5a): `/budgets` and `/budgets/alerts`;
 *  - Providers and models (issue 4199): the LLM providers and the platform
 *    keys of the web search providers;
 *  - Credentials (issue 4200): the inventory and the permission trimming;
 *  - Audit (issue 4200): the audit trail and the access history;
 *  - Agent registry (issue 4133): the registry and the governed agent
 *    records, agent identities, grants and mandates.
 *
 * A tab that names a document item (`itemId`) is gated by that item alone: it
 * is left out of the strip for a caller whose document does not open it.
 *
 * `./AdminConsoleOutlet` mounts the strip.
 */
import { createContext, useContext, useLayoutEffect, type ReactNode } from 'react';

import { Link } from '@tanstack/react-router';

import Tab from '@mui/material/Tab';
import Tabs from '@mui/material/Tabs';

import { t } from '@/shared/i18n';

import type { ConsoleItemLevel } from './adminConsoleAreas';

interface ItemTab {
  /** The route id the tab opens. */
  readonly path: string;
  /** The tab's test id suffix. */
  readonly key: string;
  readonly label: () => string;
  /** The document item that opens this tab, when the strip's tabs are gated one by one. */
  readonly itemId?: string;
}

export interface ItemTabStrip {
  /** The test id stem: `admin-<id>-tabs`, `admin-<id>-tab-<key>`. */
  readonly id: string;
  readonly label: () => string;
  readonly tabs: readonly ItemTab[];
}

const ITEM_TAB_STRIPS: readonly ItemTabStrip[] = [
  {
    id: 'toolkits',
    label: () => t('pages.admin.nav.toolkitTypes', 'Toolkits'),
    tabs: [
      { path: '/toolkits', key: 'types', itemId: 'toolkits', label: () => t('pages.admin.toolkitSettings.tab.types', 'Toolkits') },
      {
        path: '/toolkits/settings',
        key: 'settings',
        itemId: 'home:toolkits',
        label: () => t('pages.admin.toolkitSettings.tab.settings', 'Settings'),
      },
    ],
  },
  {
    id: 'schedules-tasks',
    label: () => t('pages.admin.console.item.schedules-tasks', 'Schedules and tasks'),
    tabs: [
      { path: '/schedules', key: 'schedules', label: () => t('pages.admin.schedulesTasks.tab.schedules', 'Schedules') },
      { path: '/tasks', key: 'tasks', label: () => t('pages.admin.nav.tasks', 'Tasks') },
    ],
  },
  {
    id: 'providers-models',
    label: () => t('pages.admin.console.item.providers-models', 'Providers and models'),
    tabs: [
      {
        path: '/models/providers',
        key: 'llm',
        itemId: 'providers-models',
        label: () => t('pages.admin.providersModels.tab.llm', 'LLM providers and models'),
      },
      {
        path: '/models/web-providers',
        key: 'web',
        itemId: 'any:providers-models+home:providers-web',
        label: () => t('pages.admin.providersModels.tab.web', 'Search and web providers'),
      },
    ],
  },
  {
    id: 'usage',
    label: () => t('pages.admin.console.item.usage', 'Usage'),
    tabs: [
      { path: '/models/usage', key: 'usage', label: () => t('pages.admin.llmProxy.tab.usage', 'Usage') },
      { path: '/models/status', key: 'status', label: () => t('pages.admin.llmProxy.tab.status', 'Status') },
    ],
  },
  {
    id: 'budgets-alerts',
    label: () => t('pages.admin.console.item.budgets-alerts', 'Budgets and alerts'),
    tabs: [
      { path: '/budgets', key: 'budgets', label: () => t('pages.admin.nav.budgets', 'Budgets') },
      { path: '/budgets/alerts', key: 'alerts', label: () => t('pages.admin.llmProxy.tab.alerts', 'Budget alerts') },
    ],
  },
  {
    id: 'credentials',
    label: () => t('pages.admin.console.item.credentials', 'Agent credentials'),
    tabs: [
      {
        path: '/credential-inventory',
        key: 'inventory',
        itemId: 'credential-inventory',
        label: () => t('pages.admin.nav.credentialInventory', 'Credential inventory'),
      },
      {
        path: '/permission-trimming',
        key: 'trimming',
        itemId: 'permission-trimming',
        label: () => t('pages.admin.nav.permissionTrimming', 'Permission trimming'),
      },
    ],
  },
  {
    id: 'audit',
    label: () => t('pages.admin.console.item.audit', 'Audit'),
    tabs: [
      { path: '/audit', key: 'trail', itemId: 'audit-trail', label: () => t('pages.admin.nav.audit', 'Audit Trail') },
      {
        path: '/security/access-history',
        key: 'history',
        itemId: 'access-history',
        label: () => t('pages.admin.console.item.access-history', 'Access history'),
      },
    ],
  },
  {
    id: 'agents',
    label: () => t('pages.admin.nav.agentRegistry', 'Agent registry'),
    tabs: [
      { path: '/agent-registry', key: 'registry', label: () => t('pages.admin.nav.agentRegistry', 'Agent registry') },
      {
        path: '/agent-governance',
        key: 'overview',
        label: () => t('pages.admin.nav.agentGovernanceOverview', 'Overview'),
      },
      {
        path: '/agent-identities',
        key: 'identities',
        label: () => t('pages.admin.nav.agentIdentities', 'Agent identities'),
      },
      { path: '/credential-grants', key: 'grants', label: () => t('pages.admin.nav.credentialGrants', 'Grants') },
      { path: '/agent-mandates', key: 'mandates', label: () => t('pages.admin.nav.agentMandates', 'Mandates') },
    ],
  },
];

/** Every strip, for the command palette's tab entries (issue 4202). */
export function itemTabStrips(): readonly ItemTabStrip[] {
  return ITEM_TAB_STRIPS;
}

/** The strip of the matched leaf route, when its item spans pages. */
export function itemTabStripFor(leaf: string | undefined): ItemTabStrip | undefined {
  return ITEM_TAB_STRIPS.find((strip) => strip.tabs.some((tab) => tab.path === leaf));
}

/**
 * Where the strip stands. By default the outlet draws it above the page; a page
 * that draws its own title claims the strip with `useItemTabs()` and puts it
 * where the rule says: title, description, tabs, content.
 */
interface ItemTabsSlot {
  readonly claimed: boolean;
  readonly setClaimed: (claimed: boolean) => void;
  readonly strip: ReactNode;
}

export const ItemTabsSlotContext = createContext<ItemTabsSlot | null>(null);

/**
 * The item's tab strip, for a page to draw under its title and description;
 * nothing until the page has claimed it (the outlet draws it meanwhile), and
 * nothing on a page that has no strip.
 */
export function useItemTabs(): ReactNode {
  const slot = useContext(ItemTabsSlotContext);
  const setClaimed = slot?.setClaimed;
  useLayoutEffect(() => {
    if (setClaimed === undefined) return;
    setClaimed(true);
    return () => setClaimed(false);
  }, [setClaimed]);
  return slot?.claimed === true ? slot.strip : null;
}

/** The strip where it stands in a page: place it under the title and description. */
export function ItemTabsHere(): ReactNode {
  return useItemTabs();
}

export interface AdminItemTabsProps {
  readonly strip: ItemTabStrip;
  /** The matched leaf route: the selected tab. */
  readonly current: string;
  /** The document's answer per item: a tab whose item does not open is left out. */
  readonly itemLevel?: ConsoleItemLevel;
  /** Padding at the edge of a strip the outlet draws above the page; none inside a page's own frame. */
  readonly inset?: boolean;
}

const tabSx = { textTransform: 'none', minHeight: '2.5rem' } as const;

function shownTabs(strip: ItemTabStrip, itemLevel: ConsoleItemLevel | undefined): readonly ItemTab[] {
  if (itemLevel === undefined) return strip.tabs;
  return strip.tabs.filter((tab) => tab.itemId === undefined || itemLevel(tab.itemId) !== null);
}

export function AdminItemTabs({ strip, current, itemLevel, inset = true }: AdminItemTabsProps): ReactNode {
  return (
    <Tabs
      value={current}
      aria-label={strip.label()}
      data-testid={`admin-${strip.id}-tabs`}
      sx={{ minHeight: '2.5rem', flexShrink: 0, ...(inset ? { paddingInline: '1.5rem' } : {}) }}
    >
      {shownTabs(strip, itemLevel).map((tab) => (
        <Tab
          key={tab.path}
          component={Link}
          to={tab.path}
          value={tab.path}
          label={tab.label()}
          data-testid={`admin-${strip.id}-tab-${tab.key}`}
          sx={tabSx}
        />
      ))}
    </Tabs>
  );
}

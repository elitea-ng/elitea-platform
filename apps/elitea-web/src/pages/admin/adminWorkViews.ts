/**
 * The console's five work views (ADR-0059, work views).
 *
 * A work view is a label on pages, named by the job a person is doing. It is
 * not a role, not a mode and not a permission: the capability document alone
 * decides which pages a person may open (`./adminConsoleAreas.ts`), and the view
 * only decides which of those the menu lists at one time. The address of a page
 * gives its view, so a link, a bookmark or an e-mail link shows the right menu.
 *
 * This is the one table that gives every page a view. The page ids are the
 * server's, the same ones as in the table of pages. `adminWorkViews.test.ts`
 * fails when a page of that table has no view, or has two.
 */
import GroupsOutlinedIcon from '@mui/icons-material/GroupsOutlined';
import MemoryOutlinedIcon from '@mui/icons-material/MemoryOutlined';
import SettingsApplicationsOutlinedIcon from '@mui/icons-material/SettingsApplicationsOutlined';
import ShieldOutlinedIcon from '@mui/icons-material/ShieldOutlined';
import SmartToyOutlinedIcon from '@mui/icons-material/SmartToyOutlined';

import type { ComponentType } from 'react';

import type { SvgIconProps } from '@mui/material/SvgIcon';

import { t } from '@/shared/i18n';

import type { AdminConsoleNavArea, AdminConsoleNavItem, ConsoleItemLevel } from './adminConsoleAreas';

type WorkViewId = 'people_projects' | 'models_spend' | 'agents' | 'security' | 'platform';

interface WorkViewEntry {
  readonly id: WorkViewId;
  readonly icon: ComponentType<SvgIconProps>;
  /** The page ids of the view, in menu order. */
  readonly pages: readonly string[];
}

/** The five views in menu order, each with its pages. */
const WORK_VIEWS: readonly WorkViewEntry[] = [
  {
    id: 'people_projects',
    icon: GroupsOutlinedIcon,
    pages: ['users', 'projects', 'app-requests', 'access', 'identity-providers', 'scim'],
  },
  {
    id: 'models_spend',
    icon: MemoryOutlinedIcon,
    pages: [
      'providers-models',
      'models-pricing',
      'tool-prices',
      'usage',
      'logs',
      'llm-governance',
      'budgets-alerts',
    ],
  },
  {
    id: 'agents',
    icon: SmartToyOutlinedIcon,
    pages: [
      'agent-registry',
      'connector-requests',
      'delegation-review',
      'toolkits',
      'credential-inventory',
      'kill-switch',
      'agent-policies',
    ],
  },
  { id: 'security', icon: ShieldOutlinedIcon, pages: ['security-signals', 'audit-trail', 'break-glass', 'data-retention'] },
  {
    id: 'platform',
    icon: SettingsApplicationsOutlinedIcon,
    pages: [
      'configuration',
      'branding',
      'email',
      'ai-instructions',
      'schedules-tasks',
      'service-descriptors',
      'secrets',
      'client-applications',
    ],
  },
];

function viewLabel(id: WorkViewId): string {
  switch (id) {
    case 'people_projects':
      return t('pages.admin.console.view.people_projects', 'People and projects');
    case 'models_spend':
      return t('pages.admin.console.view.models_spend', 'Models and spend');
    case 'agents':
      return t('pages.admin.console.view.agents', 'Agents');
    case 'security':
      return t('pages.admin.console.view.security', 'Security');
    case 'platform':
      return t('pages.admin.console.view.platform', 'Platform');
  }
}

/** The one line under a view's name on Home. */
function viewLine(id: WorkViewId): string {
  switch (id) {
    case 'people_projects':
      return t('pages.admin.home.view.people_projects', 'Who can sign in, who holds which role, and the projects.');
    case 'models_spend':
      return t('pages.admin.home.view.models_spend', 'Providers, prices, usage, logs and budgets.');
    case 'agents':
      return t('pages.admin.home.view.agents', 'What agents may use, who reviews them, and how to stop one.');
    case 'security':
      return t('pages.admin.home.view.security', 'Signals, audit trail, break-glass and retention.');
    case 'platform':
      return t('pages.admin.home.view.platform', 'Settings, branding, e-mail, schedules and secrets.');
  }
}

/** A view of this build, with its translated name. */
export interface AdminWorkView {
  readonly id: WorkViewId;
  readonly label: string;
  readonly line: string;
  readonly icon: ComponentType<SvgIconProps>;
  readonly pages: readonly string[];
}

/** The five views, in menu order, each with every page it holds (open or not). */
export function adminWorkViews(): readonly AdminWorkView[] {
  return WORK_VIEWS.map((entry) => ({ ...entry, label: viewLabel(entry.id), line: viewLine(entry.id) }));
}

/** A view with the pages the capability document opens to the caller, in menu order. */
export interface OpenWorkView {
  readonly id: WorkViewId;
  readonly label: string;
  readonly line: string;
  readonly icon: ComponentType<SvgIconProps>;
  readonly items: readonly AdminConsoleNavItem[];
}

/** The id of the view a page belongs to, or `undefined` for an id the table does not know. */
export function workViewOfPage(pageId: string): WorkViewId | undefined {
  return WORK_VIEWS.find((entry) => entry.pages.includes(pageId))?.id;
}

/**
 * The views that hold at least one page of the visible areas, each with those
 * pages in the view's order. A view with no open page is left out.
 */
export function visibleWorkViews(areas: readonly AdminConsoleNavArea[]): readonly OpenWorkView[] {
  const open = new Map(areas.flatMap((area) => area.items).map((entry) => [entry.id, entry] as const));
  return adminWorkViews()
    .map(({ id, label, line, icon, pages }) => ({
      id,
      label,
      line,
      icon,
      items: pages.flatMap((page) => {
        const entry = open.get(page);
        return entry === undefined ? [] : [entry];
      }),
    }))
    .filter((view) => view.items.length > 0);
}

/** Whether the caller may change something on the page: any of the page's document items is at write. */
function itemCanChange(entry: AdminConsoleNavItem, level: ConsoleItemLevel): boolean {
  return [entry.id, ...(entry.standsFor ?? [])].some((id) => level(id) === 'write');
}

/**
 * Pages whose document item has no write level for anybody. Usage, Logs and
 * Audit are reports. The changes of Security signals have rights of their own
 * (`rulesWritable`, `exportActionsWritable`), which the level does not show.
 */
const NO_WRITE_LEVEL: ReadonlySet<string> = new Set(['usage', 'logs', 'security-signals', 'audit-trail']);

/**
 * A page the caller can open but not change, and another role can: it carries
 * the tag "Read only". A page that has no write level carries no tag.
 */
export function itemIsReadOnly(entry: AdminConsoleNavItem, level: ConsoleItemLevel): boolean {
  return !NO_WRITE_LEVEL.has(entry.id) && !itemCanChange(entry, level);
}

export interface WorkViewChoice {
  /** The page of the address, when the address is a page of an item. */
  readonly pageId: string | undefined;
  /** The view used last, from the browser. */
  readonly remembered: string | undefined;
  readonly level: ConsoleItemLevel;
}

/**
 * The view the menu shows. The address wins: a page opens in its own view. Where
 * the address gives none (Home, the plan pages, the access denied page) it is
 * the remembered view, else the first view with a page the person can change,
 * else the first view they can open.
 */
export function chooseWorkView(
  views: readonly OpenWorkView[],
  { pageId, remembered, level }: WorkViewChoice,
): OpenWorkView | undefined {
  const ofAddress = pageId === undefined ? undefined : workViewOfPage(pageId);
  const byId = (id: string | undefined): OpenWorkView | undefined => views.find((view) => view.id === id);
  return (
    byId(ofAddress) ??
    byId(remembered) ??
    views.find((view) => view.items.some((entry) => itemCanChange(entry, level))) ??
    views[0]
  );
}

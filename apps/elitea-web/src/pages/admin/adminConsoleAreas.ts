/**
 * The console's six labelled areas (ADR-0059 decision 6, R3.2, issue 2532).
 *
 * This is the web half of the console item table: for each item, its area,
 * the route it opens, its label and its icon. WHICH items a caller sees comes
 * only from the capability document (`./api/adminConsoleApi`): an item shows
 * when the document opens it, an area shows when it has an item to show, and
 * nothing here names a permission. The server half (areas, items, the
 * permissions that open each) is `internal/adminaccess/console.go`;
 * `AdminNav.test.tsx` holds the two tables to each other through the
 * server's golden documents.
 *
 * The item ids are the server's, so `admin-nav-item-<id>` names the same
 * thing in the console, the document and the access-denied page.
 *
 * One document item has no page of their own here:
 *
 *  - Identity trust (R3.6, issue 2537) is the trust half of the Identity
 *    providers and SCIM pages, never a page: Identity providers `standsFor`
 *    it, and the two pages read its level to lock the trust controls.
 *
 * Access (R3.6, R3.9) opens the role definitions; the permission matrix of
 * `/roles` is its tab for a holder of the matrix permission, so Access is
 * active on `/roles` too.
 */
import AccountBalanceWalletOutlinedIcon from '@mui/icons-material/AccountBalanceWalletOutlined';
import AccountTreeOutlinedIcon from '@mui/icons-material/AccountTreeOutlined';
import AssignmentOutlinedIcon from '@mui/icons-material/AssignmentOutlined';
import BuildOutlinedIcon from '@mui/icons-material/BuildOutlined';
import CloudOutlinedIcon from '@mui/icons-material/CloudOutlined';
import DevicesOutlinedIcon from '@mui/icons-material/DevicesOutlined';
import FactCheckOutlinedIcon from '@mui/icons-material/FactCheckOutlined';
import FingerprintOutlinedIcon from '@mui/icons-material/FingerprintOutlined';
import FolderOutlinedIcon from '@mui/icons-material/FolderOutlined';
import GavelOutlinedIcon from '@mui/icons-material/GavelOutlined';
import HandymanOutlinedIcon from '@mui/icons-material/HandymanOutlined';
import HistoryOutlinedIcon from '@mui/icons-material/HistoryOutlined';
import HubOutlinedIcon from '@mui/icons-material/HubOutlined';
import InsightsOutlinedIcon from '@mui/icons-material/InsightsOutlined';
import KeyOutlinedIcon from '@mui/icons-material/KeyOutlined';
import LinkOutlinedIcon from '@mui/icons-material/LinkOutlined';
import LockOpenOutlinedIcon from '@mui/icons-material/LockOpenOutlined';
import MailOutlineIcon from '@mui/icons-material/MailOutlined';
import PaletteOutlinedIcon from '@mui/icons-material/PaletteOutlined';
import PeopleOutlineIcon from '@mui/icons-material/PeopleOutlineOutlined';
import PolicyOutlinedIcon from '@mui/icons-material/PolicyOutlined';
import RuleOutlinedIcon from '@mui/icons-material/RuleOutlined';
import PriceChangeOutlinedIcon from '@mui/icons-material/PriceChangeOutlined';
import ReceiptLongOutlinedIcon from '@mui/icons-material/ReceiptLongOutlined';
import ScheduleOutlinedIcon from '@mui/icons-material/ScheduleOutlined';
import SecurityOutlinedIcon from '@mui/icons-material/SecurityOutlined';
import SensorsOutlinedIcon from '@mui/icons-material/SensorsOutlined';
import SettingsOutlinedIcon from '@mui/icons-material/SettingsOutlined';
import StopCircleOutlinedIcon from '@mui/icons-material/StopCircleOutlined';
import SyncAltOutlinedIcon from '@mui/icons-material/SyncAltOutlined';
import VpnKeyOutlinedIcon from '@mui/icons-material/VpnKeyOutlined';

import type { ComponentType } from 'react';

import type { SvgIconProps } from '@mui/material/SvgIcon';

import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';
import { t } from '@/shared/i18n';

/** The six areas, in console order (the server's `adminaccess.Areas()`). */
type AdminConsoleAreaId =
  | 'people_access'
  | 'projects'
  | 'models_spend'
  | 'agents_governance'
  | 'security'
  | 'platform';

export interface AdminConsoleNavItem {
  /** The server's item id. */
  readonly id: string;
  readonly area: AdminConsoleAreaId;
  /** The route id in `./router.tsx` the item opens. */
  readonly path: string;
  readonly label: string;
  readonly icon: ComponentType<SvgIconProps>;
  /** Further route ids the item is active on and guards. */
  readonly alsoOn?: readonly string[];
  /** Document items whose page is still a tab of this one. */
  readonly standsFor?: readonly string[];
  /**
   * For an item whose tabs are gated one by one: the document item that opens
   * each tab's route, in tab order. The route is open to a caller whose
   * document opens that item, whatever the other tabs say.
   */
  readonly tabItems?: Readonly<Record<string, string>>;
  /** False while the server table leaves the item out of the document, and this build has no page for it. */
  readonly available: boolean;
}

export interface AdminConsoleNavArea {
  readonly id: AdminConsoleAreaId;
  readonly label: string;
  readonly items: readonly AdminConsoleNavItem[];
}

/** The document's answer for one item: `undefined` while unknown, `null` when it does not open. */
export type ConsoleItemLevel = (itemId: string) => 'read' | 'write' | null | undefined;

function areaLabels(): Record<AdminConsoleAreaId, string> {
  return {
    people_access: t('pages.admin.console.area.people_access', 'People and access'),
    projects: t('pages.admin.console.area.projectsRequests', 'Projects and requests'),
    models_spend: t('pages.admin.console.area.models_spend', 'Models and spend'),
    agents_governance: t('pages.admin.console.area.agents_governance', 'Agents and governance'),
    security: t('pages.admin.console.area.security', 'Security'),
    platform: t('pages.admin.console.area.platform', 'Platform'),
  };
}

const AREA_ORDER: readonly AdminConsoleAreaId[] = [
  'people_access',
  'projects',
  'models_spend',
  'agents_governance',
  'security',
  'platform',
];

function item(
  id: string,
  area: AdminConsoleAreaId,
  path: string,
  label: string,
  icon: ComponentType<SvgIconProps>,
  extra: Partial<Pick<AdminConsoleNavItem, 'alsoOn' | 'standsFor' | 'tabItems' | 'available'>> = {},
): AdminConsoleNavItem {
  return { id, area, path, label, icon, available: true, ...extra };
}

/** Every item of the table, in console order, available or not. */
export function adminConsoleNavItems(): readonly AdminConsoleNavItem[] {
  return [
    item('users', 'people_access', '/users', t('pages.admin.nav.users', 'Users'), PeopleOutlineIcon),
    item('access', 'people_access', '/access', t('pages.admin.nav.access', 'Access'), SecurityOutlinedIcon, {
      alsoOn: ['/roles'],
      // The session policy and the entitlement export are settings of Access (issue 4788).
      standsFor: ['home:access'],
    }),
    item(
      'identity-providers',
      'people_access',
      '/identity-providers',
      t('pages.admin.nav.identityProviders', 'Identity providers'),
      FingerprintOutlinedIcon,
      { standsFor: ['identity-trust'] },
    ),
    item('scim', 'people_access', '/scim', t('pages.admin.nav.scim', 'SCIM'), SyncAltOutlinedIcon),
    item('projects', 'projects', '/projects', t('pages.admin.nav.projects', 'Projects'), FolderOutlinedIcon),
    item('app-requests', 'projects', '/app-requests', t('pages.admin.nav.accessRequests', 'App and project requests'), AssignmentOutlinedIcon),
    // The seven of decision 6 (R3.5a, issue 2535). Status is a tab of Usage,
    // Budget alerts a tab of Budgets and alerts (`./AdminItemTabs.tsx`).
    item(
      'providers-models',
      'models_spend',
      '/models/providers',
      t('pages.admin.console.item.providers-models', 'Providers and models'),
      CloudOutlinedIcon,
      // The second tab is the web search provider keys (issue 4199).
      {
        alsoOn: ['/models/web-providers', '/models/circuit-breaker'],
        // The web search policy and the circuit breaker are settings of this page (issue 4788).
        standsFor: ['home:providers-web', 'home:providers-breaker'],
        tabItems: {
          '/models/providers': 'providers-models',
          '/models/web-providers': 'any:providers-models+home:providers-web',
          '/models/circuit-breaker': 'home:providers-breaker',
        },
      },
    ),
    item(
      'models-pricing',
      'models_spend',
      '/models/pricing',
      t('pages.admin.console.item.models-pricing', 'Models and pricing'),
      PriceChangeOutlinedIcon,
    ),
    item('tool-prices', 'models_spend', '/models/tool-prices', t('pages.admin.console.item.tool-prices', 'Tool prices'), HandymanOutlinedIcon),
    item('usage', 'models_spend', '/models/usage', t('pages.admin.console.item.usage', 'Usage'), InsightsOutlinedIcon, {
      alsoOn: ['/models/status'],
    }),
    item('logs', 'models_spend', '/models/logs', t('pages.admin.console.item.logs', 'Logs'), ReceiptLongOutlinedIcon),
    item('llm-governance', 'models_spend', '/governance', t('pages.admin.nav.governance', 'Model limits and rules'), PolicyOutlinedIcon),
    item(
      'budgets-alerts',
      'models_spend',
      '/budgets',
      t('pages.admin.console.item.budgets-alerts', 'Budgets and alerts'),
      AccountBalanceWalletOutlinedIcon,
      { alsoOn: ['/budgets/alerts'] },
    ),
    // Agent identities, grants and mandates are tabs of the registry (issue
    // 4133): the area is at its eight items, and the same roles hold both.
    item('agent-registry', 'agents_governance', '/agent-registry', t('pages.admin.nav.agentRegistry', 'Agent registry'), FactCheckOutlinedIcon, {
      alsoOn: ['/agent-governance', '/agent-identities', '/credential-grants', '/agent-mandates'],
    }),
    item(
      'connector-requests',
      'agents_governance',
      '/connector-requests',
      t('pages.admin.nav.connectorRequests', 'Connector requests'),
      LinkOutlinedIcon,
    ),
    item(
      'delegation-review',
      'agents_governance',
      '/delegation-review',
      t('pages.admin.nav.delegationReview', 'Delegations awaiting review'),
      AccountTreeOutlinedIcon,
    ),
    item('toolkits', 'agents_governance', '/toolkits', t('pages.admin.nav.toolkitTypes', 'Toolkits'), BuildOutlinedIcon, {
      alsoOn: ['/toolkits/settings'],
      // The MCP settings are settings of Toolkits (issue 4788).
      standsFor: ['home:toolkits'],
      tabItems: { '/toolkits': 'toolkits', '/toolkits/settings': 'home:toolkits' },
    }),
    // Credential inventory and Permission trimming are two tabs of one item
    // (issue 4200, `./AdminItemTabs.tsx`). Each keeps its own document item, and
    // so its own gate: a tab shows, and its route opens, for that item alone.
    item(
      'credential-inventory',
      'agents_governance',
      '/credential-inventory',
      t('pages.admin.console.item.credentials', 'Agent credentials'),
      KeyOutlinedIcon,
      {
        alsoOn: ['/permission-trimming'],
        standsFor: ['permission-trimming'],
        tabItems: { '/credential-inventory': 'credential-inventory', '/permission-trimming': 'permission-trimming' },
      },
    ),
    item('kill-switch', 'agents_governance', '/kill-switch', t('pages.admin.nav.killSwitch', 'Kill switch'), StopCircleOutlinedIcon),
    // The small agent controls that were rows of Configuration (#4201).
    item(
      'agent-policies',
      'agents_governance',
      '/agent-policies',
      t('pages.admin.nav.agentPolicies', 'Agent rules'),
      RuleOutlinedIcon,
      // Guardrails and the publishing rules are agent rules; their own permissions open them (issue 4788).
      { standsFor: ['home:agent-rules'] },
    ),
    // Security, the auditor's home (R3.12, issue 2543). The Overview, Signals,
    // Rules, Responses and Export pages of ADR-0058 are tabs of the one signals item: its
    // path is the parent route `/security/signals` (`./securityRoutes.tsx`), so
    // every tab's child route highlights it. The Overview shipped with E5.3
    // (issue 2405).
    item(
      'security-signals',
      'security',
      SECURITY_SIGNALS_CONSOLE.path,
      t('pages.admin.console.item.security-signals', 'Security signals'),
      SensorsOutlinedIcon,
      // The index child (the Overview) is matched as `<path>/`; every other
      // child route is listed by its own id, so the nav test can tell that no
      // routed page lacks an item.
      {
        available: SECURITY_SIGNALS_CONSOLE.available,
        alsoOn: [
          `${SECURITY_SIGNALS_CONSOLE.path}/`,
          `${SECURITY_SIGNALS_CONSOLE.path}/list`,
          `${SECURITY_SIGNALS_CONSOLE.path}/rules`,
          `${SECURITY_SIGNALS_CONSOLE.path}/responses`,
          `${SECURITY_SIGNALS_CONSOLE.path}/export`,
          `${SECURITY_SIGNALS_CONSOLE.path}/$signalId`,
          `${SECURITY_SIGNALS_CONSOLE.path}/settings`,
        ],
        // The settings of the signals are a tab of their own (issue 4788).
        standsFor: ['home:security-signals'],
        tabItems: {
          [`${SECURITY_SIGNALS_CONSOLE.path}/`]: 'security-signals',
          [`${SECURITY_SIGNALS_CONSOLE.path}/list`]: 'security-signals',
          [`${SECURITY_SIGNALS_CONSOLE.path}/rules`]: 'security-signals',
          [`${SECURITY_SIGNALS_CONSOLE.path}/responses`]: 'security-signals',
          [`${SECURITY_SIGNALS_CONSOLE.path}/export`]: 'security-signals',
          [`${SECURITY_SIGNALS_CONSOLE.path}/settings`]: 'home:security-signals',
        },
      },
    ),
    // Audit trail and Access history are two tabs of one item (issue 4200); the
    // routes and the two document items, and so the two gates, are unchanged.
    item('audit-trail', 'security', '/audit', t('pages.admin.console.item.audit', 'Audit'), HistoryOutlinedIcon, {
      alsoOn: ['/security/access-history'],
      standsFor: ['access-history'],
      tabItems: { '/audit': 'audit-trail', '/security/access-history': 'access-history' },
    }),
    // The request e-mail links one request (`adminaccess.ElevationApprovalPath`);
    // one review after use is a page of its own (R3.11).
    item(
      'break-glass',
      'security',
      '/security/break-glass',
      t('pages.admin.console.item.break-glass', 'Break-glass'),
      LockOpenOutlinedIcon,
      { alsoOn: ['/break-glass/requests/$requestId', '/break-glass/reviews/$elevationId'] },
    ),
    item('data-retention', 'security', '/retention', t('pages.admin.nav.retention', 'Data retention'), GavelOutlinedIcon),
    item('configuration', 'platform', '/configuration', t('pages.admin.nav.configuration', 'Configuration'), SettingsOutlinedIcon, {
      // Features is merged into Configuration (#4201): its address redirects here.
      alsoOn: ['/features'],
    }),
    item('branding', 'platform', '/branding', t('pages.admin.nav.branding', 'Branding'), PaletteOutlinedIcon),
    item('email', 'platform', '/email', t('pages.admin.nav.email', 'E-mail'), MailOutlineIcon),
    item(
      'schedules-tasks',
      'platform',
      '/schedules',
      t('pages.admin.console.item.schedules-tasks', 'Schedules and tasks'),
      ScheduleOutlinedIcon,
      { alsoOn: ['/tasks'] },
    ),
    item(
      'service-descriptors',
      'platform',
      '/service-descriptors',
      t('pages.admin.nav.serviceDescriptors', 'Service Descriptors'),
      HubOutlinedIcon,
    ),
    item('secrets', 'platform', '/secrets', t('pages.admin.nav.platformSecrets', 'Platform secrets'), VpnKeyOutlinedIcon, {
      standsFor: ['home:secrets'],
    }),
    item(
      'client-applications',
      'platform',
      '/client-applications',
      t('pages.admin.nav.clientApplications', 'Client applications'),
      DevicesOutlinedIcon,
      { standsFor: ['home:client-applications'] },
    ),
  ];
}

/** Every area with every item of `items` (the table), ungated: the drift tests read it. */
export function adminConsoleNavAreas(
  items: readonly AdminConsoleNavItem[] = adminConsoleNavItems(),
): readonly AdminConsoleNavArea[] {
  const labels = areaLabels();
  return AREA_ORDER.map((id) => ({ id, label: labels[id], items: items.filter((entry) => entry.area === id) }));
}

/**
 * Whether the document opens the item: `true`, `false`, or `undefined` while
 * the document is unknown. An unavailable item is never open and never closed:
 * this build has no page for it, so it shows no link even to a newer server
 * that lists it (a tab left open through an upgrade), and its absence from the
 * document says nothing.
 */
function consoleItemOpen(entry: AdminConsoleNavItem, level: ConsoleItemLevel): boolean | undefined {
  if (!entry.available) return undefined;
  const levels = [entry.id, ...(entry.standsFor ?? [])].map((id) => level(id));
  if (levels.some((answer) => answer === 'read' || answer === 'write')) return true;
  return levels.some((answer) => answer === undefined) ? undefined : false;
}

/** The document's answer for the item that opens one tab's route: `undefined` for a route with no item of its own. */
function tabLevel(entry: AdminConsoleNavItem, route: string, level: ConsoleItemLevel): ReturnType<ConsoleItemLevel> {
  const itemId = entry.tabItems?.[route];
  return itemId === undefined ? undefined : level(itemId);
}

/**
 * Whether the document opens the page a route shows: the route's own item for
 * a gated tab (a tab never opens on another tab's permission), else the item.
 */
export function consoleRouteOpen(entry: AdminConsoleNavItem, route: string | undefined, level: ConsoleItemLevel): boolean | undefined {
  if (!entry.available) return undefined;
  const itemId = route === undefined ? undefined : entry.tabItems?.[route];
  if (itemId === undefined) return consoleItemOpen(entry, level);
  const answer = level(itemId);
  return answer === undefined ? undefined : answer !== null;
}

/** An item that opens at its first tab the document opens: the nav link is never to a denied page. */
function atFirstOpenTab(entry: AdminConsoleNavItem, level: ConsoleItemLevel): AdminConsoleNavItem {
  const open = Object.keys(entry.tabItems ?? {}).find((route) => {
    const answer = tabLevel(entry, route, level);
    return answer === 'read' || answer === 'write';
  });
  return open === undefined || open === entry.path ? entry : { ...entry, path: open };
}

/**
 * The areas the document opens, each with the items it opens; an area with
 * none is left out. `table` is this build's areas.
 */
export function visibleConsoleNavAreas(
  level: ConsoleItemLevel,
  table: readonly AdminConsoleNavArea[] = adminConsoleNavAreas(),
): readonly AdminConsoleNavArea[] {
  const shown = (entry: AdminConsoleNavItem): boolean => consoleItemOpen(entry, level) === true;
  return table
    .map((area) => ({ ...area, items: area.items.filter(shown).map((entry) => atFirstOpenTab(entry, level)) }))
    .filter((area) => area.items.length > 0);
}

/**
 * The item that owns the matched route, from the router's matched route ids
 * (leaf and ancestors). The index route `/` is Home (issue 2533) under the
 * six areas, which no item owns.
 */
export function consoleNavItemForRoute(matchedRouteIds: readonly string[]): AdminConsoleNavItem | undefined {
  const matched = new Set(matchedRouteIds);
  const items = adminConsoleNavItems();
  return items.find((entry) => matched.has(entry.path) || (entry.alsoOn ?? []).some((path) => matched.has(path)));
}

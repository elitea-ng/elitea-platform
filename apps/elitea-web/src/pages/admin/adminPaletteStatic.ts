/**
 * The palette's entries that need no request of their own (issue 4202): the
 * pages and tabs the capability document opens, and the Configuration and
 * Agent rules sections and fields the (permission-filtered) section list
 * holds.
 *
 * Nothing here names a permission. A page is listed because the document opens
 * its item; a tab because the document opens the item that gates its route; a
 * section because the server listed it for this caller AND the document opens
 * the page that shows it.
 */
import { t } from '@/shared/i18n';

import { accessTabLabel, visibleAccessTabs } from './accessTabs';
import { itemTabStrips } from './AdminItemTabs';
import {
  adminConsoleNavAreas,
  adminConsoleNavItems,
  consoleRouteOpen,
  type AdminConsoleNavArea,
  type ConsoleItemLevel,
} from './adminConsoleAreas';
import { ADMIN_ITEM } from './adminItemIds';
import { pageSynonymLines, pageSynonyms } from './adminPageSynonyms';
import { adminWorkViews, workViewOfPage } from './adminWorkViews';
import type { PaletteEntry } from './adminPaletteTypes';
import type { AdminConfigSection } from './api/adminConfigurationApi';
import { homeOf, isOwnPage, sectionLocation, type SectionHome } from './configurationPlacement';
import type { HoldsAction } from './breakGlassPermissions';

const TAB_PATH_ACCESS = '/access';

/** One page per item of the areas given, with its work view and the plain words that find it. */
export function pageEntries(areas: readonly AdminConsoleNavArea[]): PaletteEntry[] {
  const lines = pageSynonymLines();
  const viewNames = new Map(adminWorkViews().map((view) => [view.id, view.label] as const));
  return areas.flatMap((area) =>
    area.items.map((item) => {
      const view = workViewOfPage(item.id);
      return {
        key: `page:${item.id}`,
        group: 'pages' as const,
        label: item.label,
        // Each result names its work view; the area name still finds the page.
        detail: (view === undefined ? undefined : viewNames.get(view)) ?? area.label,
        ...(view === undefined ? {} : { view }),
        extras: [...pageSynonyms(item.id, lines), area.label],
        gate: item.id,
        target: { to: item.path },
      };
    }),
  );
}

/**
 * The pages of this build the document answered "no" for: they need another
 * role. A page whose answer is not known yet is not among them.
 */
export function closedPageEntries(itemLevel: ConsoleItemLevel): PaletteEntry[] {
  const closed = adminConsoleNavItems().filter((item) => consoleRouteOpen(item, undefined, itemLevel) === false);
  return pageEntries(adminConsoleNavAreas(closed));
}

/** Whether the document opens an item. */
export function itemIsOpen(itemLevel: ConsoleItemLevel, itemId: string): boolean {
  const level = itemLevel(itemId);
  return level === 'read' || level === 'write';
}

/** The tabs of the item strips, each only when the document opens the route it shows. */
function stripTabEntries(areas: readonly AdminConsoleNavArea[], itemLevel: ConsoleItemLevel): PaletteEntry[] {
  const shownPaths = new Set(areas.flatMap((area) => area.items.map((item) => item.path)));
  const items = adminConsoleNavItems();
  return itemTabStrips().flatMap((strip) =>
    strip.tabs.flatMap((tab) => {
      const owner = items.find((item) => item.path === tab.path || (item.alsoOn ?? []).includes(tab.path));
      // The tab that IS the page's own address is the page entry already.
      if (owner === undefined || shownPaths.has(tab.path)) return [];
      if (consoleRouteOpen(owner, tab.path, itemLevel) !== true) return [];
      return [
        {
          key: `tab:${tab.path}`,
          group: 'tabs' as const,
          label: tab.label(),
          detail: strip.label(),
          gate: tab.itemId ?? owner.id,
          target: { to: tab.path },
        },
      ];
    }),
  );
}

/** The tabs of Access, when the document opens it. */
function accessTabEntries(itemLevel: ConsoleItemLevel, holds: HoldsAction): PaletteEntry[] {
  if (!itemIsOpen(itemLevel, ADMIN_ITEM.access)) return [];
  return visibleAccessTabs(holds).map((tab) => ({
    key: `tab:${TAB_PATH_ACCESS}:${tab}`,
    group: 'tabs' as const,
    label: accessTabLabel(tab),
    detail: t('pages.admin.nav.access', 'Access'),
    gate: ADMIN_ITEM.access,
    target: { to: TAB_PATH_ACCESS, search: { tab } },
  }));
}

export function tabEntries(
  areas: readonly AdminConsoleNavArea[],
  itemLevel: ConsoleItemLevel,
  holds: HoldsAction,
): PaletteEntry[] {
  return [...stripTabEntries(areas, itemLevel), ...accessTabEntries(itemLevel, holds)];
}

/** The console item that opens each home, and the page's name. */
function homePage(home: SectionHome): { readonly gate: string; readonly label: string } {
  switch (home) {
    case 'agent-rules':
      return { gate: ADMIN_ITEM.agentPolicies, label: t('pages.admin.nav.agentPolicies', 'Agent rules') };
    case 'toolkits':
      return { gate: ADMIN_ITEM.toolkits, label: t('pages.admin.nav.toolkitTypes', 'Toolkits') };
    case 'providers-web':
    case 'providers-breaker':
      return { gate: ADMIN_ITEM.providersModels, label: t('pages.admin.console.item.providers-models', 'Providers and models') };
    case 'access':
      return { gate: ADMIN_ITEM.access, label: t('pages.admin.nav.access', 'Access') };
    case 'security-signals':
      return { gate: 'security-signals', label: t('pages.admin.console.item.security-signals', 'Security signals') };
    case 'client-applications':
      return { gate: ADMIN_ITEM.clientApplications, label: t('pages.admin.nav.clientApplications', 'Client applications') };
    case 'secrets':
      return { gate: ADMIN_ITEM.secrets, label: t('pages.admin.nav.platformSecrets', 'Platform secrets') };
    case 'configuration':
      return { gate: ADMIN_ITEM.configuration, label: t('pages.admin.nav.configuration', 'Configuration') };
  }
}

interface SettingHome {
  readonly gate: string;
  readonly label: string;
}

/** The page that shows a section for this caller, with the gate that decides it; nothing when it shows on none. */
function settingHome(section: AdminConfigSection, itemLevel: ConsoleItemLevel): SettingHome | undefined {
  const place = homeOf(section);
  if (isOwnPage(place)) {
    const page = adminConsoleNavItems().find((item) => item.path === place.page);
    return page !== undefined && itemIsOpen(itemLevel, page.id) ? { gate: page.id, label: page.label } : undefined;
  }
  const home = homePage(place);
  if (home === undefined) return undefined;
  // The page opens for the caller by its item, or by this setting alone (`home:` levels).
  const opens = itemIsOpen(itemLevel, home.gate) || itemIsOpen(itemLevel, `home:${place}`);
  return opens ? { gate: `any:${home.gate}+home:${place}`, label: home.label } : undefined;
}

/** A section, and each of its fields, as entries that open the section. */
export function settingEntries(
  sections: readonly AdminConfigSection[] | undefined,
  itemLevel: ConsoleItemLevel,
): PaletteEntry[] {
  return (sections ?? []).flatMap((section) => {
    // A section this deployment cannot serve opens a refusal: not worth a hit.
    if (section.unavailable_reason !== undefined && (section.managed_surface ?? '') === '') return [];
    const home = settingHome(section, itemLevel);
    if (home === undefined) return [];
    const location = sectionLocation(section);
    const target = {
      to: location.to,
      ...(location.search === undefined ? {} : { search: location.search }),
      ...(location.hash === undefined ? {} : { hash: location.hash }),
    };
    const entry = (key: string, label: string, detail: string, extras: string[]): PaletteEntry => ({
      key,
      group: 'settings',
      label,
      detail,
      extras,
      gate: home.gate,
      target,
    });
    const fields = (section.fields ?? []).map((field) =>
      entry(`setting:${section.id}:${field.key}`, field.title, `${home.label} › ${section.title}`, [field.key]),
    );
    // A section on a page of its own is that page's hit (`pageEntries`); its fields open the page.
    if (isOwnPage(homeOf(section))) return fields;
    return [entry(`setting:${section.id}`, section.title, home.label, [section.id, section.description ?? '']), ...fields];
  });
}

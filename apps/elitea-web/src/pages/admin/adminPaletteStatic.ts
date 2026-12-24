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
import { movedPageItem, movedPageNames, movedSectionPath } from './ConfigurationMovedSection';
import { ADMIN_CONFIG_PAGE_AGENT_POLICIES, type AdminConfigSection } from './api/adminConfigurationApi';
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

/** The page a section is drawn on, and the item that opens it. */
function homeOf(section: AdminConfigSection): { readonly to: string; readonly gate: string; readonly label: string } {
  // A section whose editor moved is drawn on its own page, not on Configuration (issue 4617).
  const moved = movedSectionPath(section);
  if (moved !== undefined) return { to: moved, gate: movedPageItem(moved), label: movedPageNames()[moved] };
  if (section.page === ADMIN_CONFIG_PAGE_AGENT_POLICIES) {
    return { to: '/agent-policies', gate: ADMIN_ITEM.agentPolicies, label: t('pages.admin.nav.agentPolicies', 'Agent rules') };
  }
  return { to: '/configuration', gate: ADMIN_ITEM.configuration, label: t('pages.admin.nav.configuration', 'Configuration') };
}

/** A section, and each of its fields, as entries that open the section. */
export function settingEntries(
  sections: readonly AdminConfigSection[] | undefined,
  itemLevel: ConsoleItemLevel,
): PaletteEntry[] {
  return (sections ?? []).flatMap((section) => {
    const home = homeOf(section);
    // A section this deployment cannot serve opens a refusal: not worth a hit.
    const withheld = section.unavailable_reason !== undefined && (section.managed_surface ?? '') === '';
    if (withheld || !itemIsOpen(itemLevel, home.gate)) return [];
    const isMoved = movedSectionPath(section) !== undefined;
    const target = isMoved ? { to: home.to } : { to: home.to, hash: section.id };
    const own: PaletteEntry = {
      key: `setting:${section.id}`,
      group: 'settings',
      label: section.title,
      detail: home.label,
      extras: [section.id, section.description ?? ''],
      gate: home.gate,
      target,
    };
    const fields = (section.fields ?? []).map(
      (field): PaletteEntry => ({
        key: `setting:${section.id}:${field.key}`,
        group: 'settings',
        label: field.title,
        detail: `${home.label} › ${section.title}`,
        extras: [field.key],
        gate: home.gate,
        target,
      }),
    );
    // The page of a moved section is a hit of its own: the section is not a second one.
    return isMoved ? fields : [own, ...fields];
  });
}

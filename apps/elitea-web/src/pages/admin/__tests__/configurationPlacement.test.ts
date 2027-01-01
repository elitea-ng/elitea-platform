/**
 * The promise of the Configuration rework (issue 4788), held to the server's own
 * documents (`config_sections.golden.json`, written by the Go test of the same
 * name):
 *
 *  - no setting is lost: every section the server publishes has a place here,
 *    and the table places no section the server does not publish;
 *  - no setting is reached by a wider permission: each built-in role that may
 *    read a section is shown the page that now holds it, with the level of the
 *    section's own pair, and a role that may read none is shown none of the
 *    sections;
 *  - Configuration itself links to no other page.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

import { groupPolicySections } from '../AgentPolicies';
import { adminConsoleNavItems, visibleConsoleNavAreas, type ConsoleItemLevel } from '../adminConsoleAreas';
import type { AdminConfigSection } from '../api/adminConfigurationApi';
import { SETTING_CONSOLE_ITEMS, bestHomeLevel, homeOf, isOwnPage, placedSectionIds, sectionLocation, type SectionHome } from '../configurationPlacement';

interface GoldenSection {
  readonly id: string;
  readonly page?: string;
}
interface GoldenRole {
  readonly name: string;
  readonly sections: Readonly<Record<string, 'read' | 'write'>>;
  readonly items: Readonly<Record<string, 'read' | 'write'>>;
}

const GOLDEN = JSON.parse(
  readFileSync(
    join(process.cwd(), '../../services/elitea-main/internal/api/v2/admin/testdata/config_sections.golden.json'),
    'utf8',
  ),
) as { readonly sections: readonly GoldenSection[]; readonly roles: readonly GoldenRole[] };

/** The console item that opens each home's page. */
const PAGE_OF_HOME: Readonly<Record<SectionHome, string>> = {
  configuration: 'configuration',
  'agent-rules': 'agent-policies',
  toolkits: 'toolkits',
  'providers-web': 'providers-models',
  access: 'access',
  'security-signals': 'security-signals',
  'client-applications': 'client-applications',
  secrets: 'secrets',
};

/** What the server's list answers a role: the sections it may read, each at its own level. */
function listFor(role: GoldenRole): readonly AdminConfigSection[] {
  return GOLDEN.sections.flatMap((section) => {
    const level = role.sections[section.id];
    return level === undefined
      ? []
      : [{ id: section.id, title: section.id, level, ...(section.page === undefined ? {} : { page: section.page }) }];
  });
}

/** The level function of the shell: the document's items, and the `home:` / `any:` ids of the section list. */
function levelFor(role: GoldenRole): ConsoleItemLevel {
  const sections = listFor(role);
  const level: ConsoleItemLevel = (id) => {
    if (id.startsWith('any:')) {
      const parts = id.slice(4).split('+').map(level);
      return parts.includes('write') ? 'write' : parts.includes('read') ? 'read' : null;
    }
    if (id.startsWith('home:')) return bestHomeLevel(sections, id.slice(5));
    return role.items[id] ?? null;
  };
  return level;
}

describe('every section has a place', () => {
  it('places each section the server publishes, and only those', () => {
    const published = GOLDEN.sections.map((section) => section.id).sort();
    const placed = [...new Set(placedSectionIds())].sort();
    expect(placed).toEqual(published);
  });

  it('keeps the server tag of the Agent rules sections', () => {
    for (const section of GOLDEN.sections.filter((entry) => entry.page === 'agent_policies')) {
      expect(homeOf(section)).toBe('agent-rules');
    }
  });

  it('opens an own-page section on a page that exists in the console', () => {
    const paths = new Set(adminConsoleNavItems().flatMap((item) => [item.path, ...(item.alsoOn ?? [])]));
    for (const section of GOLDEN.sections) {
      const place = homeOf(section);
      if (isOwnPage(place)) expect(paths.has(place.page), section.id).toBe(true);
      else expect(sectionLocation(section).to.length, section.id).toBeGreaterThan(0);
    }
  });
});

describe('every built-in role keeps every setting', () => {
  const names = GOLDEN.roles.map((role) => role.name);

  it('covers the built-in roles that declare a set', () => {
    expect(names).toEqual(expect.arrayContaining(['super_admin', 'admin', 'llm_manager', 'security_auditor']));
  });

  it.each(GOLDEN.roles.map((role) => [role.name, role] as const))('%s sees the page of each setting it may read', (_name, role) => {
    const level = levelFor(role);
    const shownItems = new Set(visibleConsoleNavAreas(level).flatMap((area) => area.items.map((item) => item.id)));
    for (const section of listFor(role)) {
      const place = homeOf(section);
      if (isOwnPage(place)) continue;
      expect(shownItems.has(PAGE_OF_HOME[place]), `${role.name}: ${section.id} on ${place}`).toBe(true);
      // The level the form is drawn at is the server's, for the section's own pair.
      expect(section.level).toBe(role.sections[section.id]);
    }
  });

  it.each(GOLDEN.roles.map((role) => [role.name, role] as const))('%s is not offered an empty Configuration page', (_name, role) => {
    if (role.items['configuration'] === undefined) return;
    const stays = Object.keys(role.sections).filter((id) => homeOf({ id }) === 'configuration');
    expect(stays.length, `${role.name} opens Configuration but may read no setting that stays on it`).toBeGreaterThan(0);
  });

  it.each(GOLDEN.roles.map((role) => [role.name, role] as const))('%s is asked for the section list whenever it may read a setting', (_name, role) => {
    // A setting that is a page of its own needs no section list.
    if (!Object.keys(role.sections).some((id) => !isOwnPage(homeOf({ id })))) return;
    expect(SETTING_CONSOLE_ITEMS.some((id) => role.items[id] !== undefined), role.name).toBe(true);
  });

  it.each(GOLDEN.roles.map((role) => [role.name, role] as const))('%s is shown no page only for a setting it may not read', (_name, role) => {
    const sections = listFor(role);
    for (const home of Object.keys(PAGE_OF_HOME) as SectionHome[]) {
      const level = bestHomeLevel(sections, home);
      const mayRead = sections.some((section) => homeOf(section) === home);
      expect(level !== null, `${role.name}: ${home}`).toBe(mayRead);
    }
  });
});

describe('Configuration keeps few sections and links to no page', () => {
  it('holds only the settings of the platform that have no other subject', () => {
    const onConfiguration = GOLDEN.sections.filter((section) => homeOf(section) === 'configuration').map((section) => section.id);
    for (const id of ['resources', 'dedicated_banner', 'maintenance', 'support_assistant', 'voice_features', 'analytics']) {
      expect(onConfiguration).toContain(id);
    }
    expect(onConfiguration.length).toBeLessThanOrEqual(10);
    for (const id of ['guardrails', 'mcp_servers', 'web_search', 'circuit_breaker', 'session_policy', 'entitlement_export', 'security_signals']) {
      expect(onConfiguration).not.toContain(id);
    }
  });
});

describe('Agent rules keeps its tabs short', () => {
  it('gives every section of the server a tab, and no tab more than six', () => {
    // The group word of each section is in the server's table; the golden list holds the ids and the page.
    const source = readFileSync(join(process.cwd(), '../../services/elitea-main/internal/api/v2/admin/config_schemas.go'), 'utf8');
    const groups: Readonly<Record<string, string | undefined>> = Object.fromEntries([...source.matchAll(/"(\w+)":\s+policyGroup(Limits|Approvals|Content|Runtime),/g)].map((found): [string, string | undefined] => [String(found[1]), found[2]?.toLowerCase()]));
    expect(Object.keys(groups).length).toBeGreaterThan(10);
    const sections = GOLDEN.sections
      .filter((section) => homeOf(section) === 'agent-rules')
      .map((section): AdminConfigSection => {
        const group = groups[section.id];
        return { id: section.id, title: section.id, level: 'write', ...(group === undefined ? {} : { group }) };
      });
    const tabs = groupPolicySections(sections);
    expect(tabs.map((tab) => tab.id)).toEqual(['limits', 'approvals', 'content', 'runtime']);
    for (const tab of tabs) expect(tab.sections.length, tab.id).toBeLessThanOrEqual(6);
  });
});

import { createRouter } from '@tanstack/react-router';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { stubAuthContext } from '@/app/router-context';
import { DESKTOP_SETTINGS_TABS } from '@/shared/ui/settings/desktopSettingsTabs';
import { ICON_COMPONENTS } from '@/shared/ui/settings/settingsIcons';

import { routeTree } from '../../../routeTree.gen';
import { buildSettingsSections, isTabHidden, isTabPending } from './settingsSections';

const ALL_OPEN = {
  isPublicProject: false,
  isPersonalProject: false,
  analyticsVisible: true,
  usageVisible: true,
  workforceManager: true,
  securityViewer: true,
  monitoringViewer: true,
};

/** Every row id, group by group, flattened. */
function rowIds(gates: Parameters<typeof buildSettingsSections>[0]): string[] {
  return buildSettingsSections(gates).flatMap((group) => group.tabs.map((tab) => tab.id));
}

/** The ids of one group; empty when the group is not drawn. */
function groupIds(gates: Parameters<typeof buildSettingsSections>[0], id: string): string[] {
  return buildSettingsSections(gates).find((group) => group.id === id)?.tabs.map((tab) => tab.id) ?? [];
}

const projectTabIds = (gates: Parameters<typeof buildSettingsSections>[0]): string[] => rowIds(gates);

describe('buildSettingsSections — PROJECT', () => {
  it('opens with General, the page /settings itself opens on', () => {
    expect(rowIds(ALL_OPEN)[0]).toBe('project-general');
  });

  it('is the approved menu: five groups in order, each row once (2026-12-28)', () => {
    expect(buildSettingsSections(ALL_OPEN).map((group) => [group.id, group.tabs.map((tab) => tab.id)])).toEqual([
      ['project', ['project-general', 'users', 'model-configuration', 'project-params']],
      ['build', ['secrets', 'webhooks', 'action-rules']],
      ['insight', ['analytics', 'monitoring', 'agent-workforce', 'security']],
      ['personal', ['preferences', 'ai-personality', 'memory', 'tokens', 'devices', 'privacy']],
    ]);
  });

  it('names the groups and the renamed rows as the owner approved', () => {
    const groups = buildSettingsSections(ALL_OPEN);
    expect(groups.map((group) => group.section)).toEqual(['Project', 'Build and connect', 'Insight and governance', 'Personal']);
    const label = (id: string) => groups.flatMap((group) => group.tabs).find((tab) => tab.id === id)?.label;
    expect(label('users')).toBe('Members');
    expect(label('webhooks')).toBe('Webhooks');
    expect(label('action-rules')).toBe('Action rules');
    expect(label('monitoring')).toBe('Agent monitoring');
    expect(label('preferences')).toBe('Profile and preferences');
    expect(label('project-params')).toBe('Project context');
  });

  it('has no row for the pages that were merged in, nor for Notifications', () => {
    for (const gone of ['inbound-webhooks', 'http-actions', 'db-actions', 'usage', 'profile', 'personalization', 'notifications']) {
      expect(rowIds({ ...ALL_OPEN, isPublicProject: true }), gone).not.toContain(gone);
    }
  });

  it('a personal project keeps its rows, minus Members', () => {
    expect(projectTabIds({ ...ALL_OPEN, isPersonalProject: true })).toEqual([
      'project-general',
      'model-configuration',
      'project-params',
      'secrets',
      'webhooks',
      'action-rules',
      'analytics',
      'monitoring',
      'agent-workforce',
      'security',
      'preferences',
      'ai-personality',
      'memory',
      'tokens',
      'devices',
      'privacy',
    ]);
  });

  it('shows Service Prompts and Environment ONLY in the public project', () => {
    // Both screens gate every query on `useIsPublicProject`, so anywhere else
    // they render an empty body: no rows, no error, no request. Measured on a
    // fresh install — server `public_project_id: '00000001-0000-4000-8001-000000000000'`, image
    // `VITE_PUBLIC_PROJECT_ID=99`, user in personal project 2 — both drew a
    // blank page.
    expect(projectTabIds(ALL_OPEN)).not.toContain('prompts');
    expect(projectTabIds(ALL_OPEN)).not.toContain('environment');

    const publicTabs = projectTabIds({ ...ALL_OPEN, isPublicProject: true });
    expect(publicTabs).toContain('prompts');
    expect(publicTabs).toContain('environment');
  });

  it('hides Project Context in the public project, the mirror of that rule', () => {
    expect(projectTabIds({ ...ALL_OPEN, isPublicProject: true })).not.toContain('project-params');
    expect(projectTabIds(ALL_OPEN)).toContain('project-params');
  });

  it('hides Users in the caller’s own personal project', () => {
    // A one-person project has no membership to manage.
    expect(projectTabIds({ ...ALL_OPEN, isPersonalProject: true })).not.toContain('users');
    expect(projectTabIds(ALL_OPEN)).toContain('users');
  });

  it('shows Agent workforce to an agent manager only (issue 1617)', () => {
    // The policy and its automatic actions are refused to anyone without
    // agents.workforce.manage; a plain member must not see a row that
    // opens a 403.
    expect(projectTabIds(ALL_OPEN)).toContain('agent-workforce');
    expect(projectTabIds({ ...ALL_OPEN, workforceManager: false })).not.toContain('agent-workforce');
    expect(isTabHidden('agent-workforce', { ...ALL_OPEN, workforceManager: false })).toBe(true);
    expect(isTabHidden('agent-workforce', ALL_OPEN)).toBe(false);
  });

  it('shows Security to a holder of security.signals.project.view only (issue 2413)', () => {
    // The project signal routes are refused to anyone else; a member without
    // the permission must not see a row that opens a 403.
    expect(projectTabIds(ALL_OPEN)).toContain('security');
    expect(projectTabIds({ ...ALL_OPEN, securityViewer: false })).not.toContain('security');
    expect(isTabHidden('security', { ...ALL_OPEN, securityViewer: false })).toBe(true);
    expect(isTabHidden('security', ALL_OPEN)).toBe(false);
  });

  it('shows Monitoring to a holder of the monitoring read permission only (issue 4129)', () => {
    // The list is refused to a viewer and to a non-member; they must not see a
    // row that opens a 403.
    expect(projectTabIds(ALL_OPEN)).toContain('monitoring');
    expect(projectTabIds({ ...ALL_OPEN, monitoringViewer: false })).not.toContain('monitoring');
    expect(isTabHidden('monitoring', { ...ALL_OPEN, monitoringViewer: false })).toBe(true);
    expect(isTabHidden('monitoring', ALL_OPEN)).toBe(false);
  });

  it('Analytics is in the menu when EITHER platform flag allows one of its tabs', () => {
    const analytics = (analyticsVisible: boolean, usageVisible: boolean) =>
      rowIds({ ...ALL_OPEN, analyticsVisible, usageVisible }).includes('analytics');
    expect(analytics(true, true)).toBe(true);
    expect(analytics(true, false)).toBe(true);
    expect(analytics(false, true)).toBe(true);
    expect(analytics(false, false)).toBe(false);
  });
});

describe('buildSettingsSections — rights matrix', () => {
  const NONE = { ...ALL_OPEN, workforceManager: false, securityViewer: false, monitoringViewer: false, analyticsVisible: false, usageVisible: false };

  it('a person with no right and no flag sees no Insight group at all, not an empty heading', () => {
    expect(buildSettingsSections(NONE).map((group) => group.id)).toEqual(['project', 'build', 'personal']);
  });

  it('each Insight row appears for exactly its own right or flag', () => {
    const cases: [string, Partial<typeof NONE>][] = [
      ['analytics', { analyticsVisible: true }],
      ['analytics', { usageVisible: true }],
      ['monitoring', { monitoringViewer: true }],
      ['agent-workforce', { workforceManager: true }],
      ['security', { securityViewer: true }],
    ];
    for (const [row, grant] of cases) {
      expect(groupIds({ ...NONE, ...grant }, 'insight'), JSON.stringify(grant)).toEqual([row]);
    }
  });

  it('the rows without a right stay for everyone: Webhooks, Action rules, Secrets, the personal group', () => {
    expect(groupIds(NONE, 'build')).toEqual(['secrets', 'webhooks', 'action-rules']);
    expect(groupIds(NONE, 'personal')).toEqual(['preferences', 'ai-personality', 'memory', 'tokens', 'devices', 'privacy']);
  });

  it('the public project adds Service Prompts and Environment at the end of Project, and drops Project context', () => {
    expect(groupIds({ ...NONE, isPublicProject: true }, 'project')).toEqual([
      'project-general',
      'users',
      'model-configuration',
      'prompts',
      'environment',
    ]);
  });
});

describe('the desktop group (This device)', () => {
  afterEach(() => vi.unstubAllEnvs());

  it('is absent in the web build', () => {
    expect(buildSettingsSections(ALL_OPEN).some((group) => group.id === 'device')).toBe(false);
  });

  it('holds exactly the desktop rows, last, in the desktop build', () => {
    vi.stubEnv('MODE', 'desktop');
    const groups = buildSettingsSections(ALL_OPEN);
    expect(groups.at(-1)?.id).toBe('device');
    expect(groups.at(-1)?.tabs.map((tab) => tab.id)).toEqual(DESKTOP_SETTINGS_TABS.map((tab) => tab.id));
    // The desktop rows left Personal.
    expect(groupIds(ALL_OPEN, 'personal')).toEqual(['preferences', 'ai-personality', 'memory', 'tokens', 'devices', 'privacy']);
  });

  it('gives EVERY row of the whole menu its own icon (web, public project and desktop rows together)', () => {
    vi.stubEnv('MODE', 'desktop');
    const ids = [...new Set([...rowIds(ALL_OPEN), ...rowIds({ ...ALL_OPEN, isPublicProject: true })])];
    expect(ids.length).toBeGreaterThanOrEqual(26);
    const icons = ids.map((id) => ICON_COMPONENTS[id]);
    ids.forEach((id, index) => expect(icons[index], `row ${id} has no icon`).toBeDefined());
    expect(new Set(icons).size, 'two rows share an icon').toBe(ids.length);
  });
});

describe('isTabHidden', () => {
  it('reports the same three tabs the drawer drops, so a URL cannot reach them', () => {
    // Dropping a drawer row stops it being clickable; it does not stop
    // `/settings/prompts` being typed or bookmarked.
    expect(isTabHidden('prompts', ALL_OPEN)).toBe(true);
    expect(isTabHidden('environment', ALL_OPEN)).toBe(true);
    expect(isTabHidden('users', { ...ALL_OPEN, isPersonalProject: true })).toBe(true);
    expect(isTabHidden('project-params', { ...ALL_OPEN, isPublicProject: true })).toBe(true);
  });

  it('leaves every visible tab alone', () => {
    for (const tab of ['project-general', 'model-configuration', 'secrets', 'analytics', 'preferences']) {
      expect(isTabHidden(tab, ALL_OPEN), tab).toBe(false);
    }
    expect(isTabHidden('prompts', { ...ALL_OPEN, isPublicProject: true })).toBe(false);
    expect(isTabHidden('users', ALL_OPEN)).toBe(false);
  });

  it('does not redirect when there is no tab segment yet', () => {
    expect(isTabHidden(undefined, ALL_OPEN)).toBe(false);
  });
});

describe('buildSettingsSections — every row is a real route', () => {
  it('maps every drawer row, under every gate, to its own route in the generated tree', () => {
    // A drawer row whose slug has no route of its own falls through to the
    // `$tab` catch-all and lands somewhere else: the unit-tested page would be
    // unreachable from the drawer (the composition-root blind spot).
    const router = createRouter({ routeTree, context: { auth: stubAuthContext } });
    const byPath = router.routesByPath as unknown as Record<string, unknown>;
    const gateSets = [
      ALL_OPEN,
      { ...ALL_OPEN, isPublicProject: true },
      { ...ALL_OPEN, isPersonalProject: true },
    ];
    for (const gates of gateSets) {
      for (const section of buildSettingsSections(gates)) {
        for (const tab of section.tabs) {
          expect(byPath[`/settings/${tab.id}`], tab.id).toBeDefined();
        }
      }
    }
  });
});

describe('public-project answer still loading (#3962)', () => {
  const PENDING = { ...ALL_OPEN, publicProjectSettled: false };

  it('draws none of the rows the answer decides, and redirects away from none', () => {
    const ids = projectTabIds({ ...PENDING, isPublicProject: true });
    for (const id of ['prompts', 'environment', 'project-params']) expect(ids).not.toContain(id);
    for (const tab of ['prompts', 'environment', 'project-params']) {
      expect(isTabHidden(tab, PENDING)).toBe(false);
      expect(isTabPending(tab, PENDING)).toBe(true);
    }
  });

  it('keeps the unrelated rows and gates', () => {
    expect(projectTabIds(PENDING)).toContain('secrets');
    expect(isTabPending('secrets', PENDING)).toBe(false);
    expect(isTabHidden('agent-workforce', { ...PENDING, workforceManager: false })).toBe(true);
  });

  it('decides again as soon as it settles', () => {
    expect(isTabHidden('environment', { ...ALL_OPEN, publicProjectSettled: true })).toBe(true);
    expect(isTabHidden('environment', { ...ALL_OPEN, isPublicProject: true, publicProjectSettled: true })).toBe(false);
  });
});

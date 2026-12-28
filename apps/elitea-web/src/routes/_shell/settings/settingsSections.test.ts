import { createRouter } from '@tanstack/react-router';
import { describe, expect, it } from 'vitest';

import { stubAuthContext } from '@/app/router-context';

import { routeTree } from '../../../routeTree.gen';
import { PERMISSION_GATED_TABS, buildSettingsSections, isTabHidden, isTabPending } from './settingsSections';

const ALL_OPEN = {
  isPublicProject: false,
  isPersonalProject: false,
  analyticsVisible: true,
  usageVisible: true,
  workforceManager: true,
  securityViewer: true,
  monitoringViewer: true,
  backupAdmin: true,
};

function projectTabIds(gates: Parameters<typeof buildSettingsSections>[0]): string[] {
  return buildSettingsSections(gates)[0]!.tabs.map((tab) => tab.id);
}

describe('buildSettingsSections — PROJECT', () => {
  it('opens with General, which this port did not have at all', () => {
    // The reference's first row and its DEFAULT_TAB
    // (`pages/settings/index.jsx:56-60,130`); a live deployment lands here.
    expect(projectTabIds(ALL_OPEN)[0]).toBe('project-general');
  });

  it('matches what a live deployment shows in a personal project, plus the new Webhooks and HTTP actions tabs', () => {
    // Measured read-only on next.elitea.ai, signed in, project "Private":
    // General, AI Providers, Project Context, Secrets, Analytics, Usage.
    // No Service Prompts, no Environment, no Users. `webhooks` is NOT part of
    // that measurement — it has no equivalent in the reference app at all
    // (the outbound webhook registry is a capability this platform added,
    // see webhook/handler.go's file header) — it is added by #876 right
    // after Secrets, the other project-scoped credential-shaped tab.
    // `agent-workforce` (issue 1617, the automatic hiring and dismissal
    // policy) is new too and follows Webhooks.
    // `http-actions` (T-5D) is likewise new and follows Agent workforce.
    expect(
      projectTabIds({ ...ALL_OPEN, isPersonalProject: true }),
    ).toEqual([
      'project-general',
      'model-configuration',
      'project-params',
      'secrets',
      'webhooks',
      'inbound-webhooks',
      'agent-workforce',
      'security',
      'monitoring',
      'http-actions',
      'db-actions',
      'backup',
      'analytics',
      'usage',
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

  it('shows Backup and restore to a holder of project.backup.create only (issue 3920)', () => {
    // The backup routes are refused to anyone else; a member without the
    // permission must not see a row that opens a 403. It waits for the list.
    expect(projectTabIds(ALL_OPEN)).toContain('backup');
    expect(projectTabIds({ ...ALL_OPEN, backupAdmin: false })).not.toContain('backup');
    expect(isTabHidden('backup', { ...ALL_OPEN, backupAdmin: false })).toBe(true);
    expect(isTabHidden('backup', ALL_OPEN)).toBe(false);
    expect(PERMISSION_GATED_TABS).toContain('backup');
  });

  it('keeps the two platform-flag gates that already worked', () => {
    const tabs = projectTabIds({ ...ALL_OPEN, analyticsVisible: false, usageVisible: false });
    expect(tabs).not.toContain('analytics');
    expect(tabs).not.toContain('usage');
  });
});

describe('buildSettingsSections — PERSONAL', () => {
  it('is the reference order, ungated', () => {
    const personal = buildSettingsSections(ALL_OPEN)[1]!;
    expect(personal.section).toBe('PERSONAL');
    expect(personal.tabs.map((tab) => tab.id)).toEqual([
      'profile',
      'preferences',
      'ai-personality',
      'memory',
      'tokens',
      'devices',
      'notifications',
      'privacy',
    ]);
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
    for (const tab of ['project-general', 'model-configuration', 'secrets', 'analytics', 'profile']) {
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

/**
 * Which rows the Settings drawer shows, as a pure function of the four facts
 * that decide it.
 *
 * Extracted from `settings-layout.tsx` so the gates can be checked without a
 * router, a project store and an auth context. They are worth checking: the
 * reference applies five filters here (`pages/settings/index.jsx:150-166`)
 * and this port had implemented two, so a personal project drew three rows
 * production does not have and omitted the one it opens on.
 *
 * The URL SLUGS are this app's route-file names, not the reference's. Where
 * they differ (`model-configuration` for AI Providers, `project-params` for
 * Project Context) `shared/ui/settings/SettingsRedirect.tsx`'s `SLUG_ALIASES`
 * makes the reference's slug resolve as well, so a link copied out of
 * production still lands on the right screen.
 */
import { PERMISSIONS } from '@/shared/lib/permissions';
import { DESKTOP_SETTINGS_TABS } from '@/shared/ui/settings/desktopSettingsTabs';
import type { SettingsSection } from '@/shared/ui/settings/SettingsDrawer';

export interface SettingsSectionGates {
  /** The selected project is the tenant's PUBLIC project. */
  readonly isPublicProject: boolean;
  /**
   * The server has answered which project is public. Until then the rows that
   * depend on it are neither drawn nor redirected away from: the answer is
   * the build-time copy, which can name another project. Omitted means settled.
   */
  readonly publicProjectSettled?: boolean;
  /**
   * The selected project is the caller's OWN personal project.
   *
   * `routes/-guards/personalProject.ts` is what answers this, and it is not a
   * bare `selectedProjectId === personal_project_id`: this backend resolves
   * `personal_project_id` to an ordinary shared project for any account whose
   * personal project was never provisioned. See that file.
   */
  readonly isPersonalProject: boolean;
  /** `analytics_enabled` on platform settings. */
  readonly analyticsVisible: boolean;
  /** `cost_budgets_enabled` on platform settings. */
  readonly usageVisible: boolean;
  /**
   * The caller holds `agents.workforce.manage` in the selected project
   * (issue 1617): the workforce policy page is the agent manager's, and the
   * server refuses its reads to anyone else.
   */
  readonly workforceManager: boolean;
  /**
   * The caller holds `security.signals.project.view` in the selected project
   * (ADR-0058 E5.11, issue 2413): the project's security signals are its
   * holders', and the server refuses the project signal routes to anyone
   * else.
   */
  readonly securityViewer: boolean;
  /**
   * The caller holds `models.applications.evaluation.monitoring.read` in the
   * selected project (ADR-0040 Amendment 1, issue 4129): the Monitoring list
   * is the project admin's and the editor's, and the server refuses it to
   * anyone else.
   */
  readonly monitoringViewer: boolean;
  /**
   * The caller holds `project.backup.create` in the selected project (issue
   * 3920): backing up and restoring a project is the project admin's, and the
   * server refuses the backup routes to anyone else.
   */
  readonly backupAdmin: boolean;
}

/** The permission the Agent workforce page requires. */
export const WORKFORCE_MANAGE_PERMISSION = 'agents.workforce.manage';

/** The permission the project Security page requires. */
export const SECURITY_VIEW_PERMISSION = 'security.signals.project.view';

/** The permission the project Monitoring page requires. */
export const MONITORING_READ_PERMISSION = 'models.applications.evaluation.monitoring.read';

/** The permission the project Backup and restore page requires. */
export const BACKUP_PERMISSION = PERMISSIONS.projectBackup.create;

/** The tabs whose gate is a permission of the selected project: they wait for the permission list. */
export const PERMISSION_GATED_TABS: readonly string[] = ['agent-workforce', 'security', 'monitoring', 'backup'];

/** Tabs that exist only in the public project (`publicOnly` in the reference). */
const PUBLIC_ONLY_TABS = ['prompts', 'environment'] as const;

/** Tabs whose visibility is decided by the public-project answer. */
const PUBLIC_DEPENDENT_TABS: readonly string[] = ['prompts', 'environment', 'project-params'];

/** The tab's gate is still unknown (the public-project answer has not arrived). */
export function isTabPending(tab: string | undefined, gates: SettingsSectionGates): boolean {
  return tab !== undefined && PUBLIC_DEPENDENT_TABS.includes(tab) && gates.publicProjectSettled === false;
}

/**
 * Tabs a URL can reach but the drawer may be hiding. `settings-layout.tsx`
 * redirects away from these, because each one renders an EMPTY body rather
 * than an error when its gate is closed — every query on Service Prompts and
 * Environment is disabled unless the project is public.
 */
export function isTabHidden(tab: string | undefined, gates: SettingsSectionGates): boolean {
  if (tab === undefined) return false;
  if (isTabPending(tab, gates)) return false;
  if (PUBLIC_ONLY_TABS.includes(tab as (typeof PUBLIC_ONLY_TABS)[number])) {
    return !gates.isPublicProject;
  }
  if (tab === 'users') return gates.isPersonalProject;
  if (tab === 'project-params') return gates.isPublicProject;
  if (tab === 'agent-workforce') return !gates.workforceManager;
  if (tab === 'security') return !gates.securityViewer;
  if (tab === 'monitoring') return !gates.monitoringViewer;
  if (tab === 'backup') return !gates.backupAdmin;
  return false;
}

/** The last project rows: people, the backup, then the two platform-flag pages. */
function trailingProjectTabs(gates: SettingsSectionGates): { id: string; label: string }[] {
  return [
    ...(gates.isPersonalProject ? [] : [{ id: 'users', label: 'Users' }]),
    // Issue 3920: back up and restore the project, for a holder of project.backup.create (the project admin).
    ...(gates.backupAdmin ? [{ id: 'backup', label: 'Backup and restore' }] : []),
    ...(gates.analyticsVisible ? [{ id: 'analytics', label: 'Analytics' }] : []),
    ...(gates.usageVisible ? [{ id: 'usage', label: 'Usage' }] : []),
  ];
}

export function buildSettingsSections(gates: SettingsSectionGates): SettingsSection[] {
  const { isPublicProject, workforceManager, securityViewer, monitoringViewer } = gates;

  const publicKnown = gates.publicProjectSettled !== false;
  const projectTabs = [
    { id: 'project-general', label: 'General' },
    { id: 'model-configuration', label: 'AI Providers' },
    ...(isPublicProject || !publicKnown ? [] : [{ id: 'project-params', label: 'Project Context' }]),
    ...(isPublicProject && publicKnown
      ? [
          { id: 'prompts', label: 'Service Prompts' },
          { id: 'environment', label: 'Environment' },
        ]
      : []),
    { id: 'secrets', label: 'Secrets' },
    { id: 'webhooks', label: 'Webhooks' },
    // ADR-0069: the webhooks others call to start a run. Every member sees their own; the server lists every member's for a manager.
    { id: 'inbound-webhooks', label: 'Inbound webhooks' },
    // ADR-0050 decisions 5c and 5k (issue 1617): the automatic hiring and
    // dismissal policy, for agent managers only.
    ...(workforceManager ? [{ id: 'agent-workforce', label: 'Agent workforce' }] : []),
    // ADR-0058 E5.11 (issue 2413): the project's security signals, for a
    // holder of security.signals.project.view only.
    ...(securityViewer ? [{ id: 'security', label: 'Security' }] : []),
    // ADR-0040 Amendment 1 (issue 4129): the agents the project watches, for
    // a holder of the monitoring read permission (project admin and editor).
    ...(monitoringViewer ? [{ id: 'monitoring', label: 'Monitoring' }] : []),
    { id: 'http-actions', label: 'HTTP actions' },
    { id: 'db-actions', label: 'DB actions' },
    ...trailingProjectTabs(gates),
  ];

  return [
    { section: 'PROJECT', tabs: projectTabs },
    {
      section: 'PERSONAL',
      tabs: [
        { id: 'profile', label: 'Profile' },
        { id: 'preferences', label: 'Preferences' },
        { id: 'ai-personality', label: 'AI Personality' },
        { id: 'memory', label: 'Memory' },
        { id: 'tokens', label: 'Personal Tokens' },
        // ADR-0025 WP3: the caller's own signed-in mobile and desktop apps.
        // Ungated: the page itself says when the workspace enables none.
        { id: 'devices', label: 'Devices' },
        { id: 'notifications', label: 'Notifications' },
        // ADR-0058 E9.6: whether this app sends error reports. Ungated: the
        // page itself says when the organization decides.
        { id: 'privacy', label: 'Privacy' },
        // ADR-0029: the desktop app's Doctor. `MODE` is a build-time literal,
        // so the web build drops the row (and its label) entirely.
        // The desktop tabs (#3078, one list with the catch-all and the redirect).
        ...(import.meta.env.MODE === 'desktop' ? DESKTOP_SETTINGS_TABS.map(({ id, label }) => ({ id, label })) : []),
      ],
    },
  ];
}

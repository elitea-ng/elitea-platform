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
import { t } from '@/shared/i18n';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { DESKTOP_SETTINGS_TABS, type DesktopSettingsTab } from '@/shared/ui/settings/desktopSettingsTabs';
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

/** The permission the project Backup and restore page requires. */
export const BACKUP_PERMISSION = PERMISSIONS.projectBackup.create;

/** The permission the project Monitoring page requires. */
export const MONITORING_READ_PERMISSION = 'models.applications.evaluation.monitoring.read';

/** The tabs whose gate is a permission of the selected project: they wait for the permission list. */
export const PERMISSION_GATED_TABS: readonly string[] = ['agent-workforce', 'security', 'monitoring', 'backup'];

/** Tabs whose visibility is decided by the public-project answer. */
const PUBLIC_DEPENDENT_TABS: readonly string[] = ['project-params'];

/** The tab's gate is still unknown (the public-project answer has not arrived). */
export function isTabPending(tab: string | undefined, gates: SettingsSectionGates): boolean {
  return tab !== undefined && PUBLIC_DEPENDENT_TABS.includes(tab) && gates.publicProjectSettled === false;
}

/**
 * Tabs a URL can reach but the drawer may be hiding. `settings-layout.tsx`
 * redirects away from these, because each one renders an EMPTY body rather
 * than an error when its gate is closed.
 */
export function isTabHidden(tab: string | undefined, gates: SettingsSectionGates): boolean {
  if (tab === undefined) return false;
  if (isTabPending(tab, gates)) return false;
  if (tab === 'users') return gates.isPersonalProject;
  if (tab === 'project-params') return gates.isPublicProject;
  if (tab === 'agent-workforce') return !gates.workforceManager;
  if (tab === 'security') return !gates.securityViewer;
  if (tab === 'monitoring') return !gates.monitoringViewer;
  if (tab === 'backup') return !gates.backupAdmin;
  return false;
}

/**
 * The menu's own words for the desktop rows. One literal `t()` call each, so
 * the extraction gate can read them; `DESKTOP_SETTINGS_TABS` keeps the ids.
 */
function desktopLabel(id: DesktopSettingsTab): string {
  switch (id) {
    case 'approval-rules':
      return t('settings.menu.desktop.approvalRules', 'Approval rules');
    case 'mcp-servers':
      return t('settings.menu.desktop.mcpServers', 'MCP servers');
    case 'hooks':
      return t('settings.menu.desktop.hooks', 'Hooks');
    case 'computer-use':
      return t('settings.menu.desktop.computerUse', 'Computer use');
    case 'trusted-folders':
      return t('settings.menu.desktop.trustedFolders', 'Trusted folders');
    case 'additional-folders':
      return t('settings.menu.desktop.additionalFolders', 'Additional folders');
    case 'troubleshoot':
      return t('settings.menu.desktop.troubleshoot', 'Troubleshoot');
  }
}

/**
 * The menu, in the order the owner approved (2026-12-28). Every group is a
 * heading; every row has its own icon (`SettingsDrawer`'s `ICON_COMPONENTS`).
 *
 * - PROJECT groups: Project; Build and connect; Insight and governance. The
 *   public project's two extra rows (Environment, Service prompts) are in the
 *   console now.
 * - Personal: what belongs to the person, not the project.
 * - This device (desktop build only): the desktop app's own rows.
 *
 * Backup and restore (issue 3920) ends Insight and governance, after Security.
 *
 * Merged pages keep the slug of their first half (`webhooks`, `analytics`,
 * `preferences`) or take a new one (`action-rules`); every old address still
 * redirects (`routes/-lib/settingsRedirect.ts`).
 */
export function buildSettingsSections(gates: SettingsSectionGates): SettingsSection[] {
  const { isPublicProject, isPersonalProject, analyticsVisible, usageVisible, workforceManager, securityViewer, monitoringViewer, backupAdmin } =
    gates;

  const publicKnown = gates.publicProjectSettled !== false;
  const project = [
    { id: 'project-general', label: t('settings.menu.general', 'General') },
    // The Users page keeps its slug and its title; the menu says Members.
    ...(isPersonalProject ? [] : [{ id: 'users', label: t('settings.menu.members', 'Members') }]),
    { id: 'model-configuration', label: t('settings.menu.aiProviders', 'AI Providers') },
    ...(isPublicProject || !publicKnown ? [] : [{ id: 'project-params', label: t('settings.menu.projectContext', 'Project context') }]),
  ];

  const build = [
    { id: 'secrets', label: t('settings.menu.secrets', 'Secrets') },
    // Outgoing and Incoming (ADR-0069): every member sees their own incoming webhooks.
    { id: 'webhooks', label: t('settings.menu.webhooks', 'Webhooks') },
    // HTTP and Database allow-lists; each part keeps its own rights inside.
    { id: 'action-rules', label: t('settings.menu.actionRules', 'Action rules') },
  ];

  const insight = [
    // Activity needs `analytics_enabled`, Spend needs `cost_budgets_enabled`: the row shows when either part does.
    ...(analyticsVisible || usageVisible ? [{ id: 'analytics', label: t('settings.menu.analytics', 'Analytics') }] : []),
    // ADR-0040 Amendment 1 (issue 4129): the watched agents, for a holder of the monitoring read permission.
    ...(monitoringViewer ? [{ id: 'monitoring', label: t('settings.menu.agentMonitoring', 'Agent monitoring') }] : []),
    // ADR-0050 decisions 5c and 5k (issue 1617): the hiring and dismissal policy, for agent managers.
    ...(workforceManager ? [{ id: 'agent-workforce', label: t('settings.menu.agentWorkforce', 'Agent workforce') }] : []),
    // ADR-0058 E5.11 (issue 2413): the project's security signals.
    ...(securityViewer ? [{ id: 'security', label: t('settings.menu.security', 'Security') }] : []),
    // Issue 3920: back up and restore the project, for a holder of project.backup.create (the project admin).
    ...(backupAdmin ? [{ id: 'backup', label: t('settings.menu.backupAndRestore', 'Backup and restore') }] : []),
  ];

  const personal = [
    // Profile (with Log out) is the Account block at the top of this page.
    { id: 'preferences', label: t('settings.menu.profileAndPreferences', 'Profile and preferences') },
    { id: 'ai-personality', label: t('settings.menu.aiPersonality', 'AI personality') },
    { id: 'memory', label: t('settings.menu.memory', 'Memory') },
    { id: 'tokens', label: t('settings.menu.personalTokens', 'Personal tokens') },
    // ADR-0025 WP3: the caller's own signed-in mobile and desktop apps. Ungated: the page says when none is enabled.
    { id: 'devices', label: t('settings.menu.devices', 'Devices') },
    // ADR-0058 E9.6: whether this app sends error reports. Ungated: the page says when the organization decides.
    { id: 'privacy', label: t('settings.menu.privacy', 'Privacy') },
  ];

  // The desktop tabs (#3078, one list with the catch-all and the redirect). `MODE` is a build-time literal,
  // so the web build drops the group and its labels entirely.
  const device = import.meta.env.MODE === 'desktop' ? DESKTOP_SETTINGS_TABS.map(({ id }) => ({ id, label: desktopLabel(id) })) : [];

  const groups: SettingsSection[] = [
    { id: 'project', section: t('settings.menu.group.project', 'Project'), tabs: project },
    { id: 'build', section: t('settings.menu.group.build', 'Build and connect'), tabs: build },
    { id: 'insight', section: t('settings.menu.group.insight', 'Insight and governance'), tabs: insight },
    { id: 'personal', section: t('settings.menu.group.personal', 'Personal'), tabs: personal },
    { id: 'device', section: t('settings.menu.group.device', 'This device'), tabs: device },
  ];
  // A group with no row is not drawn (a person with no right to any of Insight's rows sees no empty heading).
  return groups.filter((group) => group.tabs.length > 0);
}

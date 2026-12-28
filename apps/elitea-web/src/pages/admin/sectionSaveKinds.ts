/**
 * What saving a draft of two sections asks the operator first (issue 2623, ADR-0064): the server names
 * the same actions, `MaintenanceAction` and `AgenticAdministrationAction`.
 */
import type { AdminConfigSection } from './api/adminConfigurationApi';

/**
 * The outcome of saving the draft of the Maintenance section, as the
 * server's `MaintenanceAction` names it: `on` when the switch is off (or
 * unset) before and on after.
 */
export function maintenanceSave(
  section: AdminConfigSection | undefined,
  stored: Readonly<Record<string, unknown>> | undefined,
  draft: Readonly<Record<string, unknown>>,
): 'on' | 'other' | undefined {
  if (section?.id !== MAINTENANCE_SECTION) return undefined;
  const turnsOn = stored?.[MAINTENANCE_ENABLED_KEY] !== true && draft[MAINTENANCE_ENABLED_KEY] === true;
  return turnsOn ? 'on' : 'other';
}

/**
 * What a draft of the Agentic Administration section widens, as the server's
 * `AgenticAdministrationAction` names it. A switch is widened when it was not
 * on and is on; a limit when the edited value is above the stored one (or the
 * stored one cannot be read, which errs toward asking).
 */
export function agenticSave(
  section: AdminConfigSection | undefined,
  stored: Readonly<Record<string, unknown>> | undefined,
  draft: Readonly<Record<string, unknown>>,
): 'widen' | 'widen_critical' | undefined {
  if (section?.id !== AGENTIC_SECTION) return undefined;
  const widened = Object.entries(draft).filter(([key, value]) => agenticWidens(key, value, stored?.[key]));
  if (widened.length === 0) return undefined;
  return widened.some(([key]) => AGENTIC_CRITICAL_KEYS.includes(key)) ? 'widen_critical' : 'widen';
}

/** Whether one edited key allows more than its stored value did. */
function agenticWidens(key: string, value: unknown, before: unknown): boolean {
  if (typeof value === 'boolean') return value && before !== true;
  if (typeof value !== 'number' || !AGENTIC_LIMIT_PREFIXES.some((prefix) => key.startsWith(prefix))) return false;
  return typeof before !== 'number' || value > before;
}

/**
 * True when saving the draft of the Secrets settings turns the requirement of
 * allowed hosts from on to off, as the server's `SecretHostsRequirementAction`
 * names it. A stored value that is not a boolean counts as on, as it does there.
 */
export function secretHostsOff(
  section: AdminConfigSection | undefined,
  stored: Readonly<Record<string, unknown>> | undefined,
  draft: Readonly<Record<string, unknown>>,
): boolean {
  if (section?.id !== SECRET_HOSTS_SECTION || draft[SECRET_HOSTS_KEY] !== false) return false;
  const before = stored?.[SECRET_HOSTS_KEY];
  return before !== undefined && before !== false;
}

/**
 * True when saving the draft of the Project backups section turns a switch on ("may contain
 * passwords and keys", "may contain the chats of other members"), as the server's
 * `project_backups:widen` names it. A save that only turns a switch off, or leaves it, has no reason.
 */
export function projectBackupsWidens(
  section: AdminConfigSection | undefined,
  stored: Readonly<Record<string, unknown>> | undefined,
  draft: Readonly<Record<string, unknown>>,
): boolean {
  if (section?.id !== PROJECT_BACKUPS_SECTION) return false;
  return Object.entries(draft).some(([key, value]) => value === true && stored?.[key] !== true);
}

const PROJECT_BACKUPS_SECTION = 'project_backups';
const SECRET_HOSTS_SECTION = 'default_secrets';
const SECRET_HOSTS_KEY = 'require_secret_hosts';

const AGENTIC_SECTION = 'agentic_administration';
const AGENTIC_CRITICAL_KEYS: readonly string[] = ['writes_enabled', 'critical_in_client'];
const AGENTIC_LIMIT_PREFIXES: readonly string[] = ['rate_limit_', 'pending_plans_'];

const MAINTENANCE_SECTION = 'maintenance';
const MAINTENANCE_ENABLED_KEY = 'maintenance_enabled';

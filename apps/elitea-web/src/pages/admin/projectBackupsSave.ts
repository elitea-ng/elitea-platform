/**
 * Which saves of the Project backups section widen it (the server's
 * `project_backups:widen`): a switch turned on, either "may contain passwords
 * and keys" or "may contain the chats of other members". The form knows the
 * stored and the edited value, so it asks for the reason of exactly these
 * saves; a save that only turns a switch off, or leaves it, has none.
 */
import type { AdminConfigSection } from './api/adminConfigurationApi';

const PROJECT_BACKUPS_SECTION = 'project_backups';

/** True when saving the draft turns a switch of the Project backups section on. */
export function projectBackupsWidens(
  section: AdminConfigSection | undefined,
  stored: Readonly<Record<string, unknown>> | undefined,
  draft: Readonly<Record<string, unknown>>,
): boolean {
  if (section?.id !== PROJECT_BACKUPS_SECTION) return false;
  return Object.entries(draft).some(([key, value]) => value === true && stored?.[key] !== true);
}

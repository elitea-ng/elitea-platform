/**
 * Which saves of the Coding clients section widen it (the server's
 * `CodingClientsAction`): a switch turned on, the issuer changed, or a
 * lifetime or the consent window raised. The form knows the stored and the
 * edited value, so it asks for the reason of exactly these saves; one that
 * only narrows has none.
 */
import type { AdminConfigSection } from './api/adminConfigurationApi';

const CODING_CLIENTS_SECTION = 'coding_clients';

const ISSUER_KEY = 'project_mcp_issuer';

/** Whether one edited key allows more than its stored value did. */
function widens(key: string, value: unknown, before: unknown): boolean {
  if (typeof value === 'boolean') return value && before !== true;
  if (key === ISSUER_KEY) return typeof value === 'string' && value !== before;
  if (typeof value !== 'number') return false;
  return typeof before !== 'number' || value > before;
}

/** True when saving the draft widens the Coding clients section. */
export function codingClientsWidens(
  section: AdminConfigSection | undefined,
  stored: Readonly<Record<string, unknown>> | undefined,
  draft: Readonly<Record<string, unknown>>,
): boolean {
  if (section?.id !== CODING_CLIENTS_SECTION) return false;
  return Object.entries(draft).some(([key, value]) => widens(key, value, stored?.[key]));
}

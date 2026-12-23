import type { SkillId, ToolkitId } from '@elitea/client-core/ids';
/**
 * The "Create new" round trip from an agent or pipeline editor (issue 3480
 * for skills, issue 3684 for toolkits, MCPs and applications).
 *
 * The editor opens a create page in the same tab with `return_url` (its own
 * in-router address) and `source_application_id`. Save goes back there with
 * the new entity's id (`?newSkillId=` / `?newToolkitId=`), which the editor
 * reads to attach it; Cancel goes back without it.
 *
 * `return_url` arrives in the address bar, so it is accepted only as an
 * in-app path: anything that could leave the app (another origin, a
 * protocol-relative `//host`, a scheme) is ignored and the page falls back
 * to its own destinations.
 */
const IN_APP_ORIGIN = 'http://in-app.invalid';

export function safeReturnHref(raw: unknown): string | undefined {
  if (typeof raw !== 'string' || !raw.startsWith('/') || raw.startsWith('//') || raw.startsWith('/\\')) return undefined;
  try {
    const url = new URL(raw, IN_APP_ORIGIN);
    if (url.origin !== IN_APP_ORIGIN) return undefined;
    return `${url.pathname}${url.search}${url.hash}`;
  } catch {
    return undefined;
  }
}

function withSearchParam(href: string, key: string, value: string | number): string {
  const url = new URL(href, IN_APP_ORIGIN);
  url.searchParams.set(key, String(value));
  return `${url.pathname}${url.search}${url.hash}`;
}

/** `href` (already passed through {@link safeReturnHref}) with `newSkillId` set. */
export function withNewSkillId(href: string, skillId: SkillId): string {
  return withSearchParam(href, 'newSkillId', skillId);
}

/** `href` (already passed through {@link safeReturnHref}) with `newToolkitId` set — what `features/agents/ui/ToolMenu.tsx` attaches on return. */
export function withNewToolkitId(href: string, toolkitId: ToolkitId): string {
  return withSearchParam(href, 'newToolkitId', toolkitId);
}

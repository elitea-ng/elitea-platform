/**
 * The agent editor's "Create new" round trip (issue 3480).
 *
 * The Skills picker opens New Skill in the same tab with `return_url` (the
 * agent editor's own in-router address) and `source_application_id`. Save
 * goes back there with `?newSkillId=<id>`, which the agent's Skills section
 * reads to attach the skill; Cancel goes back without it.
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

/** `href` (already passed through {@link safeReturnHref}) with `newSkillId` set. */
export function withNewSkillId(href: string, skillId: string | number): string {
  const url = new URL(href, IN_APP_ORIGIN);
  url.searchParams.set('newSkillId', String(skillId));
  return `${url.pathname}${url.search}${url.hash}`;
}

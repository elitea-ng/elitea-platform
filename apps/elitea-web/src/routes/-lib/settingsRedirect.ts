/**
 * The old Settings addresses and where they go.
 *
 * Several pages were merged (Webhooks, Action rules, Analytics, Preferences)
 * and one was dropped (Personalization). Their old addresses stay served for
 * good, because stored links name them: the docs, pushed notifications, MCP
 * secret links, bookmarks and the chat's budget message. Each old address
 * redirects (replace, so Back does not return to it) to the new page, on the
 * right tab, with the query and the hash it came with.
 *
 * Slugs that only changed a label did not change: `users` (menu: Members),
 * `preferences` (menu: Profile and preferences), `webhooks`, `analytics`.
 * Slugs that named half of a merged page were retired: `http-actions` and
 * `db-actions` could not name both halves, so the page has a new slug,
 * `action-rules`.
 */
import { redirect } from '@tanstack/react-router';

export interface SettingsRedirectRule {
  readonly to: '/settings/webhooks' | '/settings/action-rules' | '/settings/analytics' | '/settings/preferences';
  /** The tab the old address stands for; absent when the page has none. */
  readonly tab?: string;
  /** The section of the page the old address stands for, used when the link has no hash of its own. */
  readonly hash?: string;
}

/** Every old address, by its last path segment. The table test walks it. */
export const SETTINGS_OLD_ADDRESSES: Readonly<Record<string, SettingsRedirectRule>> = {
  'inbound-webhooks': { to: '/settings/webhooks', tab: 'incoming' },
  'http-actions': { to: '/settings/action-rules', tab: 'http' },
  'db-actions': { to: '/settings/action-rules', tab: 'database' },
  usage: { to: '/settings/analytics', tab: 'spend' },
  profile: { to: '/settings/preferences', hash: 'account' },
  personalization: { to: '/settings/preferences' },
};

export interface SettingsRedirectTarget {
  readonly to: SettingsRedirectRule['to'];
  readonly search: Record<string, unknown>;
  readonly hash: string | undefined;
}

/** The pure part: where `slug` goes with this `search` and `hash`. */
export function settingsRedirectTarget(
  slug: string,
  search: Readonly<Record<string, unknown>>,
  hash: string,
): SettingsRedirectTarget | undefined {
  const rule = SETTINGS_OLD_ADDRESSES[slug];
  if (rule === undefined) return undefined;
  const carried = Object.fromEntries(Object.entries(search).filter(([, value]) => value !== '' && value !== undefined));
  return {
    to: rule.to,
    // The old address names its tab; a tab the link itself carried never wins over it.
    search: rule.tab === undefined ? carried : { ...carried, tab: rule.tab },
    hash: hash === '' ? rule.hash : hash,
  };
}

/** `beforeLoad` of an old address: throw the redirect. */
export function settingsRedirect(slug: string, search: Readonly<Record<string, unknown>>, hash: string): never {
  const target = settingsRedirectTarget(slug, search, hash);
  if (target === undefined) throw new Error(`no redirect for /settings/${slug}`);
  // oxlint-disable-next-line typescript/only-throw-error -- TanStack Router's beforeLoad redirect contract: throw the Response redirect() returns, not an Error.
  throw redirect({ to: target.to, search: target.search, ...(target.hash === undefined ? {} : { hash: target.hash }), replace: true });
}

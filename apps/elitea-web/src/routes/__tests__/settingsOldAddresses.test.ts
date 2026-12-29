/**
 * Every old Settings address still works, for good: it lands on the right page
 * and tab with its query and its hash. Walks the real generated route tree.
 */
import { createMemoryHistory, createRouter } from '@tanstack/react-router';
import { describe, expect, it } from 'vitest';

import { stubAuthContext } from '@/app/router-context';

import { routeTree } from '../../routeTree.gen';
import { SETTINGS_OLD_ADDRESSES, settingsRedirectTarget } from '../-lib/settingsRedirect';

/** [old address, where it ends: path, search, hash]. */
const TABLE: ReadonlyArray<readonly [string, string, Record<string, unknown>, string]> = [
  ['/settings/inbound-webhooks', '/settings/webhooks', { tab: 'incoming' }, ''],
  ['/settings/inbound-webhooks?x=1#top', '/settings/webhooks', { tab: 'incoming' }, '#top'],
  ['/settings/http-actions', '/settings/action-rules', { tab: 'http' }, ''],
  ['/settings/db-actions', '/settings/action-rules', { tab: 'database' }, ''],
  ['/settings/usage', '/settings/analytics', { tab: 'spend' }, ''],
  ['/settings/usage?scope=user', '/settings/analytics', { tab: 'spend', scope: 'user' }, ''],
  ['/settings/profile', '/settings/preferences', {}, '#account'],
  ['/settings/profile#sign-in', '/settings/preferences', {}, '#sign-in'],
  ['/settings/personalization', '/settings/preferences', {}, ''],
];

async function landing(address: string) {
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [address] }), context: { auth: stubAuthContext } });
  await router.load();
  return router.state.location;
}

describe('old Settings addresses', () => {
  it.each(TABLE)('%s lands on %s with its tab, query and hash', async (address, path, search, hash) => {
    const location = await landing(address);
    expect(location.pathname).toBe(path);
    expect(location.search).toMatchObject(search);
    expect(location.hash.replace(/^#/, '')).toBe(hash.replace(/^#/, ''));
  });

  it('keeps a tab the old address names over one a link carried', () => {
    expect(settingsRedirectTarget('http-actions', { tab: 'database' }, '')?.search).toEqual({ tab: 'http' });
  });

  it('covers every redirect slug in the table above', () => {
    const covered = new Set(TABLE.map(([address]) => address.split(/[?#]/)[0]!.split('/').at(-1)));
    for (const slug of Object.keys(SETTINGS_OLD_ADDRESSES)) expect(covered.has(slug), slug).toBe(true);
  });
});

/**
 * Journey: the addresses the console had before are gone (issues 4781 and 4786).
 *
 * There is no redirect. For a signed-in administrator an old address answers as an address that never
 * existed: each one is compared with a made-up neighbour of the same shape, through the edge of the stack.
 */
import { test, expect } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.admin });

const PAIRS = [
  ['/admin', '/zz_none'], // Until 9.x
  ['/admin/app/', '/zz_none/app/'], // Until 9.x
  ['/admin/app/users', '/zz_none/app/users'], // Until 9.x
  ['/api/v2/admin/access/tokens', '/api/v2/zz_none/access/tokens'], // Until 9.x
  ['/mcp/admin', '/mcp/zz_none'], // Until 9.x
] as const;

test('an old address of the console answers like one that never existed', async ({ page }) => {
  for (const [old, unknown] of PAIRS) {
    const [was, none] = await Promise.all(
      [old, unknown].map((path) => page.request.get(BASE_URL + path, { maxRedirects: 0 })),
    );
    expect(was?.status(), old).toBe(none?.status());
    expect(was?.headers().location, old).toBe(none?.headers().location);
    expect(await was?.text(), `${old} serves no console page`).not.toContain('admin_ui_config');
  }
});

/**
 * The refusal half of a persona journey (ADR-0059 R3.13b, issue 2618;
 * decision 6, "Hiding is not enforcement").
 *
 * Each persona journey makes one refusal, and it asserts it twice:
 *
 *  - the console: a typed URL to an item the persona's roles do not open
 *    shows the access-denied page for that item, with the roles that grant
 *    it (`AdminItemAccessDenied`);
 *  - the server: a direct API call in the persona's own session answers
 *    403. The console hides an item to reduce noise; the server is what
 *    refuses, so a journey that stopped at the page would prove nothing
 *    about enforcement.
 *
 * Neither assertion reads the absence of a control.
 */
import { expect, type APIRequestContext, type Page } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';

/** A typed URL to an item the persona cannot open shows the access-denied page for that item. */
export async function expectTypedUrlRefused(
  page: Page,
  path: string,
  itemId: string,
  grantingRole: string,
): Promise<void> {
  await page.goto(`${BASE_URL}/console${path}`, { waitUntil: 'domcontentloaded' });
  const denied = page.getByTestId('admin-item-denied');
  await expect(denied).toHaveAttribute('data-item-id', itemId, { timeout: 30_000 });
  // The page names a role that grants the item: it is the server's item
  // detail (`GET /console/capabilities/items/{id}`), not a page left empty.
  await expect(page.getByTestId('admin-item-denied-roles')).toContainText(grantingRole, { timeout: 20_000 });
}

/** A direct call in the persona's session answers 403. */
export async function expectForbidden(
  request: APIRequestContext,
  method: 'GET' | 'PUT' | 'POST' | 'DELETE',
  url: string,
  data?: unknown,
): Promise<void> {
  const response = await request.fetch(url, { method, ...(data === undefined ? {} : { data }) });
  expect(response.status(), `${method} ${url}: ${(await response.text()).slice(0, 300)}`).toBe(403);
}

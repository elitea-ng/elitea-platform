/**
 * The phone-width check (ADR-0059 decision 9): a page an approver opens from
 * a request e-mail on a phone must fit 390 pixels with no horizontal scroll.
 *
 * Two measurements, because each one alone can pass over a page that does not
 * fit. The document's own (`scrollWidth <= clientWidth`) is the one a phone
 * scrolls by; the console's layout clips its main column (`overflow: hidden`),
 * so content wider than the column is cut off rather than scrolled, and only
 * the element's own measurement sees that.
 */
import { expect, type Locator, type Page } from '@playwright/test';

/** The phone the check measures: 390 pixels wide, as an iPhone 12 to 15. */
export const PHONE_VIEWPORT = { width: 390, height: 844 } as const;

/** Asserts that the page, and `element` when given, fit the viewport with no horizontal scroll. */
export async function expectNoHorizontalScroll(page: Page, element?: Locator): Promise<void> {
  await expect
    .poll(() => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), {
      message: 'the document scrolls sideways',
    })
    .toBe(true);
  if (element === undefined) return;
  const fits = await element.evaluate(
    (node) => node.scrollWidth <= node.clientWidth && node.getBoundingClientRect().right <= window.innerWidth,
  );
  expect(fits, 'the element is wider than its box or than the viewport').toBe(true);
}

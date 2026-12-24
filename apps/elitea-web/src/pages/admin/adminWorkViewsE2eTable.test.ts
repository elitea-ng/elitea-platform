/** The journeys' copy of the work-view table (`e2e/fixtures/adminNavViews.ts`) is the table of the console. */
import { describe, expect, it } from 'vitest';

import { WORK_VIEW_PAGES } from '../../../e2e/fixtures/adminNavViews';
import { adminWorkViews } from './adminWorkViews';

describe('the journeys table of work views', () => {
  it('holds the same views, pages and order as the console', () => {
    const table = Object.fromEntries(adminWorkViews().map((view) => [view.id, view.pages]));
    expect(WORK_VIEW_PAGES).toEqual(table);
  });
});

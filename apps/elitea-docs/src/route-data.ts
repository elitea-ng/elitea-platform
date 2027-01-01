/**
 * Starlight route middleware, for two pages.
 *
 * The home page is an ordinary documentation page with the side menu. On the
 * public site it is the landing, so there it loses the menu and the table of
 * contents. Its front matter cannot say so: `template: splash` holds for both
 * builds.
 *
 * The What's new page renders its entries through
 * a component (<WhatsNew />), so their headings are not the page's own
 * Markdown headings and Starlight leaves them out of the table of contents.
 * This adds them, in page order, within the configured heading levels.
 */
import { defineRouteMiddleware } from '@astrojs/starlight/route-data';

import { renderedEntries } from './whats-new';

const HOME_PAGE = '';
export const WHATS_NEW_PAGE = 'what-is-new';

type TocItem = NonNullable<App.Locals['starlightRoute']['toc']>['items'][number];

function inject(items: TocItem[], item: TocItem): void {
  const last = items.at(-1);
  if (!last || last.depth >= item.depth) items.push(item);
  else inject(last.children, item);
}

export const onRequest = defineRouteMiddleware(async (context) => {
  const route = context.locals.starlightRoute;
  if (route.id === HOME_PAGE && import.meta.env.DOCS_PUBLIC === true) {
    route.hasSidebar = false;
    route.toc = undefined;
  }
  if (route.id !== WHATS_NEW_PAGE || !route.toc) return;
  const { minHeadingLevel, maxHeadingLevel, items } = route.toc;
  for (const { headings } of await renderedEntries()) {
    for (const heading of headings) {
      if (heading.depth >= minHeadingLevel && heading.depth <= maxHeadingLevel) inject(items, { ...heading, children: [] });
    }
  }
});

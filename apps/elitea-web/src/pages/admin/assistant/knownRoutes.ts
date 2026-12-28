/**
 * The routes of the console an answer of the assistant may link to: the first
 * path segment of every item the console opens, and of the page of a plan. It is
 * read from the console's own item table, so a new page is linkable the day it
 * exists, and a segment that is not a page of the console never is.
 */
import { adminConsoleNavItems } from '../adminConsoleAreas';

import type { KnownRoutes } from './answerContainment';

let known: KnownRoutes | undefined;

export function knownConsoleRoutes(): KnownRoutes {
  if (known === undefined) {
    const segments = new Set<string>(['plans']);
    for (const entry of adminConsoleNavItems()) {
      for (const path of [entry.path, ...(entry.alsoOn ?? [])]) {
        const first = path.split('/').find((segment) => segment !== '');
        if (first !== undefined && /^[A-Za-z0-9._~-]+$/.test(first)) segments.add(first);
      }
    }
    known = segments;
  }
  return known;
}

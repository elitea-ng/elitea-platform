/**
 * One wiki page as the sections the search indexes (issue 3988).
 *
 * The page is cut with the document model (`parseWikiDocument`, issue 3983),
 * so a section's slug is the same one the reader gives its heading and a hit
 * jumps to exactly that heading. Each section carries its HEADING PATH
 * (`Section › H2 › H3`): the tree's section title, then every enclosing
 * heading below the page title.
 */
import { parseWikiDocument } from '@/entities/wiki';

import { plainText } from './searchText';

/** A page the search can open, as the workspace's page tree names it. */
export interface SearchPage {
  /** The tree's page id, what `?page=` carries. */
  readonly id: string;
  /** The manifest entry the body is read from. */
  readonly key: string;
  readonly title: string;
  /** The tree section's title; empty for a page outside any section. */
  readonly sectionTitle: string;
  /** A page the engine failed to write has no body to search. */
  readonly failed: boolean;
}

/** One searchable section. Plain data: it is posted to the search worker. */
export interface SearchSection {
  readonly pageId: string;
  readonly pageTitle: string;
  /** The tree section, then the enclosing headings (the page title left out). */
  readonly path: readonly string[];
  /** The heading's slug; null for the text above the first heading. */
  readonly slug: string | null;
  /** The section's own heading, searchable apart from its text. */
  readonly heading: string;
  readonly text: string;
}

/** The heading path of every slug: each heading under the ones that enclose it. */
function headingPaths(headings: readonly { depth: number; label: string; slug: string }[]): Map<string, string[]> {
  const paths = new Map<string, string[]>();
  const stack: { depth: number; label: string }[] = [];
  for (const heading of headings) {
    while (stack.length > 0 && (stack.at(-1)?.depth ?? 0) >= heading.depth) stack.pop();
    stack.push({ depth: heading.depth, label: heading.label });
    // The page title is shown apart; a path of only H1 would repeat it.
    paths.set(
      heading.slug,
      stack.filter((entry) => entry.depth > 1).map((entry) => entry.label),
    );
  }
  return paths;
}

/** The sections of one page's markdown, empty ones left out. */
export function pageSections(page: SearchPage, markdown: string): SearchSection[] {
  const document = parseWikiDocument(markdown);
  const paths = headingPaths(document.headings);
  const lead = page.sectionTitle === '' ? [] : [page.sectionTitle];
  const out: SearchSection[] = [];
  for (const section of document.sections) {
    const text = plainText(section.text);
    const heading = section.label ?? '';
    if (text === '' && heading === '') continue;
    const path = section.slug === null ? [] : (paths.get(section.slug) ?? []);
    out.push({ pageId: page.id, pageTitle: page.title, path: [...lead, ...path], slug: section.slug, heading, text });
  }
  return out;
}

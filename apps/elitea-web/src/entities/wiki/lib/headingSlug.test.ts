/**
 * The reader's heading slugs agree with the DeepWiki engine's section index
 * (issue 3991). The shared fixture was produced by this implementation; the
 * engine's suite (services/elitea-deepwiki-engine/tests/wiki_heading_slugs.rs)
 * reads the same file, so a `<wiki_page: page_key#slug>` citation the engine
 * hands out opens the heading it names here.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

import { createSlugger, slugify } from './headingSlug';
import { cleanHeading } from './wikiCitations';

const FIXTURE = join(
  import.meta.dirname,
  '../../../../../../conformance/provider/fixtures/deepwiki/sections/heading_slugs.json',
);

interface SlugFixture {
  readonly cases: readonly { readonly heading: string; readonly label: string; readonly slug: string }[];
  readonly pages: readonly { readonly labels: readonly string[]; readonly slugs: readonly string[] }[];
}

const fixture = JSON.parse(readFileSync(FIXTURE, 'utf8')) as SlugFixture;

describe('heading slugs shared with the engine', () => {
  it.each(fixture.cases)('$heading', ({ heading, label, slug }) => {
    const cleaned = cleanHeading(heading).label;
    expect(cleaned).toBe(label);
    expect(slugify(cleaned)).toBe(slug);
  });

  it('numbers a repeated slug per page', () => {
    for (const page of fixture.pages) {
      const slug = createSlugger();
      expect(page.labels.map((label) => slug(label))).toEqual(page.slugs);
    }
  });
});

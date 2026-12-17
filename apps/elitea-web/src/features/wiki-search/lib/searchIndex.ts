/**
 * The wiki's client-side search index (issue 3988): an inverted index over
 * heading sections, hand-written rather than a library — a wiki is 10–200
 * pages and under 2 MB, and what it needs is a few dozen lines.
 *
 * Words are folded (case and accents); every query word must match (AND); the
 * LAST word matches as a prefix, so results arrive while the user is still
 * typing it. A hit in the section's own heading or its page title counts for
 * more than one in the text.
 *
 * Pure and DOM-free: it is the search worker's whole state.
 */
import type { SearchSection } from './pageSections';
import { buildSnippet, type SnippetPart } from './snippet';
import { tokenize } from './searchText';

/** One content result: where it is, and the excerpt with its hits marked. */
export interface ContentHit {
  readonly pageId: string;
  readonly pageTitle: string;
  readonly path: readonly string[];
  readonly slug: string | null;
  readonly heading: string;
  readonly snippet: readonly SnippetPart[];
  /** The query's words as they matched, for the reader to highlight. */
  readonly words: readonly string[];
  readonly score: number;
}

interface Entry {
  readonly section: SearchSection;
  readonly heading: ReadonlySet<string>;
  readonly title: ReadonlySet<string>;
}

const HEADING_BONUS = 4;
const TITLE_BONUS = 2;

export interface SearchIndex {
  add: (sections: readonly SearchSection[]) => void;
  clear: () => void;
  query: (text: string, limit: number) => ContentHit[];
  /** How many sections are indexed. */
  readonly size: () => number;
}

/** The section ids whose words match `word`: exact, or (`prefix`) any word starting with it. */
function postingsFor(postings: Map<string, Map<number, number>>, word: string, prefix: boolean): Map<number, number> {
  if (!prefix) return postings.get(word) ?? new Map<number, number>();
  const out = new Map<number, number>();
  for (const [token, ids] of postings) {
    if (!token.startsWith(word)) continue;
    for (const [id, count] of ids) out.set(id, (out.get(id) ?? 0) + count);
  }
  return out;
}

/** Scores of the sections matching every word; the last word as a prefix. */
function matchAll(postings: Map<string, Map<number, number>>, words: readonly string[]): Map<number, number> {
  let scores: Map<number, number> | null = null;
  for (const [index, word] of words.entries()) {
    const hits = postingsFor(postings, word, index === words.length - 1);
    const next = new Map<number, number>();
    for (const [id, count] of hits) {
      if (scores !== null && !scores.has(id)) continue;
      next.set(id, (scores?.get(id) ?? 0) + 1 + Math.log(count));
    }
    scores = next;
  }
  return scores ?? new Map<number, number>();
}

function bonus(entry: Entry, words: readonly string[]): number {
  let extra = 0;
  for (const word of words) {
    if ([...entry.heading].some((token) => token.startsWith(word))) extra += HEADING_BONUS;
    if ([...entry.title].some((token) => token.startsWith(word))) extra += TITLE_BONUS;
  }
  return extra;
}

export function createSearchIndex(): SearchIndex {
  const entries: Entry[] = [];
  const postings = new Map<string, Map<number, number>>();

  const add = (sections: readonly SearchSection[]) => {
    for (const section of sections) {
      const id = entries.length;
      entries.push({ section, heading: new Set(tokenize(section.heading)), title: new Set(tokenize(section.pageTitle)) });
      for (const token of tokenize(`${section.heading} ${section.text}`)) {
        const ids = postings.get(token) ?? new Map<number, number>();
        ids.set(id, (ids.get(id) ?? 0) + 1);
        postings.set(token, ids);
      }
    }
  };

  const query = (text: string, limit: number): ContentHit[] => {
    const words = tokenize(text);
    if (words.length === 0) return [];
    const scores = matchAll(postings, words);
    const ranked = [...scores]
      .map(([id, score]) => ({ entry: entries[id], score }))
      .filter((hit): hit is { entry: Entry; score: number } => hit.entry !== undefined)
      .map((hit) => ({ ...hit, score: hit.score + bonus(hit.entry, words) }))
      .sort((a, b) => b.score - a.score)
      .slice(0, limit);
    return ranked.map(({ entry, score }) => ({
      pageId: entry.section.pageId,
      pageTitle: entry.section.pageTitle,
      path: entry.section.path,
      slug: entry.section.slug,
      heading: entry.section.heading,
      snippet: buildSnippet(entry.section.text === '' ? entry.section.heading : entry.section.text, words),
      words,
      score,
    }));
  };

  return {
    add,
    clear: () => {
      entries.length = 0;
      postings.clear();
    },
    query,
    size: () => entries.length,
  };
}

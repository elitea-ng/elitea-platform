/**
 * The messages between the page and the search worker (issue 3988), and the
 * one function that answers them. The worker file is only the wiring around
 * `answerSearchMessage`; the page uses the same function in-thread where no
 * worker can start (a test, a browser that refuses one), so both paths run
 * the same code.
 */
import type { ContentHit, SearchIndex } from './searchIndex';
import type { SearchSection } from './pageSections';

export type SearchRequest =
  | { readonly kind: 'reset' }
  | { readonly kind: 'add'; readonly sections: readonly SearchSection[] }
  | { readonly kind: 'query'; readonly id: number; readonly text: string; readonly limit: number };

export interface SearchResponse {
  readonly kind: 'results';
  readonly id: number;
  readonly hits: readonly ContentHit[];
}

/** The answer to one message, or null when it needs none. */
export function answerSearchMessage(index: SearchIndex, message: SearchRequest): SearchResponse | null {
  switch (message.kind) {
    case 'reset':
      index.clear();
      return null;
    case 'add':
      index.add(message.sections);
      return null;
    case 'query':
      return { kind: 'results', id: message.id, hits: index.query(message.text, message.limit) };
  }
}

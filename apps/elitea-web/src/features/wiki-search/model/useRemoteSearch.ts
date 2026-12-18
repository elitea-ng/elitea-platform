/**
 * The palette's two server searches (issue 3994 L3/L4): sections from the
 * wiki's index and symbols from its code, asked once the typing pauses.
 *
 * THE LOCAL HITS COME FIRST. A server search is an invoke and a few polls —
 * a few hundred milliseconds on a warm stack, more on a cold one — where the
 * browser index answers each keystroke. So the server is asked only after
 * `DEBOUNCE_MS` without typing and only for a query of `MIN_CHARS` or more,
 * and its rows join the list under their own label when they arrive. A
 * failed or slow server search removes nothing the local index found.
 *
 * Each answer is cached per wiki version and query, so typing back to an
 * earlier query does not ask again. `latencyMs` is how long the last answer
 * took, invoke to final poll: the measurement the design rests on.
 */
import { keepPreviousData, useQuery } from '@tanstack/react-query';

import { useDebounce } from '@/shared/lib/useDebounce';

import { searchSections } from '../api/sectionSearch';
import { searchSymbols } from '../api/symbolSearch';
import type { WikiQueryTarget } from '../api/wikiQueryTool';
import type { ServerSectionHit, WikiSymbolHit } from '../lib/remoteHits';

/** What the server searches read: the wiki's toolkit and the open version. */
export interface RemoteSearchSource {
  readonly target: WikiQueryTarget;
  /** Changes when another version opens: a cached answer is per version. */
  readonly versionKey: string;
  /** Whether a symbol can be opened here (a code host and a commit are known); no Symbols group otherwise. */
  readonly symbols: boolean;
}

interface RemoteHits {
  readonly sections: readonly ServerSectionHit[];
  readonly symbols: readonly WikiSymbolHit[];
}

const DEBOUNCE_MS = 300;
const MIN_CHARS = 2;
const CACHE_MS = 5 * 60_000;
const NO_SECTIONS: readonly ServerSectionHit[] = [];
const NO_SYMBOLS: readonly WikiSymbolHit[] = [];
const NO_HITS: RemoteHits = { sections: NO_SECTIONS, symbols: NO_SYMBOLS };

async function timed<T>(run: () => Promise<T>): Promise<{ readonly hits: T; readonly ms: number }> {
  const started = performance.now();
  const hits = await run();
  return { hits, ms: Math.round(performance.now() - started) };
}

function useRemoteQuery<T>(
  kind: 'sections' | 'symbols',
  source: RemoteSearchSource | undefined,
  query: string,
  enabled: boolean,
  run: (target: WikiQueryTarget, query: string, signal: AbortSignal) => Promise<T>,
) {
  const target = source?.target;
  return useQuery({
    queryKey: ['deepwiki', 'remote-search', kind, target?.projectId, target?.toolkitId, source?.versionKey, query],
    enabled: enabled && target !== undefined,
    queryFn: ({ signal }) => timed(() => run(target as WikiQueryTarget, query, signal)),
    staleTime: CACHE_MS,
    retry: false,
    // While the next query settles, the last answer stays on screen.
    placeholderData: keepPreviousData,
  });
}

type Answer<T> = { readonly hits: T; readonly ms: number } | undefined;

/** Both answers in: the longer of the two is how long the server took. */
function latencyOf(sections: Answer<unknown>, symbols: Answer<unknown>): number | undefined {
  return sections === undefined || symbols === undefined ? undefined : Math.max(sections.ms, symbols.ms);
}

type Query<T> = ReturnType<typeof useRemoteQuery<T>>;

/** What the palette shows from the two answers; symbols only where the source offers them. */
function answer(sections: Query<readonly ServerSectionHit[]>, symbols: Query<readonly WikiSymbolHit[]>, withSymbols: boolean) {
  const hits: RemoteHits = {
    sections: sections.data?.hits ?? NO_SECTIONS,
    symbols: withSymbols ? (symbols.data?.hits ?? NO_SYMBOLS) : NO_SYMBOLS,
  };
  const last = withSymbols ? symbols : sections;
  const fresh = !sections.isPlaceholderData && !last.isPlaceholderData;
  return {
    hits,
    searching: sections.isFetching || symbols.isFetching,
    latencyMs: fresh ? latencyOf(sections.data, last.data) : undefined,
  };
}

export function useRemoteSearch(source: RemoteSearchSource | undefined, active: boolean, text: string) {
  const query = text.trim();
  // The server is asked for the SETTLED query only: one typed past is never
  // asked, and while the next one settles the last answer stays listed
  // (rows do not vanish and come back on every keystroke).
  const settled = useDebounce(query, DEBOUNCE_MS);
  const shown = source !== undefined && active && query.length >= MIN_CHARS;
  const enabled = shown && settled.length >= MIN_CHARS;
  const withSymbols = source?.symbols ?? false;
  const sections = useRemoteQuery('sections', source, settled, enabled, searchSections);
  const symbols = useRemoteQuery('symbols', source, settled, enabled && withSymbols, searchSymbols);
  return shown ? answer(sections, symbols, withSymbols) : { hits: NO_HITS, searching: false, latencyMs: undefined };
}

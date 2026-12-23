/**
 * What an answer cites, as data (issues 3993 and 4016): ONE reading of the
 * `<code_source: …>`, `<document_source: …>` and `<wiki_page: key#slug>`
 * markers for every client. Web draws the result as its shared source chip
 * (`shared/ui/source-chip`), mobile as its Sources row.
 *
 * A marker `parseCitations` does not read stays in the text; it never becomes
 * a source. A code or document source carries a link only when
 * `buildSourceLink` can pin it to a commit; a wiki source carries the toolkit
 * only when the answer named exactly one wiki. Without them the client shows
 * a label, never a guessed link.
 */
import type { ToolkitId } from '../ids';
import { parseCitations, type WikiCitation } from './wikiCitations';
import { buildSourceLink } from './sourceLink';

/** What the surface knows about where the cited wiki or repository lives. */
export interface AnswerSourceContext {
  /** The DeepWiki toolkit the answer came from; wiki sources name it. */
  readonly toolkitId?: ToolkitId | null | undefined;
  readonly repository?: string | null | undefined;
  readonly providerType?: string | null | undefined;
  readonly commitHash?: string | null | undefined;
}

interface SourceBase {
  /** Stable within one answer: a repeated marker is one source. */
  readonly id: string;
  readonly label: string;
}

/** A cited wiki page. */
export interface WikiPageSource extends SourceBase {
  readonly kind: 'wiki';
  /** The tree's page id (`architecture/router`): the path under `wiki_pages/` without `.md`. */
  readonly page: string;
  readonly slug?: string;
  /** The wiki toolkit the page belongs to; absent when the answer did not say (or named several). */
  readonly toolkitId?: string;
}

/** A cited repository file or document. */
export interface FileSource extends SourceBase {
  readonly kind: 'code' | 'document';
  readonly path: string;
  readonly startLine?: number;
  readonly endLine?: number;
  /** The code-host link at the wiki's commit; absent when no exact link can be made. */
  readonly href?: string;
}

export type AnswerSource = WikiPageSource | FileSource;

const words = (text: string): string => text.replace(/[-_]+/g, ' ').trim();

/**
 * The tree's page id (`architecture/router`) a marker's page key names. The
 * engine may cite the object key (`{wiki}/wiki_pages/architecture/router.md`,
 * a manifest v3 version's `{wiki}/versions/{id}/wiki_pages/…`, or
 * `wiki_pages/…`); a deep link takes the tree id, which is the path under
 * `wiki_pages/` without `.md` (`buildWikiTree`), and the wiki opens it in the
 * version being read.
 */
export function wikiPageIdOf(key: string): string {
  const marker = key.lastIndexOf('wiki_pages/');
  const relative = marker >= 0 ? key.slice(marker + 'wiki_pages/'.length) : key;
  return relative.replace(/\.md$/i, '');
}

/** `architecture/router-core` is shown as `router core`: the page's own name, not its folder. */
function pageName(page: string): string {
  return words(page.split('/').filter(Boolean).at(-1) ?? page);
}

function wikiSource(citation: Extract<WikiCitation, { kind: 'wiki_page' }>, context: AnswerSourceContext): WikiPageSource {
  const page = wikiPageIdOf(citation.page);
  const label = citation.slug === undefined ? pageName(page) : `${pageName(page)} › ${words(citation.slug)}`;
  const toolkit = String(context.toolkitId ?? '').trim();
  return {
    id: `wiki:${page}#${citation.slug ?? ''}`,
    kind: 'wiki',
    label,
    page,
    ...(citation.slug === undefined ? {} : { slug: citation.slug }),
    ...(toolkit === '' ? {} : { toolkitId: toolkit }),
  };
}

function fileSource(citation: Extract<WikiCitation, { kind: 'file' }>, context: AnswerSourceContext): FileSource | null {
  if (citation.path === '') return null;
  const { startLine, endLine } = citation;
  const lines =
    startLine === undefined ? '' : ` · L${String(startLine)}${endLine === undefined || endLine === startLine ? '' : `–${String(endLine)}`}`;
  const label = `${citation.path}${lines}`;
  const href = buildSourceLink({
    repository: context.repository,
    providerType: context.providerType,
    commitHash: context.commitHash,
    path: citation.path,
    startLine,
    endLine,
  });
  return {
    id: `${citation.source}:${label}`,
    kind: citation.source,
    label,
    path: citation.path,
    ...(startLine === undefined ? {} : { startLine }),
    ...(endLine === undefined ? {} : { endLine }),
    ...(href === null ? {} : { href }),
  };
}

/** The sources the markers in `text` name, repeated ones once, in reading order. */
export function answerSourcesFromText(text: string, context: AnswerSourceContext = {}): AnswerSource[] {
  const seen = new Set<string>();
  const sources: AnswerSource[] = [];
  for (const citation of parseCitations(text)) {
    const source = citation.kind === 'wiki_page' ? wikiSource(citation, context) : fileSource(citation, context);
    if (source === null || seen.has(source.id)) continue;
    seen.add(source.id);
    sources.push(source);
  }
  return sources;
}

/**
 * The tool that queries a DeepWiki. Its output is JSON
 * `{"output": "<answer>", "toolkit_id": "41", "toolkit_type": "wikis_query", …}`,
 * which is where a wiki source learns which wiki it is in.
 */
export const WIKI_QUERY_TOOLKIT_TYPE = 'wikis_query';

/** `text` as JSON, or the one JSON object it wraps (a tool result inside an `<untrusted …>` envelope). */
function parsed(text: string): unknown {
  try {
    return JSON.parse(text) as unknown;
  } catch {
    const start = text.indexOf('{');
    const end = text.lastIndexOf('}');
    if (start < 0 || end <= start) return undefined;
    try {
      return JSON.parse(text.slice(start, end + 1)) as unknown;
    } catch {
      return undefined;
    }
  }
}

/** A tool output as an object: a JSON string (possibly encoded more than once) is read. */
export function toolOutputObject(raw: unknown): Record<string, unknown> | undefined {
  let value = raw;
  for (let depth = 0; depth < 3 && typeof value === 'string'; depth += 1) {
    value = parsed(value);
  }
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

/**
 * The wiki toolkit an answer was produced from, read from its tool outputs,
 * or null when no `wikis_query` call says, or when calls to more than one
 * wiki did: a marker does not name its wiki, so a source is then a label
 * rather than a link to the wrong one.
 */
export function wikiToolkitIdOf(outputs: readonly unknown[]): string | null {
  const ids = new Set<string>();
  for (const raw of outputs) {
    const output = toolOutputObject(raw);
    const id = output?.['toolkit_id'];
    if (output?.['toolkit_type'] === WIKI_QUERY_TOOLKIT_TYPE && (typeof id === 'string' || typeof id === 'number') && String(id) !== '') {
      ids.add(String(id));
    }
  }
  return ids.size === 1 ? ([...ids][0] ?? null) : null;
}

/** The tool family that searches an Inventory graph. */
export const INVENTORY_SEARCH_TOOLKIT_TYPE = 'inventory_search';

/** The most entities one tool output contributes. */
const MAX_CITED_ENTITIES = 20;

/** The Inventory entities one tool output cites, and the toolkit (graph) they are in. */
export interface InventoryCitations {
  readonly toolkitId: string;
  /** Entity names, in the engine's order, without blanks or repeats. */
  readonly entities: readonly string[];
}

/**
 * The entities an `inventory_search` call's output cites: the provider bridge
 * wraps the answer as `{"output": "<document>", "toolkit_id", "toolkit_type"}`
 * and an investigate document lists `citations` (`{entity_name}` or a
 * `{source_toolkit, file_path}` file, which is not an entity), the shape
 * Inventory Ask reads (`features/inventory-chat` `citedSources`). Null for
 * any other output, or one that cites no entity.
 */
export function inventoryCitationsOf(raw: unknown): InventoryCitations | null {
  const wrapper = toolOutputObject(raw);
  const id = wrapper?.['toolkit_id'];
  if (wrapper?.['toolkit_type'] !== INVENTORY_SEARCH_TOOLKIT_TYPE || (typeof id !== 'string' && typeof id !== 'number') || String(id) === '') return null;
  const citations = toolOutputObject(wrapper['output'])?.['citations'];
  const entities: string[] = [];
  for (const entry of Array.isArray(citations) ? (citations as readonly unknown[]) : []) {
    if (entities.length >= MAX_CITED_ENTITIES) break;
    const name = entry !== null && typeof entry === 'object' ? (entry as Record<string, unknown>)['entity_name'] : undefined;
    const text = typeof name === 'string' ? name.trim() : '';
    if (text !== '' && text.length <= 256 && !entities.includes(text)) entities.push(text);
  }
  return entities.length === 0 ? null : { toolkitId: String(id), entities };
}

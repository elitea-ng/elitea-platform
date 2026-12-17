/**
 * The ~160-character excerpt a content hit is shown with (issue 3988), cut
 * around the first hit and with every hit in it marked.
 */
import { foldWithMap, isWordStart } from './searchText';

/** A run of snippet text; `mark` runs are the hits. */
export interface SnippetPart {
  readonly text: string;
  readonly mark: boolean;
}

const WIDTH = 160;
/** How much of the window comes before the first hit. */
const LEAD = 50;

interface Span {
  readonly start: number;
  readonly end: number;
}

/**
 * Every place a query word starts a word of `text`, in the original text's
 * indices. Each word may be a prefix (`rout` marks `Router`).
 */
export function hitSpans(text: string, words: readonly string[]): Span[] {
  const { folded, origin } = foldWithMap(text);
  const spans: Span[] = [];
  for (const word of words) {
    if (word === '') continue;
    let at = folded.indexOf(word);
    while (at >= 0) {
      if (isWordStart(folded, at)) {
        spans.push({ start: origin[at] ?? 0, end: originalEnd(origin, at + word.length - 1, text.length) });
      }
      at = folded.indexOf(word, at + 1);
    }
  }
  return merge(spans);
}

/** Where the original character behind folded index `last` ends. */
function originalEnd(origin: readonly number[], last: number, length: number): number {
  const start = origin[last] ?? 0;
  for (let i = last + 1; i < origin.length; i += 1) {
    const next = origin[i] ?? length;
    if (next > start) return next;
  }
  return length;
}

function merge(spans: Span[]): Span[] {
  const sorted = [...spans].sort((a, b) => a.start - b.start);
  const out: Span[] = [];
  for (const span of sorted) {
    const last = out.at(-1);
    if (last !== undefined && span.start <= last.end) out[out.length - 1] = { start: last.start, end: Math.max(last.end, span.end) };
    else out.push(span);
  }
  return out;
}

/** The window: up to WIDTH characters, starting LEAD before the first hit, on word boundaries. */
function windowAround(text: string, first: number): Span {
  if (text.length <= WIDTH) return { start: 0, end: text.length };
  let start = Math.max(0, Math.min(first - LEAD, text.length - WIDTH));
  if (start > 0) {
    const space = text.indexOf(' ', start);
    if (space >= 0 && space < first) start = space + 1;
  }
  let end = Math.min(text.length, start + WIDTH);
  if (end < text.length) {
    const space = text.lastIndexOf(' ', end);
    if (space > first) end = space;
  }
  return { start, end };
}

/** The excerpt of `text` around the first hit of `words`, hits marked; ellipses where it was cut. */
export function buildSnippet(text: string, words: readonly string[]): SnippetPart[] {
  const spans = hitSpans(text, words);
  const view = windowAround(text, spans[0]?.start ?? 0);
  const parts: SnippetPart[] = [];
  const push = (part: string, mark: boolean) => {
    if (part !== '') parts.push({ text: part, mark });
  };
  push(view.start > 0 ? '… ' : '', false);
  let cursor = view.start;
  for (const span of spans) {
    if (span.end <= view.start || span.start >= view.end) continue;
    const start = Math.max(span.start, view.start);
    const end = Math.min(span.end, view.end);
    push(text.slice(cursor, start), false);
    push(text.slice(start, end), true);
    cursor = end;
  }
  push(text.slice(cursor, view.end), false);
  push(view.end < text.length ? ' …' : '', false);
  return parts;
}

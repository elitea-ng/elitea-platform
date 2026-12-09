/**
 * MDX shown as Markdown, never run (issue 3379, owner decision 2026-12-09).
 *
 * The legacy UI evaluated MDX at runtime, which runs code from an uploaded file
 * in the app's origin. This is a text transform only: nothing in the file is
 * evaluated, compiled or imported.
 *
 *  - ESM blocks (a paragraph that opens with `import` or `export`) are dropped.
 *  - The callout tags `Note`, `Tip`, `Warning`, `Caution` and `Info` become
 *    callout segments; their body is shown as Markdown.
 *  - Every other `<` outside code is escaped, so any other JSX tag and any
 *    `{…}` expression is shown as the literal text it is.
 *  - Fenced code blocks and inline code spans are kept as they are.
 */

export type MdxCalloutTone = 'note' | 'tip' | 'warning' | 'caution' | 'info';

type MdxSegment =
  | { readonly kind: 'markdown'; readonly markdown: string }
  | { readonly kind: 'callout'; readonly tone: MdxCalloutTone; readonly markdown: string };

const CALLOUT_TAGS: ReadonlyMap<string, MdxCalloutTone> = new Map([
  ['Note', 'note'],
  ['Tip', 'tip'],
  ['Warning', 'warning'],
  ['Caution', 'caution'],
  ['Info', 'info'],
]);

const FENCE_RE = /^\s{0,3}(`{3,}|~{3,})/;
const ESM_RE = /^(?:import|export)[\s{*]/;
const CALLOUT_OPEN_RE = /^\s{0,3}<(Note|Tip|Warning|Caution|Info)(?:\s[^>]*)?>(.*)$/;

/** Escapes `<` outside inline code spans, so no tag survives as markup. */
function escapeLine(line: string): string {
  return line
    .split(/(`+[^`]*`+)/)
    .map((part, index) => (index % 2 === 1 ? part : part.replaceAll('<', '&lt;')))
    .join('');
}

/** Removes the indentation every non-blank line shares, so an indented callout body is not read as a code block. */
function dedent(lines: readonly string[]): string {
  const indents = lines.filter((line) => line.trim() !== '').map((line) => /^\s*/.exec(line)?.[0].length ?? 0);
  const shared = indents.length === 0 ? 0 : Math.min(...indents);
  return lines.map((line) => line.slice(shared)).join('\n').trim();
}

interface ScanState {
  readonly segments: MdxSegment[];
  markdown: string[];
  fence: string | undefined;
  inEsm: boolean;
  callout: { readonly tag: string; readonly tone: MdxCalloutTone; readonly lines: string[] } | undefined;
}

function flushMarkdown(state: ScanState): void {
  if (state.markdown.length > 0) state.segments.push({ kind: 'markdown', markdown: state.markdown.join('\n') });
  state.markdown = [];
}

/** Collects one line of a callout body, and closes the callout at its closing tag. */
function appendCalloutLine(state: ScanState, line: string): void {
  const callout = state.callout;
  if (callout === undefined) return;
  const close = `</${callout.tag}>`;
  const closeAt = line.indexOf(close);
  if (closeAt === -1) {
    callout.lines.push(escapeLine(line));
    return;
  }
  callout.lines.push(escapeLine(line.slice(0, closeAt)));
  state.segments.push({ kind: 'callout', tone: callout.tone, markdown: dedent(callout.lines) });
  state.callout = undefined;
  const rest = line.slice(closeAt + close.length);
  if (rest.trim() !== '') state.markdown.push(escapeLine(rest));
}

function scanFencedLine(state: ScanState, line: string): boolean {
  const fence = FENCE_RE.exec(line)?.[1];
  if (state.fence !== undefined) {
    state.markdown.push(line);
    if (fence !== undefined && fence[0] === state.fence[0] && fence.length >= state.fence.length) state.fence = undefined;
    return true;
  }
  if (fence === undefined) return false;
  state.fence = fence;
  state.markdown.push(line);
  return true;
}

function scanLine(state: ScanState, line: string): void {
  if (state.callout !== undefined) {
    appendCalloutLine(state, line);
    return;
  }
  if (scanFencedLine(state, line)) return;
  if (state.inEsm) {
    state.inEsm = line.trim() !== '';
    return;
  }
  if (ESM_RE.test(line)) {
    state.inEsm = true;
    return;
  }
  const open = CALLOUT_OPEN_RE.exec(line);
  const tone = open === null ? undefined : CALLOUT_TAGS.get(open[1] ?? '');
  if (open !== null && tone !== undefined) {
    flushMarkdown(state);
    state.callout = { tag: open[1] ?? '', tone, lines: [] };
    appendCalloutLine(state, open[2] ?? '');
    return;
  }
  state.markdown.push(escapeLine(line));
}

/** Splits MDX source into Markdown and callout segments, as text only. */
export function mdxToSegments(source: string): MdxSegment[] {
  const state: ScanState = { segments: [], markdown: [], fence: undefined, inEsm: false, callout: undefined };
  for (const line of source.split(/\r?\n/)) scanLine(state, line);
  if (state.callout !== undefined) {
    // An unclosed callout: show what was collected as a callout anyway.
    state.segments.push({ kind: 'callout', tone: state.callout.tone, markdown: dedent(state.callout.lines) });
  }
  flushMarkdown(state);
  return state.segments;
}

/**
 * MDX shown as Markdown, never run (issue 3379, owner decision 2026-12-09).
 *
 * The legacy UI evaluated MDX at runtime, which runs code from an uploaded file
 * in the app's origin. This is a text transform only: nothing in the file is
 * evaluated, compiled or imported.
 *
 *  - ESM blocks are dropped: a paragraph whose FIRST line is an `import` or
 *    `export` statement (`import x from '…'`, `import '…'`, `export const …`,
 *    `export default …`, `export { … }`), up to the next blank line. Prose that
 *    merely starts a line with the word "export" is kept.
 *  - The callout tags `Note`, `Tip`, `Warning`, `Caution` and `Info` become
 *    callout segments; their body is shown as Markdown.
 *  - Every other `<` outside code is escaped, so any other JSX tag and any
 *    `{…}` expression is shown as the literal text it is.
 *  - Fenced code blocks, indented code blocks and inline code spans are kept
 *    as they are, at the top level and inside callouts alike.
 *  - A self-closing callout tag (`<Note />`) is not a callout; it is shown as
 *    text like any other tag.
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
const ESM_RE =
  /^(?:import\s*(?:['"]|[\w$*{][^'"]*\sfrom\s*['"]|\{[^}'"]*$)|export\s+(?:\{|\*|default\b|const\b|let\b|var\b|function\b|class\b|async\s+function\b|type\b|interface\b|enum\b))/;
const CALLOUT_OPEN_RE = /^\s{0,3}<(Note|Tip|Warning|Caution|Info)(\s[^>]*)?>(.*)$/;
const INDENTED_CODE_RE = /^(?: {4}|\t)/;

/** Escapes `<` outside inline code spans, so no tag survives as markup. */
function escapeLine(line: string): string {
  return line
    .split(/(`+[^`]*`+)/)
    .map((part, index) => (index % 2 === 1 ? part : part.replaceAll('<', '&lt;')))
    .join('');
}

/**
 * Escapes a run of Markdown lines, leaving code untouched: fenced blocks, and
 * indented blocks (a 4-space or tab indent after a blank line or another code
 * line). Markdown does not decode entities in code, so escaping there would
 * show `&lt;` literally.
 */
function escapeMarkdownLines(lines: readonly string[]): string {
  let fence: string | undefined;
  let previousBlankOrCode = true;
  return lines
    .map((line) => {
      const marker = FENCE_RE.exec(line)?.[1];
      if (fence !== undefined) {
        if (marker !== undefined && marker[0] === fence[0] && marker.length >= fence.length) fence = undefined;
        return line;
      }
      if (marker !== undefined) {
        fence = marker;
        return line;
      }
      const indentedCode = previousBlankOrCode && INDENTED_CODE_RE.test(line) && line.trim() !== '';
      previousBlankOrCode = line.trim() === '' || indentedCode;
      return indentedCode ? line : escapeLine(line);
    })
    .join('\n');
}

/** Removes the indentation every non-blank line shares, so an indented callout body is not read as a code block. */
function dedent(lines: readonly string[]): string[] {
  const indents = lines.filter((line) => line.trim() !== '').map((line) => /^\s*/.exec(line)?.[0].length ?? 0);
  const shared = indents.length === 0 ? 0 : Math.min(...indents);
  return lines.map((line) => line.slice(shared));
}

interface ScanState {
  readonly segments: MdxSegment[];
  markdown: string[];
  fence: string | undefined;
  inEsm: boolean;
  /** The previous line was blank (or this is the first line): an ESM block may start here. */
  paragraphStart: boolean;
  callout: { readonly tag: string; readonly tone: MdxCalloutTone; readonly lines: string[] } | undefined;
}

function flushMarkdown(state: ScanState): void {
  if (state.markdown.length > 0) state.segments.push({ kind: 'markdown', markdown: escapeMarkdownLines(state.markdown) });
  state.markdown = [];
}

function pushCallout(state: ScanState, tone: MdxCalloutTone, lines: readonly string[]): void {
  state.segments.push({ kind: 'callout', tone, markdown: escapeMarkdownLines(dedent(lines)).trim() });
}

/** Collects one line of a callout body, and closes the callout at its closing tag. */
function appendCalloutLine(state: ScanState, line: string): void {
  const callout = state.callout;
  if (callout === undefined) return;
  const close = `</${callout.tag}>`;
  const closeAt = line.indexOf(close);
  if (closeAt === -1) {
    callout.lines.push(line);
    return;
  }
  callout.lines.push(line.slice(0, closeAt));
  pushCallout(state, callout.tone, callout.lines);
  state.callout = undefined;
  const rest = line.slice(closeAt + close.length);
  if (rest.trim() !== '') state.markdown.push(rest);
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

/** The tone of a callout opening tag on this line, or `undefined`. A self-closing tag (`<Note />`) is not one. */
function calloutOpening(line: string): { readonly tag: string; readonly tone: MdxCalloutTone; readonly rest: string } | undefined {
  const open = CALLOUT_OPEN_RE.exec(line);
  if (open === null) return undefined;
  const tag = open[1] ?? '';
  const tone = CALLOUT_TAGS.get(tag);
  if (tone === undefined || (open[2] ?? '').trimEnd().endsWith('/')) return undefined;
  return { tag, tone, rest: open[3] ?? '' };
}

function scanLine(state: ScanState, line: string): void {
  if (state.callout !== undefined) {
    appendCalloutLine(state, line);
    return;
  }
  const paragraphStart = state.paragraphStart;
  state.paragraphStart = line.trim() === '';
  if (scanFencedLine(state, line)) return;
  if (state.inEsm) {
    state.inEsm = line.trim() !== '';
    return;
  }
  if (paragraphStart && ESM_RE.test(line)) {
    state.inEsm = true;
    return;
  }
  const opening = calloutOpening(line);
  if (opening !== undefined) {
    flushMarkdown(state);
    state.callout = { tag: opening.tag, tone: opening.tone, lines: [] };
    appendCalloutLine(state, opening.rest);
    return;
  }
  state.markdown.push(line);
}

/** Splits MDX source into Markdown and callout segments, as text only. */
export function mdxToSegments(source: string): MdxSegment[] {
  const state: ScanState = {
    segments: [],
    markdown: [],
    fence: undefined,
    inEsm: false,
    paragraphStart: true,
    callout: undefined,
  };
  for (const line of source.split(/\r?\n/)) scanLine(state, line);
  if (state.callout !== undefined) {
    // An unclosed callout: show what was collected as a callout anyway.
    pushCallout(state, state.callout.tone, state.callout.lines);
  }
  flushMarkdown(state);
  return state.segments;
}

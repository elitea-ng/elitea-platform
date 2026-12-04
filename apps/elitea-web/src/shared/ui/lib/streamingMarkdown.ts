/**
 * Pure block-boundary splitter for streaming Markdown rendering.
 *
 * Splits monotonically growing Markdown at the last safe top-level blank-line
 * boundary outside fenced code blocks, list/blockquote continuations, setext
 * underlines, and reference-link definitions so completed leading blocks can
 * stay frozen and memoized while only the trailing live block re-lexes.
 */

export interface StreamingMarkdownSplit {
  readonly completedSource: string;
  readonly trailingSource: string;
}

const FENCE_OPEN_RE = /^[ ]{0,3}(`{3,}|~{3,})(.*)$/;
const FENCE_CLOSE_RE = /^[ ]{0,3}(`{3,}|~{3,})[ \t]*\r?$/;
const BLANK_LINE_RE = /^[ \t]*\r?$/;
const CONTINUATION_LINE_RE = /^(?:[ \t]{4}|\t|[ ]{0,3}(?:[-*+][ \t]|\d{1,9}[.)][ \t]|>|\[[^\]]+\]:|={2,}[ \t]*\r?$|-{2,}[ \t]*\r?$))/;
const LINK_REF_DEF_RE = /^[ ]{0,3}\[[^\]]+\]:/m;

interface FenceState {
  char: '`' | '~' | null;
  length: number;
}

function advanceFenceState(line: string, fence: FenceState): void {
  if (fence.char === null) {
    const open = FENCE_OPEN_RE.exec(line);
    if (!open) return;
    const marker = open[1]!;
    const info = open[2] ?? '';
    if (marker[0] === '`' && info.includes('`')) return;
    fence.char = marker[0] as '`' | '~';
    fence.length = marker.length;
    return;
  }

  const close = FENCE_CLOSE_RE.exec(line);
  if (!close) return;
  const marker = close[1]!;
  if (marker[0] === fence.char && marker.length >= fence.length) {
    fence.char = null;
    fence.length = 0;
  }
}

export function splitStreamingMarkdown(source: string): StreamingMarkdownSplit {
  if (!source.includes('\n')) {
    return { completedSource: '', trailingSource: source };
  }

  const fence: FenceState = { char: null, length: 0 };
  let hasBlockContent = false;
  let pendingSplitAt = -1;
  let lastSafeBoundary = 0;
  let lineStart = 0;

  while (lineStart < source.length) {
    const newlineIdx = source.indexOf('\n', lineStart);
    const lineEnd = newlineIdx === -1 ? source.length : newlineIdx + 1;
    const line = source.slice(lineStart, lineEnd);

    advanceFenceState(line, fence);

    if (fence.char === null) {
      if (BLANK_LINE_RE.test(line)) {
        if (hasBlockContent && newlineIdx !== -1) {
          pendingSplitAt = lineEnd;
        }
      } else {
        if (pendingSplitAt !== -1 && !CONTINUATION_LINE_RE.test(line)) {
          lastSafeBoundary = pendingSplitAt;
        }
        pendingSplitAt = -1;
        hasBlockContent = true;
      }
    } else {
      pendingSplitAt = -1;
      hasBlockContent = true;
    }

    lineStart = lineEnd;
  }

  if (lastSafeBoundary <= 0) {
    return { completedSource: '', trailingSource: source };
  }

  const trailingSource = source.slice(lastSafeBoundary);
  if (LINK_REF_DEF_RE.test(trailingSource)) {
    return { completedSource: '', trailingSource: source };
  }

  return {
    completedSource: source.slice(0, lastSafeBoundary),
    trailingSource,
  };
}

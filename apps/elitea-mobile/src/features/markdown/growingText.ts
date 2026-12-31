/**
 * The Markdown source of an answer that is still being written: cut into blocks that no longer
 * change, and without the half-written marks at its end (`**bol` would show its stars, then
 * jump to bold).
 */

const FENCE = /^\s*(`{3,}|~{3,})/;
/** A line that may go on with the block above a blank line: indented, a list item, a quote, a table, HTML. */
const GOES_ON = /^(?:\s|[-*+](?:\s|$)|\d+[.)]?(?:\s|$)|>|\||<)/;
/** A link definition is read by the whole text: such a text stays in one piece. */
const DEFINITION = /^ {0,3}\[[^\]\n]+\]:/m;

/** The fence that is open at the end of `text`, or null. */
function openFence(text: string): string | null {
  let open: string | null = null;
  for (const line of text.split('\n')) {
    const mark = FENCE.exec(line)?.[1];
    if (mark === undefined) continue;
    if (open === null) open = mark;
    else if (mark[0] === open[0] && mark.length >= open.length && line.trim() === mark) open = null;
  }
  return open;
}

/** `text` in blocks; joined they are `text`. Only the last one can still change. */
export function splitBlocks(text: string): string[] {
  if (DEFINITION.test(text)) return [text];
  const blocks: string[] = [];
  let block = '';
  let open: string | null = null;
  let blank = false;
  for (const line of text.split(/(?<=\n)/)) {
    if (open === null && blank && line.trim() !== '' && !GOES_ON.test(line)) {
      blocks.push(block);
      block = '';
    }
    block += line;
    blank = line.trim() === '';
    const mark = FENCE.exec(line)?.[1];
    if (mark === undefined) continue;
    if (open === null) open = mark;
    else if (mark[0] === open[0] && mark.length >= open.length && line.trim() === mark) open = null;
  }
  if (block !== '') blocks.push(block);
  return blocks;
}

/** The inline marks of `line` that are still open, closed; a mark with nothing after it is left out. */
function closeInline(paragraph: string): string {
  let text = paragraph
    .replace(/!?\[([^\]\n]*)\]\([^)\n]*$/, '$1')
    .replace(/!?\[([^\]\n]*)\]?$/, '$1');
  if (((text.replace(/`[^`]*`/g, '').match(/`/g) ?? []).length) % 2 === 1) {
    return text.endsWith('`') ? text.slice(0, -1) : `${text}\``;
  }
  const plain = () => text.replace(/`[^`]*`/g, '');
  if ((plain().match(/\*\*/g) ?? []).length % 2 === 1) {
    if (/\*\*$/.test(text)) text = text.slice(0, -2);
    else text = `${text.replace(/\*$/, '')}**`;
  }
  if (/(?:^|[\s(])\*(?=[^\s*])[^*\n]*$/.test(plain())) text += '*';
  return text;
}

/** `text` as it can be drawn now: open marks closed, a line that is only a mark left out until its words come. */
export function closeOpenMarks(text: string): string {
  if (openFence(text) !== null) return text.replace(/\n\s*[`~]{1,2}$/, '');
  const start = text.lastIndexOf('\n\n') + 1;
  const head = text.slice(0, start);
  let tail = text.slice(start);
  tail = tail.replace(/(^|\n)[ \t]*(?:[-*+=_#>|`~]+|\d+[.)]?|[-*+][ \t]+(?:[*_`[]+|\[[ x]?\]?))[ \t]*$/, '$1');
  // A table is one only from its second line on: its first line waits for it.
  const lines = tail.replace(/^\n+/, '').split('\n');
  if (lines[0]?.startsWith('|') && !/^\|(?:\s*:?-+:?\s*\|)+\s*$/.test(lines[1] ?? '')) return head;
  return head + closeInline(tail);
}

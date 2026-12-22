/**
 * Text that comes from a server, a model or a tool, made safe to show.
 *
 * Such text is untrusted: an escape sequence can move the cursor and overwrite
 * a line of an approval dialog, a bidirectional mark can reverse a file name,
 * and a very long value can push the important part off the screen. Control and
 * formatting characters are shown as visible escapes, never sent to the
 * terminal, and every value has a length limit.
 */

/** C0 (except tab and LF), DEL, C1, zero-width, line/paragraph separators, bidi marks, tags, and lone surrogates. */
const UNSAFE = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u00ad\u061c\u180e\u200b-\u200f\u2028-\u202e\u2060-\u206f\ufeff\ufff9-\ufffb]|[\u{e0000}-\u{e007f}]|[\ud800-\udfff]/gu;

function escapeChar(char: string): string {
  return `\\u{${(char.codePointAt(0) ?? 0).toString(16)}}`;
}

/** Untrusted multi-line text: CRLF becomes LF, unsafe characters become visible escapes, bounded length. */
export function safeText(value: unknown, maxChars = 6_000): string {
  if (typeof value !== "string") return "";
  // Cut before the scan so that a huge value costs no more than the limit.
  const head = value.slice(0, maxChars).replace(/\r\n?/g, "\n").replace(UNSAFE, escapeChar);
  return value.length > maxChars ? `${head}… (${value.length - maxChars} more characters)` : head;
}

/** Untrusted text on one line (a name, a label, a title). */
export function safeLine(value: unknown, maxChars = 200): string {
  if (typeof value !== "string") return "";
  const line = safeText(value.replace(/\s+/g, " ").trim(), maxChars);
  return line;
}

/** Has no character that `safeText` would escape. */
export function isSafe(value: string): boolean {
  return !/[\n\t]/.test(value) && value.replace(UNSAFE, "") === value;
}

/** An id that a server gives and Pi prints or puts in an address; null for anything that is not a plain id. */
export function plainId(value: unknown): string | null {
  return typeof value === "string" && /^[\w.:-]{1,200}$/.test(value) ? value : null;
}

/** JSON text for an editor: unsafe characters become JSON escapes, so the value stays the same. */
export function safeJson(json: string): string {
  return json.replace(UNSAFE, (char) => [...Array(char.length).keys()].map((i) => `\\u${char.charCodeAt(i).toString(16).padStart(4, "0")}`).join(""));
}

/** Screen rows of a dialog's quoted text, on a terminal of 100 columns. */
export function rowsOf(value: string): number {
  return safeText(value, value.length).split("\n").reduce((rows, line) => rows + Math.max(Math.ceil(line.length / 96), 1), 0);
}

/** The first `maxRows` rows of `text`, and how many characters are missing. */
function firstRows(text: string, maxRows: number): string {
  const lines = text.split("\n");
  let rows = 0;
  for (const [i, line] of lines.entries()) {
    const room = maxRows - rows;
    rows += Math.max(Math.ceil(line.length / 96), 1);
    if (rows > maxRows) {
      const kept = [...lines.slice(0, i), ...(room > 0 ? [line.slice(0, room * 96)] : [])].join("\n");
      return `${kept}\n… (${text.length - kept.length} more characters)`;
    }
  }
  return text;
}

/** Untrusted prose, each line marked, so that it cannot imitate the extension's own lines in a dialog. */
export function quoted(value: unknown, maxChars = 2_000, maxRows = 60): string {
  return firstRows(safeText(value, maxChars), maxRows).split("\n").map((line) => `  | ${line}`).join("\n");
}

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

/** Untrusted prose, each line marked, so that it cannot imitate the extension's own lines in a dialog. */
export function quoted(value: unknown, maxChars = 2_000): string {
  return safeText(value, maxChars).split("\n").map((line) => `  | ${line}`).join("\n");
}

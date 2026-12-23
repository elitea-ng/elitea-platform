/**
 * Trimming a set of characters in one pass. The regular expression for it,
 * `/\/+$/`, retries at every character of a run that does not end the text,
 * so its time grows with the square of the run's length.
 */

/** `text` without the trailing characters that `chars` holds. */
export function trimEndChars(text: string, chars: string): string {
  let end = text.length;
  while (end > 0 && chars.includes(text.charAt(end - 1))) end -= 1;
  return text.slice(0, end);
}

/** `text` without the leading and trailing characters that `chars` holds. */
export function trimChars(text: string, chars: string): string {
  const head = trimEndChars(text, chars);
  let start = 0;
  while (start < head.length && chars.includes(head.charAt(start))) start += 1;
  return head.slice(start);
}

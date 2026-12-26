/**
 * Text from the model can hold characters a person cannot see: control
 * characters, zero-width characters, and the characters that change the
 * direction text is drawn in (they can make an id or a line of code read as
 * something it is not). Each one is shown as a visible marker, `⟦U+200B⟧`, and a
 * draft that holds any is flagged. Letters of right-to-left languages are not
 * touched: only these format and control characters are.
 */
const INVISIBLE = /[\p{Cc}\p{Cf}\u2028\u2029]/gu;

/** The text with every invisible character written out as `⟦U+XXXX⟧`. Line breaks and tabs stay, they are how text is laid out. */
export function markInvisible(text: string): string {
  return text.replace(INVISIBLE, (char) => {
    if (char === '\n' || char === '\t') return char;
    const code = char.codePointAt(0) ?? 0;
    return `⟦U+${code.toString(16).toUpperCase().padStart(4, '0')}⟧`;
  });
}

/** True when any string anywhere in the value holds an invisible character. */
export function containsInvisible(value: unknown): boolean {
  if (typeof value === 'string') return markInvisible(value) !== value;
  if (Array.isArray(value)) return value.some(containsInvisible);
  if (value !== null && typeof value === 'object') return Object.values(value).some(containsInvisible);
  return false;
}

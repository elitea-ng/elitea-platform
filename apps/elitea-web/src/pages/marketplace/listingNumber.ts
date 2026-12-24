/**
 * A Marketplace listing and its versions keep whole-number ids, which the API
 * hands out as text. The pin of a skill by reference takes them as numbers,
 * so this is the one place they are read: digits only, never zero, and a value
 * that does not fit is no id.
 */
export function listingNumber(text: string | undefined): number | undefined {
  if (text === undefined || !/^[1-9]\d{0,14}$/.test(text)) return undefined;
  return Number(text);
}

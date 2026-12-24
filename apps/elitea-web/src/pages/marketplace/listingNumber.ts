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

const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const NIL_GUID = '00000000-0000-0000-0000-000000000000';

/**
 * A version of a listing is a GUID since the switch (ADR-0068); the listing
 * keeps its number. The pin of a skill by reference and the upgrade plan take
 * the version as that text, so this is the one place it is read: a GUID that is
 * not the nil one, in lower case, or no id.
 */
export function listingVersionGuid(text: string | undefined): string | undefined {
  if (text === undefined || !GUID.test(text) || text === NIL_GUID) return undefined;
  return text.toLowerCase();
}

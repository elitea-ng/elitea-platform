import { wireId } from '@elitea/client-core/ids';
/**
 * The source a tool call names, as the row id the facade reads (issue 3901).
 *
 * The toolkit's settings keep source ids as they were saved, often as strings
 * (`sources: ["9010"]`), and this screen carries them as strings. The facade
 * expands `toolkit_id` into the source's credentials and reads it as a ROW ID:
 * a JSON number. It now accepts a string of digits too, but the request this
 * screen writes is the number, so it works against a facade of either age.
 *
 * Anything that is not plain digits is sent unchanged, so the facade refuses
 * it by name rather than receiving a number nobody chose (`Number('')` is 0,
 * `Number('abc')` is NaN, which JSON writes as null).
 */
export function sourceRowId(sourceToolkitId: string): number | string {
  if (!/^\d+$/.test(sourceToolkitId)) return sourceToolkitId;
  const id = wireId(sourceToolkitId);
  // Too long to be a number exactly: the string, which the facade reads too,
  // so a refusal names the id that is stored rather than a rounded one.
  return Number.isSafeInteger(id) ? id : sourceToolkitId;
}

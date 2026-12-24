/**
 * A GUID for each sample object of the design gallery (development builds only). The samples are
 * numbered for readability; the number becomes the last digits of a fixed, obviously made-up GUID.
 * Nothing here is ever sent anywhere.
 */
export function sampleId(n: number): string {
  return `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`;
}

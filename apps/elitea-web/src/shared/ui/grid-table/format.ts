/**
 * Cell text shared by every table: one date format and one number format, so a
 * column reads the same on every page.
 */

/** A date and time as the reader's locale writes it ("Dec 27, 2026, 9:05 AM"); empty for none, the raw text when it is no date. */
export function formatDateTime(value: string | number | null | undefined): string {
  if (value === null || value === undefined || value === '') return '';
  const parsed = new Date(value);
  if (Number.isNaN(parsed.getTime())) return String(value);
  return parsed.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
}

/** A whole or decimal number with the locale's grouping; use it in a column with `align: 'right'`. */
export function formatNumber(value: number | null | undefined): string {
  if (value === null || value === undefined || !Number.isFinite(value)) return '';
  return value.toLocaleString();
}

/** A date without the time ("Dec 27, 2026"), for a day such as an expiry; empty for none, the raw text when it is no date. */
export function formatDate(value: string | number | null | undefined): string {
  if (value === null || value === undefined || value === '') return '';
  const parsed = new Date(value);
  if (Number.isNaN(parsed.getTime())) return String(value);
  return parsed.toLocaleDateString(undefined, { dateStyle: 'medium' });
}

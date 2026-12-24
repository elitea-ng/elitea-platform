/** The address a sender calls, in full: the webhook's path on this site. */
export function fullAddress(address: string): string {
  return new URL(address, window.location.origin).toString();
}

/** A time for a person, or the word for "never". */
export function whenText(value: string | undefined, never: string): string {
  if (value === undefined) return never;
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? never : date.toLocaleString();
}

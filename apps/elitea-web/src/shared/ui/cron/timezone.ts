/**
 * Time zone helpers of a pipeline schedule (issue 3782).
 *
 * A schedule's cron runs in an IANA zone the author picks. Absent (null) is
 * UTC, which is what every schedule saved before the field existed uses. A new
 * schedule defaults to the zone of the browser, because that is the clock the
 * person who types "9am" has in mind.
 */

export const UTC_ZONE = 'UTC';

/** The zone of this browser, or UTC when the runtime cannot say. */
export function browserTimeZone(): string {
  try {
    const zone = new Intl.DateTimeFormat().resolvedOptions().timeZone;
    return typeof zone === 'string' && zone !== '' ? zone : UTC_ZONE;
  } catch {
    return UTC_ZONE;
  }
}

/** The zone a stored schedule is shown in: its own, or UTC when it has none. */
export function storedTimeZone(timezone: string | null | undefined): string {
  return typeof timezone === 'string' && timezone !== '' ? timezone : UTC_ZONE;
}

let cachedZones: readonly string[] | undefined;

function supportedZones(): readonly string[] {
  if (cachedZones !== undefined) return cachedZones;
  let zones: string[] = [];
  try {
    zones = Intl.supportedValuesOf('timeZone');
  } catch {
    zones = [];
  }
  cachedZones = [UTC_ZONE, ...zones.filter(zone => zone !== UTC_ZONE)];
  return cachedZones;
}

/** Every zone the picker offers, UTC first, plus `current` when the runtime does not list it. */
export function timeZoneOptions(current?: string): readonly string[] {
  const zones = supportedZones();
  return current !== undefined && current !== '' && !zones.includes(current) ? [current, ...zones] : zones;
}

/** True for a name `Intl` can format with; the server is the judge, this only avoids sending an obvious typo. */
function isKnownTimeZone(zone: string): boolean {
  try {
    new Intl.DateTimeFormat(undefined, { timeZone: zone });
    return true;
  } catch {
    return false;
  }
}

/**
 * An instant as the local date and time in `zone`, with the zone's short name
 * ("Mon, Dec 15, 2026, 9:00 AM GMT+1"). The instant is the server's `next_run`.
 */
export function formatInTimeZone(instant: string, zone: string): string {
  const date = new Date(instant);
  if (Number.isNaN(date.getTime())) return instant;
  const resolved = isKnownTimeZone(zone) ? zone : UTC_ZONE;
  return new Intl.DateTimeFormat(undefined, {
    timeZone: resolved,
    weekday: 'short',
    year: 'numeric',
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
    timeZoneName: 'short',
  }).format(date);
}

/**
 * The viewer's IANA time zone, sent as `tz` to the two Audit Trail heatmap
 * reads (ADR-0058 E10.7, issue 2479). The page labels day buckets with the
 * viewer's local date, so the server cuts them at the viewer's local
 * midnight. `undefined` when the runtime cannot name a zone: the server then
 * keeps UTC days.
 */
export function viewerTimeZone(): string | undefined {
  try {
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    return zone && zone.length <= 64 ? zone : undefined;
  } catch {
    return undefined;
  }
}

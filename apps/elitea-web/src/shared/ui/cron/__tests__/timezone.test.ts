import { afterEach, describe, expect, it, vi } from 'vitest';

import { browserTimeZone, formatInTimeZone, storedTimeZone, timeZoneOptions, UTC_ZONE } from '../timezone';

describe('schedule time zone helpers', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('shows UTC for a schedule with no zone', () => {
    expect(storedTimeZone(null)).toBe(UTC_ZONE);
    expect(storedTimeZone(undefined)).toBe(UTC_ZONE);
    expect(storedTimeZone('')).toBe(UTC_ZONE);
    expect(storedTimeZone('Europe/Berlin')).toBe('Europe/Berlin');
  });

  it('reads the browser zone, and falls back to UTC when the runtime cannot say', () => {
    const spy = vi.spyOn(Intl.DateTimeFormat.prototype, 'resolvedOptions');
    spy.mockReturnValue({ locale: 'en-US', calendar: 'gregory', numberingSystem: 'latn', timeZone: 'America/New_York' });
    expect(browserTimeZone()).toBe('America/New_York');
    spy.mockImplementation(() => {
      throw new Error('no Intl');
    });
    expect(browserTimeZone()).toBe(UTC_ZONE);
  });

  it('lists UTC first, and keeps a stored zone the runtime does not list', () => {
    expect(timeZoneOptions()[0]).toBe(UTC_ZONE);
    expect(timeZoneOptions()).toContain('Europe/Berlin');
    expect(timeZoneOptions('Mars/Olympus')[0]).toBe('Mars/Olympus');
  });

  it('formats an instant as the clock of the zone', () => {
    expect(formatInTimeZone('2026-02-03T03:00:00Z', 'Asia/Tokyo')).toMatch(/12:00/);
    expect(formatInTimeZone('2026-02-03T03:00:00Z', 'America/New_York')).toMatch(/10:00/);
    // An unknown zone reads as UTC rather than failing the whole card.
    expect(formatInTimeZone('2026-02-03T03:00:00Z', 'Nowhere/Land')).toMatch(/3:00/);
    expect(formatInTimeZone('not a date', 'UTC')).toBe('not a date');
  });
});

import { describe, expect, it } from 'vitest';

import { format } from 'date-fns';

import { formatNotificationTimestamp, normalizeNotificationTimestamp, notificationDay, relativeNotificationTime } from './timestamp';

describe('normalizeNotificationTimestamp', () => {
  it('joins a space-separated naive timestamp with T...Z (convertChatConversationMessages.js:22-24)', () => {
    expect(normalizeNotificationTimestamp('2026-01-01 12:00:00')).toBe('2026-01-01T12:00:00Z');
  });

  it('leaves a string already ending in Z unchanged', () => {
    expect(normalizeNotificationTimestamp('2026-01-01T12:00:00Z')).toBe('2026-01-01T12:00:00Z');
  });

  it('leaves a string carrying an explicit +offset unchanged', () => {
    expect(normalizeNotificationTimestamp('2026-01-01T12:00:00+02:00')).toBe('2026-01-01T12:00:00+02:00');
  });

  it('appends Z to a bare ISO string with no offset and no space', () => {
    expect(normalizeNotificationTimestamp('2026-01-01T12:00:00')).toBe('2026-01-01T12:00:00Z');
  });

  it('produces a Date-parseable UTC string', () => {
    const normalized = normalizeNotificationTimestamp('2026-01-01 12:00:00');
    expect(new Date(normalized).toISOString()).toBe('2026-01-01T12:00:00.000Z');
  });
});

describe('formatNotificationTimestamp', () => {
  it("renders the reference's `dd-MMM-yyyy, kk:mm`", () => {
    // The live page shows `12-Jun-2026, 15:55` for its one row.
    expect(formatNotificationTimestamp('2026-06-12T15:55:00Z')).toBe(
      format(new Date('2026-06-12T15:55:00Z'), 'dd-MMM-yyyy, kk:mm'),
    );
  });

  it('reads a zone-less backend timestamp as UTC, not as local time', () => {
    // The single-item notification endpoints return `2006-01-02T15:04:05`
    // with no zone. Without the normalise step the column shifts by the
    // viewer's offset, silently, and only for rows from those endpoints.
    expect(formatNotificationTimestamp('2026-06-12 15:55:00')).toBe(
      formatNotificationTimestamp('2026-06-12T15:55:00Z'),
    );
  });

  it('renders an empty cell rather than the words "Invalid Date"', () => {
    expect(formatNotificationTimestamp(undefined)).toBe('');
    expect(formatNotificationTimestamp('')).toBe('');
    expect(formatNotificationTimestamp('not a date')).toBe('');
  });
});

describe('relativeNotificationTime and notificationDay', () => {
  const now = Date.parse('2026-12-28T12:00:00Z');

  it('reads a time in the language given', () => {
    expect(relativeNotificationTime('2026-12-28T11:33:00Z', 'en', now)).toBe('27 minutes ago');
    expect(relativeNotificationTime('2026-12-28T10:00:00Z', 'en', now)).toBe('2 hours ago');
    expect(relativeNotificationTime('2026-12-28T10:00:00Z', 'de', now)).toBe('vor 2 Stunden');
    expect(relativeNotificationTime('not a time', 'en', now)).toBe('');
  });

  it('never reads the future as "in 0 minutes"', () => {
    expect(relativeNotificationTime('2026-12-28T12:00:20Z', 'en', now)).not.toMatch(/^in /);
  });

  it('puts a time in its calendar day', () => {
    const at = new Date(2026, 11, 28, 15, 0, 0);
    expect(notificationDay(new Date(2026, 11, 28, 1, 0, 0).toISOString(), at)).toBe('today');
    expect(notificationDay(new Date(2026, 11, 27, 23, 0, 0).toISOString(), at)).toBe('yesterday');
    expect(notificationDay(new Date(2026, 11, 24, 12, 0, 0).toISOString(), at)).toBe('week');
    expect(notificationDay(new Date(2026, 11, 1, 12, 0, 0).toISOString(), at)).toBe('earlier');
  });

  it('groups the rows of the visual fixture (up to 5 hours old) under Today only at midday, not at 00:05', () => {
    // `e2e/visual/notifications.visual.spec.ts` seeds rows 4 minutes to 5 hours
    // before its clock. With the clock at the real time of a run just after
    // midnight the older rows are in yesterday's group; the spec freezes the page
    // clock at noon, where all of them are today's.
    const fiveHours = 300 * 60_000;
    const midnightRun = new Date(2026, 11, 29, 0, 5, 0);
    const noon = new Date(2026, 11, 29, 12, 0, 0);
    expect(notificationDay(new Date(midnightRun.getTime() - fiveHours).toISOString(), midnightRun)).toBe('yesterday');
    expect(notificationDay(new Date(noon.getTime() - fiveHours).toISOString(), noon)).toBe('today');
  });
});

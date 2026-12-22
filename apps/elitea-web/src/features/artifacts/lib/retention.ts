import { t } from '@/shared/i18n';
import { RETENTION_MEASURES, type RetentionMeasure } from '@/shared/lib/date';

/**
 * The API stores a bucket's retention in whole days. A month is 30 days and a
 * year is 365 days, so the files are deleted after a fixed number of days and
 * never after a calendar month.
 */
const DAYS_PER_MEASURE: Readonly<Record<RetentionMeasure, number>> = { days: 1, weeks: 7, months: 30, years: 365 };

export interface RetentionPeriod {
  readonly value: number;
  readonly measure: RetentionMeasure;
}

export function retentionToDays(value: number, measure: RetentionMeasure): number {
  return value * DAYS_PER_MEASURE[measure];
}

/** The largest unit that divides the stored days exactly: 7 is 1 week, 20 stays 20 days. */
export function daysToRetention(days: number): RetentionPeriod {
  const measure = [...RETENTION_MEASURES].reverse().find((unit) => days > 0 && days % DAYS_PER_MEASURE[unit] === 0) ?? 'days';
  return { value: days / DAYS_PER_MEASURE[measure], measure };
}

export function retentionMeasureLabel(measure: RetentionMeasure): string {
  switch (measure) {
    case 'days':
      return t('artifacts.retention.days', 'Days');
    case 'weeks':
      return t('artifacts.retention.weeks', 'Weeks');
    case 'months':
      return t('artifacts.retention.months', 'Months');
    case 'years':
      return t('artifacts.retention.years', 'Years');
  }
}

/** Bucket info: the period in its unit, and the stored days when the unit is not days. */
export function retentionText(days: number | null): string {
  if (days === null) return t('artifacts.table.retentionNone', 'No expiration');
  const { value, measure } = daysToRetention(days);
  const inDays = t('artifacts.table.retentionInDays', '{{count}} days', { count: days });
  switch (measure) {
    case 'days':
      return value === 1 ? t('artifacts.table.retentionOneDay', '1 day') : inDays;
    case 'weeks':
      return value === 1
        ? t('artifacts.table.retentionOneWeek', '1 week ({{days}} days)', { days })
        : t('artifacts.table.retentionWeeks', '{{value}} weeks ({{days}} days)', { value, days });
    case 'months':
      return value === 1
        ? t('artifacts.table.retentionOneMonth', '1 month ({{days}} days)', { days })
        : t('artifacts.table.retentionMonths', '{{value}} months ({{days}} days)', { value, days });
    case 'years':
      return value === 1
        ? t('artifacts.table.retentionOneYear', '1 year ({{days}} days)', { days })
        : t('artifacts.table.retentionYears', '{{value}} years ({{days}} days)', { value, days });
  }
}

import { describe, expect, it } from 'vitest';

import { EliteaApiError } from '@/shared/api/generated/mutator';

import { scheduleRefusalMessage } from './scheduleRefusal';

function refusal(status: number, body: unknown): EliteaApiError {
  return new EliteaApiError({ kind: 'http', status, url: 'https://example.test/api/v2/pipeline_schedules', body });
}

describe('scheduleRefusalMessage', () => {
  it.each([
    ['schedule_too_frequent', /more often than every 5 minutes/],
    ['schedule_timezone_invalid', /time zone is not known/],
    ['schedule_cron_timezone_prefix', /Remove CRON_TZ=/],
  ])('maps %s to its own sentence', (code, expected) => {
    expect(scheduleRefusalMessage(refusal(400, { error: 'server text', code }))).toMatch(expected);
  });

  it('leaves every other failure to the caller', () => {
    expect(scheduleRefusalMessage(refusal(400, { error: 'the input is too long' }))).toBeUndefined();
    expect(scheduleRefusalMessage(refusal(500, { code: 'schedule_too_frequent' }))).toBeUndefined();
    expect(scheduleRefusalMessage(new Error('boom'))).toBeUndefined();
  });
});

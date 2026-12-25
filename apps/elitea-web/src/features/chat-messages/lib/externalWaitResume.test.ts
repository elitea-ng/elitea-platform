import { describe, expect, it } from 'vitest';

import { externalWaitResumeLine, formatWaited, readExternalWaitResumes, type ExternalWaitResume } from './externalWaitResume';
import { unattendedMarksOf } from './unattendedMarks';

const base = { wait_id: '20000000-0000-4000-8000-000000000001', outcome: null, resumed_by: 'condition', person_id: null, person_name: null, counts: null, waited_minutes: 12, continued_automatically: false, pr_number: 123, new_sha: null } as const;
const line = (extra: Record<string, unknown>): string => externalWaitResumeLine({ ...base, ...extra } as ExternalWaitResume);

describe('externalWaitResumeLine', () => {
  it('says how CI ended when the wait completed', () => {
    expect(line({ status: 'completed', outcome: 'failure', counts: { failure: 2, success: 15, pending: 0 } })).toBe('CI finished: 2 failed, 15 passed. Continuing.');
    expect(line({ status: 'completed' })).toBe('CI finished. Continuing.');
  });

  it('formats the time waited when it timed out', () => {
    expect(line({ status: 'timed_out', resumed_by: 'timeout', waited_minutes: 360 })).toBe('Stopped waiting after 6 h (timed out). Continuing.');
    expect(line({ status: 'timed_out', waited_minutes: 45 })).toBe('Stopped waiting after 45 min (timed out). Continuing.');
    expect(formatWaited(90)).toBe('1 h 30 min');
  });

  it('says a new commit replaced the one waited on', () => {
    expect(line({ status: 'superseded', new_sha: 'f'.repeat(40) })).toBe('The pull request has a new commit. Continuing.');
  });

  it('names the person who continued early, a participant when the name is unknown, and counts the pending checks', () => {
    const early = { status: 'resumed_early', resumed_by: 'person', person_id: '00000007-0000-4000-8001-000000000000' };
    expect(line({ ...early, person_name: 'Ada Lovelace', counts: { pending: 3 } })).toBe('Continued by Ada Lovelace before CI finished: 3 checks still running.');
    expect(line({ ...early, counts: { pending: 1 } })).toBe('Continued by a participant before CI finished: 1 check still running.');
    expect(line({ ...early, person_name: 'Ada Lovelace' })).toBe('Continued by Ada Lovelace before CI finished.');
  });

  it('has a line for no checks and for an unreadable CI status', () => {
    expect(line({ status: 'no_checks' })).toBe('No CI checks appeared. Continuing.');
    expect(line({ status: 'unavailable' })).toBe('Could not read CI status. Continuing.');
  });
});

describe('readExternalWaitResumes', () => {
  it('keeps the valid entries in order and skips one that does not fit', () => {
    const read = readExternalWaitResumes([{ ...base, status: 'completed' }, { status: 'bogus' }, 'x', { ...base, status: 'superseded' }]);
    expect(read.map((entry) => entry.status)).toEqual(['completed', 'superseded']);
  });

  it('answers an empty list for anything that is not a list', () => {
    expect(readExternalWaitResumes(undefined)).toEqual([]);
    expect(readExternalWaitResumes({ status: 'completed' })).toEqual([]);
  });

  it('rides the persisted meta onto the answer marks', () => {
    expect(unattendedMarksOf({ external_wait_resumes: [{ ...base, status: 'completed' }] }).externalWaitResumes).toHaveLength(1);
    expect(unattendedMarksOf({}).externalWaitResumes).toBeUndefined();
  });
});

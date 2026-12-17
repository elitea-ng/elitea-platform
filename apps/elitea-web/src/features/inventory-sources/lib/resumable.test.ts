/**
 * Resume is offered only where the last run stopped short: a source that
 * completed has nothing to resume, and one that is running or was never run
 * has no finished files to reuse.
 */
import { describe, expect, it } from 'vitest';

import { isResumable } from './resumable';

describe('isResumable', () => {
  it('offers a resume after a failed or interrupted run', () => {
    // An Interrupted run (issue 3923) reads as `error` too.
    expect(isResumable('error')).toBe(true);
    expect(isResumable(' Error ')).toBe(true);
  });

  it('offers none after a completed run, during a run, or before the first one', () => {
    for (const status of ['completed', 'done', 'in_progress', 'ingesting', 'pending', '']) {
      expect(isResumable(status)).toBe(false);
    }
  });
});

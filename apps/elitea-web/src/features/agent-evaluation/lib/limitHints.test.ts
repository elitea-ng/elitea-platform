import { describe, expect, it } from 'vitest';

import { limitHints } from './limitHints';
import { EMPTY_SUITE_FORM, type SuiteForm } from './suiteForm';

const form = (patch: Partial<SuiteForm>): SuiteForm => ({ ...EMPTY_SUITE_FORM, ...patch });

describe('limitHints', () => {
  it('shows no cost or per-case hint for an empty form, and says the setting needs a run limit', () => {
    const hints = limitHints(form({}));
    expect(hints.costs).toBeUndefined();
    expect(hints.perCase).toBeUndefined();
    expect(hints.whenReached).toContain('only when a tokens per run or cost per run limit is set');
  });

  it('warns that a cost limit alone may not stop the run', () => {
    const hints = limitHints(form({ costLimitPerRun: '0.002' }));
    expect(hints.costs).toContain('estimate');
    expect(hints.costs).toContain('Add a tokens per run limit');
  });

  it('does not ask for a token limit when one is set', () => {
    const hints = limitHints(form({ costLimitPerRun: '0.002', tokenLimitPerRun: '1000' }));
    expect(hints.costs).not.toContain('Add a tokens per run limit');
    expect(hints.costs).toContain('estimate');
  });

  it('says what Only report it does once a run limit is set', () => {
    const report = limitHints(form({ tokenLimitPerRun: '1000', onRunLimit: 'report' }));
    expect(report.whenReached).toContain('Only report it');
    expect(report.whenReached).toContain('finishes');
    const stop = limitHints(form({ tokenLimitPerRun: '1000', onRunLimit: 'stop' }));
    expect(stop.whenReached).toContain('ends as errored');
  });

  it('explains a per-case limit', () => {
    expect(limitHints(form({ tokenLimitPerCase: '110' })).perCase).toContain('does not stop the run');
    expect(limitHints(form({ costLimitPerCase: '0.0008' })).perCase).toBeDefined();
  });

  it('ignores a blank field', () => {
    expect(limitHints(form({ costLimitPerRun: '  ' })).costs).toBeUndefined();
  });
});

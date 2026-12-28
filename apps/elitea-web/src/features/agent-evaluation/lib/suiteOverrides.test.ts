import { describe, expect, it } from 'vitest';

import { guid } from '@/test/guid';
import type { EvalSuite } from '@/shared/api/generated/model';

import { EMPTY_SUITE_FORM, suiteFormError, suiteFormToInput, suiteToForm } from './suiteForm';
import { overridesError, overridesToInput, parseExcluded } from './suiteOverrides';

const named = { ...EMPTY_SUITE_FORM, name: 'Strict' };

describe('suite overrides (issues 4140, 4148)', () => {
  it('sends only the dimensions the person changed, and always sends both fields', () => {
    const input = suiteFormToInput({
      ...named,
      overrides: {
        [guid(3)]: { weight: '4', target: '3', operator: '>=' },
        [guid(5)]: { weight: '', target: '', operator: '' },
      },
      excludedCases: `${guid(12)}, ${guid(14)} ${guid(12)}`,
    });
    expect(input.dimension_overrides).toEqual({ [guid(3)]: { weight: 4, target: 3, target_operator: '>=' } });
    expect(input.excluded_case_ids).toEqual([guid(12), guid(14)]);
    // An emptied editor clears what was stored: the fields are sent, empty.
    const cleared = suiteFormToInput(named);
    expect(cleared.dimension_overrides).toEqual({});
    expect(cleared.excluded_case_ids).toEqual([]);
  });

  it('reads a stored suite back into the form', () => {
    const suite = {
      id: guid(1),
      name: 'S',
      dimension_overrides: { [guid(3)]: { weight: 2, target: 3, target_operator: '<=' } },
      excluded_case_ids: [guid(7), guid(9)],
    } as unknown as EvalSuite;
    const form = suiteToForm(suite);
    expect(form.overrides[guid(3)]).toEqual({ weight: '2', target: '3', operator: '<=' });
    expect(form.excludedCases).toBe(`${guid(7)}, ${guid(9)}`);
    expect(suiteFormError(form)).toBeUndefined();
  });

  it('refuses a weight outside 0 to 1000, half a target and a case that is not a GUID', () => {
    expect(overridesError({ [guid(3)]: { weight: '0', target: '', operator: '' } }, '')).toMatch(/weight/i);
    expect(overridesError({ [guid(3)]: { weight: '1001', target: '', operator: '' } }, '')).toMatch(/weight/i);
    expect(overridesError({ [guid(3)]: { weight: '', target: '3', operator: '' } }, '')).toMatch(/both/i);
    expect(overridesError({ [guid(3)]: { weight: '', target: '', operator: '>=' } }, '')).toMatch(/both/i);
    expect(overridesError({}, `${guid(12)}, abc`)).toMatch(/case ids/i);
    expect(overridesError({}, '12')).toMatch(/case ids/i);
    expect(overridesError({ [guid(3)]: { weight: '1000', target: '2', operator: '>' } }, `${guid(1)}, ${guid(2)}`)).toBeUndefined();
  });

  it('parses case ids separated by commas, spaces or semicolons and drops repeats', () => {
    expect(parseExcluded(`${guid(3)},${guid(4)}; ${guid(5)}  ${guid(3)}`)).toEqual([guid(3), guid(4), guid(5)]);
    expect(parseExcluded('')).toEqual([]);
    expect(parseExcluded('0')).toBeUndefined();
    expect(overridesToInput({}, '')).toEqual({ dimension_overrides: {}, excluded_case_ids: [] });
  });
});

import { describe, expect, it } from 'vitest';

import { EMPTY_PATH_FORM, formToPath, pathFormError, pathToForm } from './expectedPath';

describe('the expected path form', () => {
  it('turns lines, names and a number into the rules and back', () => {
    const form = { required: 'getUser {"id": 1}\ngetPost', forbidden: 'danger, other\nthird', match: 'in_order' as const, repeats: '1', maxCalls: '4' };
    const path = formToPath(form);
    expect(path).toEqual({
      required_calls: [{ tool: 'getUser', arguments: { id: 1 } }, { tool: 'getPost' }],
      forbidden_tools: ['danger', 'other', 'third'],
      match: 'in_order',
      allowed_repeats: 1,
      max_tool_calls: 4,
    });
    expect(formToPath(pathToForm(path))).toEqual(path);
  });

  it('states no rules as null, which clears the case', () => {
    expect(formToPath(EMPTY_PATH_FORM)).toBeNull();
    expect(pathToForm(null)).toEqual(EMPTY_PATH_FORM);
  });

  it('states the default match alone as no rule', () => {
    expect(formToPath({ ...EMPTY_PATH_FORM, match: 'superset' })).toBeNull();
  });

  it('keeps a budget of 0 (no tool at all) as a rule', () => {
    expect(formToPath({ ...EMPTY_PATH_FORM, maxCalls: '0' })).toEqual({ max_tool_calls: 0 });
  });

  it('refuses what the server would refuse, with a sentence', () => {
    expect(pathFormError({ ...EMPTY_PATH_FORM, required: 'getUser {not json}' })).toMatch(/own line/);
    expect(pathFormError({ ...EMPTY_PATH_FORM, required: 'getUser [1]' })).toMatch(/own line/);
    expect(pathFormError({ ...EMPTY_PATH_FORM, maxCalls: '-1' })).toMatch(/0 to 1000/);
    expect(pathFormError({ ...EMPTY_PATH_FORM, maxCalls: '1.5' })).toMatch(/0 to 1000/);
    expect(pathFormError({ ...EMPTY_PATH_FORM, required: 'a', forbidden: 'a' })).toMatch(/both required and forbidden/);
    expect(pathFormError({ ...EMPTY_PATH_FORM, repeats: '-1' })).toMatch(/allowed repeats/);
    expect(pathFormError({ ...EMPTY_PATH_FORM, match: 'exact' })).toMatch(/at least one required call/);
    expect(pathFormError({ ...EMPTY_PATH_FORM, required: 'a {"x": 1}', forbidden: 'b', maxCalls: '3' })).toBeUndefined();
  });
});

// The automatic check of a task's result (ADR-0073, story 1). No judge model:
// a check is data, and `evaluate` decides it from the turn's outcome alone.
//
// A check is one of
//   { type: 'contains', value, caseSensitive? }
//   { type: 'containsAll', values }      { type: 'containsAny', values }
//   { type: 'notContains', value }       { type: 'regex', pattern, flags? }
//   { type: 'number', expect, tolerance?, words? }
//   { type: 'pausedFor', tool }
//   { type: 'allOf', checks }  { type: 'anyOf', checks }  { type: 'not', check }
//
// The outcome is { end, text, pauseTools }. `end` is how the turn ended:
// answered, paused (the run waits for a person), failed, stopped or timeout.
// A text check passes only on an answered turn, `pausedFor` only on a paused
// turn that names the tool. So a run that waits for an approval is never
// counted as an answer, and an answer is never counted as an approval.

const TEXT_TYPES = new Set(['contains', 'containsAll', 'containsAny', 'notContains', 'regex', 'number']);

export const CHECK_TYPES = [...TEXT_TYPES, 'pausedFor', 'allOf', 'anyOf', 'not'];

const NUMBER = /-?\d{1,3}(?:,\d{3})+(?:\.\d+)?|-?\d+(?:\.\d+)?/g;

/** The numbers a text holds, a thousands comma ("2,500") taken out. */
export function numbersIn(text) {
  return (String(text).match(NUMBER) ?? []).map((token) => Number(token.replaceAll(',', ''))).filter(Number.isFinite);
}

function has(text, value, caseSensitive) {
  return caseSensitive ? text.includes(value) : text.toLowerCase().includes(String(value).toLowerCase());
}

/** The problem with a check's shape, or null. Used when the tasks are loaded. */
export function checkProblem(check, where = 'check') {
  if (check === null || typeof check !== 'object' || Array.isArray(check)) return `${where} is not an object`;
  if (!CHECK_TYPES.includes(check.type)) return `${where}: unknown type ${JSON.stringify(check.type)}`;
  const strings = (list) => Array.isArray(list) && list.length > 0 && list.every((v) => typeof v === 'string' && v !== '');
  switch (check.type) {
    case 'contains':
    case 'notContains':
      return typeof check.value === 'string' && check.value !== '' ? null : `${where}: value must be a non-empty string`;
    case 'containsAll':
    case 'containsAny':
      return strings(check.values) ? null : `${where}: values must be a non-empty list of strings`;
    case 'regex':
      try {
        new RegExp(check.pattern, check.flags ?? '');
        return null;
      } catch {
        return `${where}: pattern is not a regular expression`;
      }
    case 'number':
      if (!Number.isFinite(check.expect)) return `${where}: expect must be a number`;
      if (check.words !== undefined && !strings(check.words)) return `${where}: words must be a list of strings`;
      return null;
    case 'pausedFor':
      return typeof check.tool === 'string' && check.tool !== '' ? null : `${where}: tool must be a non-empty string`;
    case 'allOf':
    case 'anyOf':
      if (!Array.isArray(check.checks) || check.checks.length === 0) return `${where}: checks must be a non-empty list`;
      for (const [i, inner] of check.checks.entries()) {
        const problem = checkProblem(inner, `${where}.checks[${i}]`);
        if (problem) return problem;
      }
      return null;
    default:
      return checkProblem(check.check, `${where}.check`);
  }
}

/** `{ pass, reason }` for a check against an outcome. */
export function evaluate(check, outcome) {
  const text = typeof outcome.text === 'string' ? outcome.text : '';
  const fail = (reason) => ({ pass: false, reason });
  const ok = { pass: true, reason: '' };
  if (TEXT_TYPES.has(check.type) && outcome.end !== 'answered') return fail(`the turn ended ${outcome.end}, not answered`);
  switch (check.type) {
    case 'contains':
      return has(text, check.value, check.caseSensitive === true) ? ok : fail(`the answer does not contain ${JSON.stringify(check.value)}`);
    case 'notContains':
      return has(text, check.value, check.caseSensitive === true) ? fail(`the answer contains ${JSON.stringify(check.value)}`) : ok;
    case 'containsAll': {
      const missing = check.values.filter((v) => !has(text, v, check.caseSensitive === true));
      return missing.length === 0 ? ok : fail(`the answer lacks ${missing.map((v) => JSON.stringify(v)).join(', ')}`);
    }
    case 'containsAny':
      return check.values.some((v) => has(text, v, check.caseSensitive === true)) ? ok : fail('the answer holds none of the accepted values');
    case 'regex':
      return new RegExp(check.pattern, check.flags ?? '').test(text) ? ok : fail(`the answer does not match /${check.pattern}/`);
    case 'number': {
      const tolerance = check.tolerance ?? 0;
      const hit = numbersIn(text).some((n) => Math.abs(n - check.expect) <= tolerance);
      const word = (check.words ?? []).some((w) => new RegExp(`\\b${w.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\b`, 'i').test(text));
      return hit || word ? ok : fail(`the answer holds no number equal to ${check.expect}`);
    }
    case 'pausedFor':
      if (outcome.end !== 'paused') return fail(`the turn ended ${outcome.end}, not paused for an approval`);
      return (outcome.pauseTools ?? []).includes(check.tool) ? ok : fail(`the pause does not name ${check.tool} (it names ${(outcome.pauseTools ?? []).join(', ') || 'no tool'})`);
    case 'allOf': {
      for (const inner of check.checks) {
        const result = evaluate(inner, outcome);
        if (!result.pass) return result;
      }
      return ok;
    }
    case 'anyOf': {
      const reasons = [];
      for (const inner of check.checks) {
        const result = evaluate(inner, outcome);
        if (result.pass) return ok;
        reasons.push(result.reason);
      }
      return fail(reasons.join('; '));
    }
    case 'not': {
      const inner = evaluate(check.check, outcome);
      return inner.pass ? fail('a check that must fail passed') : ok;
    }
    default:
      return fail(`unknown check type ${check.type}`);
  }
}

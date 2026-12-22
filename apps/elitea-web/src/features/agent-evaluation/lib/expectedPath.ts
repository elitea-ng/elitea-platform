/**
 * The expected tool path of a case (issue 4135) as the editor holds it.
 *
 * Three plain fields, converted once at save, like the suite form: required
 * calls one per line (`tool` or `tool {"argument": value}`), forbidden tools
 * separated by commas or new lines, and the most tool calls. The platform
 * judges them with code on every step of the run; the editor only states them.
 */
import type { EvalExpectedPath } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

export interface ExpectedPathForm {
  required: string;
  forbidden: string;
  maxCalls: string;
}

export const EMPTY_PATH_FORM: ExpectedPathForm = { required: '', forbidden: '', maxCalls: '' };

/** The server's bounds (evaluation.MaxToolCallsBudget and friends). */
const MAX_CALLS = 1000;

export function pathToForm(path: EvalExpectedPath | null | undefined): ExpectedPathForm {
  if (path === null || path === undefined) return EMPTY_PATH_FORM;
  return {
    required: (path.required_calls ?? [])
      .map((call) =>
        call.arguments !== undefined && Object.keys(call.arguments).length > 0
          ? `${call.tool} ${JSON.stringify(call.arguments)}`
          : call.tool,
      )
      .join('\n'),
    forbidden: (path.forbidden_tools ?? []).join(', '),
    maxCalls: path.max_tool_calls === null || path.max_tool_calls === undefined ? '' : String(path.max_tool_calls),
  };
}

type RequiredCall = NonNullable<EvalExpectedPath['required_calls']>[number];

function parseRequired(text: string): RequiredCall[] | 'invalid' {
  const calls: RequiredCall[] = [];
  for (const line of text.split('\n')) {
    const trimmed = line.trim();
    if (trimmed === '') continue;
    const space = trimmed.search(/\s/);
    if (space === -1) {
      calls.push({ tool: trimmed });
      continue;
    }
    const tool = trimmed.slice(0, space);
    try {
      const parsed: unknown = JSON.parse(trimmed.slice(space).trim());
      if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return 'invalid';
      calls.push({ tool, arguments: parsed as Record<string, unknown> });
    } catch {
      return 'invalid';
    }
  }
  return calls;
}

function parseForbidden(text: string): string[] {
  return text
    .split(/[\n,]/)
    .map((name) => name.trim())
    .filter((name) => name !== '');
}

function parseMax(text: string): number | null | 'invalid' {
  const trimmed = text.trim();
  if (trimmed === '') return null;
  const value = Number(trimmed);
  return Number.isInteger(value) && value >= 0 && value <= MAX_CALLS ? value : 'invalid';
}

/** The first thing wrong with the form, as a sentence, or `undefined`. */
export function pathFormError(form: ExpectedPathForm): string | undefined {
  const required = parseRequired(form.required);
  if (required === 'invalid') {
    return t(
      'features.agentEvaluation.path.badRequired',
      'Write each required call on its own line: the tool name, then optionally its arguments as a JSON object.',
    );
  }
  if (parseMax(form.maxCalls) === 'invalid') {
    return t('features.agentEvaluation.path.badMax', 'The most tool calls is a whole number from 0 to {{max}}, or empty.', {
      max: MAX_CALLS,
    });
  }
  const forbidden = new Set(parseForbidden(form.forbidden));
  const both = required.find((call) => forbidden.has(call.tool));
  if (both !== undefined) {
    return t('features.agentEvaluation.path.bothRequiredAndForbidden', '{{tool}} cannot be both required and forbidden.', {
      tool: both.tool,
    });
  }
  return undefined;
}

/** The body to send: the rules, or `null` when the form states none (which clears the case's rules). */
export function formToPath(form: ExpectedPathForm): EvalExpectedPath | null {
  const required = parseRequired(form.required);
  const max = parseMax(form.maxCalls);
  const path: EvalExpectedPath = {
    ...(required !== 'invalid' && required.length > 0 ? { required_calls: required } : {}),
    ...(parseForbidden(form.forbidden).length > 0 ? { forbidden_tools: parseForbidden(form.forbidden) } : {}),
    ...(max !== 'invalid' && max !== null ? { max_tool_calls: max } : {}),
  };
  return Object.keys(path).length === 0 ? null : path;
}

/**
 * What a suite changes for its own runs only (issues 4140 and 4148): the weight
 * and target of a library dimension, and the cases it leaves out. The library
 * row and the dataset's own excluded flag stay as they are.
 *
 * The fields are strings while they are typed, like the rest of the suite form,
 * and are converted once at save. An empty field inherits the library value.
 */
import { parseObjectId } from '@elitea/client-core/ids';
import type { EvalSuite, EvalSuiteWriteRequest } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

/** The server's own bounds (evaluation.MaxOverrideWeight, MaxSuiteOverrides, MaxSuiteExcludedCases). */
const MAX_WEIGHT = 1000;
const MAX_EXCLUDED_CASES = 200;

export interface DimensionOverrideForm {
  weight: string;
  target: string;
  /** Empty when the suite does not override the target. */
  operator: string;
}

/** Keyed by library dimension id. A row with every field empty is no override. */
export type OverridesForm = Readonly<Record<string, DimensionOverrideForm>>;

export const EMPTY_OVERRIDE: DimensionOverrideForm = { weight: '', target: '', operator: '' };

export function overridesToForm(suite: EvalSuite): OverridesForm {
  const form: Record<string, DimensionOverrideForm> = {};
  for (const [id, override] of Object.entries(suite.dimension_overrides ?? {})) {
    form[id] = {
      weight: override.weight === undefined ? '' : String(override.weight),
      target: override.target === undefined || override.target === null ? '' : String(override.target),
      operator: override.target_operator ?? '',
    };
  }
  return form;
}

export function excludedToForm(suite: EvalSuite): string {
  return (suite.excluded_case_ids ?? []).join(', ');
}

function isSet(override: DimensionOverrideForm): boolean {
  return override.weight.trim() !== '' || override.target.trim() !== '' || override.operator !== '';
}

function dimensionError(override: DimensionOverrideForm): string | undefined {
  const weight = override.weight.trim();
  if (weight !== '') {
    const value = Number(weight);
    if (!Number.isFinite(value) || value <= 0 || value > MAX_WEIGHT) {
      return t('features.agentEvaluation.suites.badWeight', 'A weight is above 0 and at most {{max}}, or empty to keep the library weight.', {
        max: MAX_WEIGHT,
      });
    }
  }
  const target = override.target.trim();
  if ((target === '') !== (override.operator === '')) {
    return t('features.agentEvaluation.suites.badTarget', 'Give both a comparison and a target, or neither.');
  }
  if (target !== '' && !Number.isFinite(Number(target))) {
    return t('features.agentEvaluation.suites.badTargetNumber', 'A target is a number.');
  }
  return undefined;
}

/** The case ids typed, or `undefined` when one is not a GUID. */
export function parseExcluded(raw: string): readonly string[] | undefined {
  const parts = raw.split(/[\s,;]+/).filter((part) => part !== '');
  const ids = new Set<string>();
  for (const part of parts) {
    const id = parseObjectId(part);
    if (id === null) return undefined;
    ids.add(id);
  }
  return [...ids];
}

/** The first thing wrong with the overrides, as a sentence, or `undefined`. */
export function overridesError(overrides: OverridesForm, excluded: string): string | undefined {
  for (const override of Object.values(overrides)) {
    const problem = isSet(override) ? dimensionError(override) : undefined;
    if (problem !== undefined) return problem;
  }
  const ids = parseExcluded(excluded);
  if (ids === undefined) {
    return t('features.agentEvaluation.suites.badCases', 'Cases left out are case ids (GUIDs) separated by commas.');
  }
  if (ids.length > MAX_EXCLUDED_CASES) {
    return t('features.agentEvaluation.suites.tooManyCases', 'A suite leaves out at most {{max}} cases.', { max: MAX_EXCLUDED_CASES });
  }
  return undefined;
}

type OverridesBody = Pick<EvalSuiteWriteRequest, 'dimension_overrides' | 'excluded_case_ids'>;

/** The request fields. Only call it when `overridesError` is `undefined`. Always sent, so an emptied editor clears them. */
export function overridesToInput(overrides: OverridesForm, excluded: string): OverridesBody {
  const body: Record<string, { weight?: number; target?: number; target_operator?: string }> = {};
  for (const [id, override] of Object.entries(overrides)) {
    if (!isSet(override)) continue;
    const entry: { weight?: number; target?: number; target_operator?: string } = {};
    if (override.weight.trim() !== '') entry.weight = Number(override.weight);
    if (override.target.trim() !== '') {
      entry.target = Number(override.target);
      entry.target_operator = override.operator;
    }
    body[id] = entry;
  }
  return { dimension_overrides: body as OverridesBody['dimension_overrides'], excluded_case_ids: [...(parseExcluded(excluded) ?? [])] };
}

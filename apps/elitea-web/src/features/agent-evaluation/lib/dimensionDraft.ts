/**
 * A model's dimension draft → the state of the full dimension form.
 *
 * A draft fits ONE agent's instructions, so it starts in the scope of that
 * agent; the person can change the scope in the form. The server has already
 * checked each draft; `validateDimensionForm` checks it again after an edit.
 */
import type { EvalDimensionDraft } from '@/shared/api/generated/model';

import {
  EVAL_RETURN_CONTRACT,
  EVAL_TARGET_OPERATORS,
  EVAL_TIER,
  type EvalDimensionForm,
  type EvalTargetOperator,
} from '../model/types';

export function draftToForm(draft: EvalDimensionDraft): EvalDimensionForm {
  const operator = EVAL_TARGET_OPERATORS.find((known: EvalTargetOperator) => known === draft.default_target_operator);
  const hasTarget = draft.default_target !== null && operator !== undefined;
  return {
    name: draft.name,
    description: draft.description,
    tier: EVAL_TIER.agentAdhoc,
    allowed_engines: [...draft.allowed_engines],
    scale_type: draft.scale_type,
    scale_min: String(draft.scale_min),
    scale_max: String(draft.scale_max),
    polarity: draft.polarity,
    default_weight: String(draft.default_weight),
    default_target: hasTarget ? String(draft.default_target) : '',
    default_target_operator: hasTarget ? operator : '',
    code: '',
    return_contract: EVAL_RETURN_CONTRACT.bool,
  };
}

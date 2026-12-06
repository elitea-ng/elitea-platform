import { BLOCKED_NOTICE_HEADLINES } from '@elitea/client-core/stream';

import type { GuardrailNotice } from '@/api/queries/guardrailNotices';

/**
 * The sentence for one guardrail notice (issue 2012): a pure function of the
 * typed notice. A redaction or a warning names the guardrail and the kind of
 * data found, never the data. A refusal (`blocked`, `unavailable`) is the
 * blocked notice now (ADR-0058 decision 10, `blockedNotice.ts`): it names the
 * kind and the stage only, never the entry, the detector or the labels.
 */

/** A notice that explains why the turn failed, so the generic failure line is redundant. */
export function explainsFailure(notice: GuardrailNotice): boolean {
  return notice.kind === 'blocked' || notice.kind === 'unavailable';
}

export function noticeText(notice: GuardrailNotice): string {
  const name = notice.guardrail;
  // No labels, no "()": the sentence names what was found only when it knows.
  const found = notice.labels.length === 0 ? '' : ` (${notice.labels.join(', ')})`;
  const output = notice.stage === 'output';
  switch (notice.kind) {
    case 'redacted':
      return output
        ? `Parts of the answer were redacted by the guardrail "${name}".`
        : `Parts of your message were redacted by the guardrail "${name}" before they reached the model.`;
    case 'warned':
      return output
        ? `The guardrail "${name}" warns that the answer holds sensitive content${found}. It is shown unchanged.`
        : `The guardrail "${name}" warns that your message holds sensitive content${found}. It was sent unchanged.`;
    default:
      // `blocked` and `unavailable`: the guardrail notice of the stage, as the web shows an old refusal.
      return BLOCKED_NOTICE_HEADLINES[output ? 'blockedNotice.guardrail.output' : 'blockedNotice.guardrail.input'] ?? '';
  }
}

/** The line a failed turn shows when its blocked notice says why: the notice itself carries the detail. */
export const BLOCKED_STOPPED = 'Stopped. The notice below says why.';

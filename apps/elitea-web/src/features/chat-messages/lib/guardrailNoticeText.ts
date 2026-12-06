/**
 * The sentence for one guardrail notice that is not a refusal (issue 2012):
 * a redaction or a warning. A pure function of the typed notice, so web, the
 * desktop shell and the tests read one wording. It names the guardrail and
 * the kind of data found, never the data.
 *
 * A refusal (`blocked`, `unavailable`) is not worded here: it is a blocked
 * notice (ADR-0058 E6.3, `shared/ui/BlockedNotice`), which names the kind,
 * never the entry, the detector or the labels.
 */
import { t } from '@/shared/i18n';
import type { RunGuardrailNotice } from '@/shared/api/generated/model';

export type GuardrailNoticeSeverity = 'warning' | 'info';

export function guardrailNoticeSeverity(kind: string): GuardrailNoticeSeverity {
  return kind === 'warned' ? 'warning' : 'info';
}

function guardrailLabelList(notice: RunGuardrailNotice): string {
  return notice.labels.join(', ');
}

export function guardrailNoticeText(notice: RunGuardrailNotice): string {
  const name = notice.guardrail;
  const output = notice.stage === 'output';
  if (notice.kind === 'redacted') {
    return output
      ? t('chatMessages.guardrail.redactedOutput', 'Parts of the answer were redacted by the guardrail "{{name}}".', { name })
      : t('chatMessages.guardrail.redactedInput', 'Parts of your message were redacted by the guardrail "{{name}}" before they reached the model.', { name });
  }
  const found = guardrailLabelList(notice);
  // No labels, no "()": the sentence names what was found only when it knows.
  const what = found === '' ? '' : ` (${found})`;
  return output
    ? t('chatMessages.guardrail.warnedOutput', 'The guardrail "{{name}}" warns that the answer holds sensitive content{{what}}. It is shown unchanged.', { name, what })
    : t('chatMessages.guardrail.warnedInput', 'The guardrail "{{name}}" warns that your message holds sensitive content{{what}}. It was sent unchanged.', { name, what });
}

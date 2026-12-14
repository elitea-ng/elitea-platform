/**
 * The web words of one blocked notice line (ADR-0058 decision 10, E6.3).
 *
 * `blockedNoticeText` of client-core gives each line a stable key and its
 * English source string; this table translates each key with `t()`, one
 * literal call per key so the i18n gate (`scripts/i18n-backfill.mjs`) sees
 * every one, and fills the `<policy>`, `<retry>` and `<reference>`
 * placeholders. A key this table does not know (a newer client-core) shows
 * its English source. The fallbacks are the client-core sources:
 * `blockedNoticeLine.test.ts` fails when one drifts.
 */
import { blockedNoticeText, fillBlockedNoticeMessage, type BlockedNotice, type BlockedNoticeMessage } from '@elitea/client-core/stream';

import { t } from '@/shared/i18n';

function headline(key: string): string | undefined {
  switch (key) {
    case 'blockedNotice.guardrail': return t('blockedNotice.guardrail', 'This was blocked by a content guardrail.');
    case 'blockedNotice.guardrail.input': return t('blockedNotice.guardrail.input', 'Your message was blocked by a content guardrail.');
    case 'blockedNotice.guardrail.output': return t('blockedNotice.guardrail.output', 'The answer was blocked by a content guardrail.');
    case 'blockedNotice.tool_denied': return t('blockedNotice.tool_denied', 'A tool call was refused by policy.');
    case 'blockedNotice.approval_rejected': return t('blockedNotice.approval_rejected', 'A tool call was not approved.');
    case 'blockedNotice.rate_limited': return t('blockedNotice.rate_limited', 'Too many requests right now.');
    case 'blockedNotice.budget_exceeded': return t('blockedNotice.budget_exceeded', 'The usage budget for this work is used up.');
    case 'blockedNotice.suspended': return t('blockedNotice.suspended', 'This agent is suspended.');
    case 'blockedNotice.cap_reached': return t('blockedNotice.cap_reached', 'The run stopped at its limit.');
    case 'blockedNotice.egress_refused': return t('blockedNotice.egress_refused', 'A connection to an outside address was refused.');
    case 'blockedNotice.access_denied': return t('blockedNotice.access_denied', 'You do not have access to this.');
    default: return undefined;
  }
}

function detail(key: string): string | undefined {
  switch (key) {
    case 'blockedNotice.policy': return t('blockedNotice.policy', 'Control: <policy>');
    case 'blockedNotice.retry': return t('blockedNotice.retry', 'Try again in <retry> seconds.');
    case 'blockedNotice.retryOne': return t('blockedNotice.retryOne', 'Try again in 1 second.');
    case 'blockedNotice.reported': return t('blockedNotice.reported', 'Refusals are reported to your administrators.');
    case 'blockedNotice.reference': return t('blockedNotice.reference', 'Reference for your administrator: <reference>');
    default: return undefined;
  }
}

/** The translated text of one line, its placeholders filled. Plain text: render it as a string, never as markup. */
export function blockedNoticeLine(message: BlockedNoticeMessage): string {
  return fillBlockedNoticeMessage(message, headline(message.key) ?? detail(message.key) ?? message.source);
}

/** The translated headline of a notice, for a place that shows one line of text (no reference, no detail). */
export function blockedNoticeHeadline(notice: BlockedNotice): string {
  const [first] = blockedNoticeText(notice);
  return first === undefined ? '' : blockedNoticeLine(first);
}

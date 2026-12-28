/**
 * The tabs of the merged Settings pages, as pure data and one pure function,
 * so the rules can be checked without a router.
 *
 * Three pages hold two parts each (Webhooks: outgoing and incoming; Action
 * rules: HTTP and database; Analytics: activity and spend). The open part is
 * the `tab` search parameter, so a reload, Back and a shared link all land on
 * it. A part a person may not see is absent from the strip, and a link that
 * names it opens the first part that is visible instead.
 */

export const WEBHOOK_TABS = ['outgoing', 'incoming'] as const;
export const ACTION_RULE_TABS = ['http', 'database'] as const;
export const ANALYTICS_TABS = ['activity', 'spend'] as const;

export type WebhookTab = (typeof WEBHOOK_TABS)[number];
export type ActionRuleTab = (typeof ACTION_RULE_TABS)[number];
export type AnalyticsTab = (typeof ANALYTICS_TABS)[number];

export interface ResolvedTab<T extends string> {
  /** The part to render. */
  readonly active: T;
  /** The strip is drawn only when there is a choice between at least two parts. */
  readonly showStrip: boolean;
}

/**
 * Which part a page opens on.
 *
 * - `requested` is the raw `tab` value; anything that is not one of `all` is
 *   ignored.
 * - `visible` are the parts the person may see, in strip order.
 * - When no part is visible the page is hidden from the menu, and a direct
 *   link answers as that part did before the merge: the requested part (else
 *   the first one) renders, without a strip.
 */
export function resolveTab<T extends string>(
  requested: string,
  visible: readonly T[],
  all: readonly T[],
): ResolvedTab<T> {
  const asked = all.find((tab) => tab === requested);
  if (visible.length === 0) return { active: asked ?? all[0]!, showStrip: false };
  const active = asked !== undefined && visible.includes(asked) ? asked : visible[0]!;
  return { active, showStrip: visible.length > 1 };
}

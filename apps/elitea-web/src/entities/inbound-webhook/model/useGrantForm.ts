import { useMemo, useState } from 'react';

import type { CreateInboundWebhookGrantRequest, InboundWebhookGrantCandidate, InboundWebhookGrantCandidates } from '@/shared/api/generated/model';

export function toolKey(tool: InboundWebhookGrantCandidate): string {
  return `${tool.toolkit_name}/${tool.tool_name}`;
}

const DAY_MS = 86_400_000;
/** What is taken off the longest grant, so a browser clock a little ahead of the server's does not pass the maximum. */
const CLOCK_MARGIN_MS = 10 * 60_000;

/**
 * The end of a choice that lasts `days` from now, as the server reads it. The
 * contract takes a date, not a number of days, and the server measures the
 * maximum from its own clock; the longest choice is therefore shortened by a
 * margin. A clock further off than the margin is refused by the server, in words.
 */
export function grantEnd(days: number, maxDays: number): string {
  const margin = days >= maxDays ? CLOCK_MARGIN_MS : 0;
  return new Date(Date.now() + days * DAY_MS - margin).toISOString();
}

function wholeNumber(text: string, max: number): number | undefined {
  const value = Number(text);
  return Number.isInteger(value) && value >= 1 && value <= max ? value : undefined;
}

/**
 * The spend limit of a day, in dollars. The platform maximum is the most the
 * grant may ask for; 0 means the platform sets no maximum, and then 0 is "no
 * limit" and any amount is allowed. Under a maximum, 0 is not allowed: the
 * owner may lower the limit and never lift it.
 */
function spendNumber(text: string, max: number): number | undefined {
  if (text.trim() === '') return undefined;
  const value = Number(text);
  if (!Number.isFinite(value) || value < 0) return undefined;
  return max > 0 && (value === 0 || value > max) ? undefined : value;
}

function parseField(field: LimitField, text: string, max: number): number | undefined {
  return field === 'spend' ? spendNumber(text, max) : wholeNumber(text, max);
}

const NO_LIMITS = {
  defaults: { days: '', perHour: '', perDay: '', spend: '' },
  maxima: { days: 0, perHour: 0, perDay: 0, spend: 0 },
} as const;

function limitsOf(limits: InboundWebhookGrantCandidates['limits'] | undefined): { defaults: Record<LimitField, string>; maxima: Record<LimitField, number> } {
  if (limits === undefined) return NO_LIMITS;
  return {
    defaults: {
      days: String(limits.default_days),
      perHour: String(limits.max_runs_per_hour),
      perDay: String(limits.max_uses_per_day),
      spend: String(limits.max_spend_per_day),
    },
    maxima: { days: limits.max_days, perHour: limits.max_runs_per_hour, perDay: limits.max_uses_per_day, spend: limits.max_spend_per_day },
  };
}

export type LimitField = 'days' | 'perHour' | 'perDay' | 'spend';

interface Numbers {
  readonly days: number | undefined;
  readonly perHour: number | undefined;
  readonly perDay: number | undefined;
  readonly spend: number | undefined;
}

function buildRequest(
  candidates: InboundWebhookGrantCandidates | undefined,
  chosen: readonly InboundWebhookGrantCandidate[],
  riskConfirmed: boolean,
  anyTargetConfirmed: boolean,
  numbers: Numbers,
): CreateInboundWebhookGrantRequest | undefined {
  const needsAnyTarget = chosen.some((tool) => tool.any_target);
  if (candidates?.can_grant !== true || chosen.length === 0) return undefined;
  if (!riskConfirmed || (needsAnyTarget && !anyTargetConfirmed)) return undefined;
  const { days, perHour, perDay, spend } = numbers;
  if (days === undefined || perHour === undefined || perDay === undefined || spend === undefined) return undefined;
  return {
    tools: chosen.map((tool) => ({ toolkit_name: tool.toolkit_name, tool_name: tool.tool_name, ...(tool.any_target ? {} : { targets: tool.targets }) })),
    expires_at: grantEnd(days, candidates.limits.max_days),
    max_runs_per_hour: perHour,
    max_uses_per_day: perDay,
    max_spend_per_day: spend,
    confirm_private_data_can_leave: riskConfirmed,
    ...(needsAnyTarget ? { confirm_any_target: anyTargetConfirmed } : {}),
  };
}

export interface GrantForm {
  readonly selected: ReadonlySet<string>;
  readonly toggle: (tool: InboundWebhookGrantCandidate) => void;
  /** The text of a number field: what the person typed, or the server's default until they type. */
  readonly text: (field: LimitField) => string;
  readonly setText: (field: LimitField, value: string) => void;
  readonly valid: (field: LimitField) => boolean;
  readonly riskConfirmed: boolean;
  readonly setRiskConfirmed: (value: boolean) => void;
  readonly anyTargetConfirmed: boolean;
  readonly setAnyTargetConfirmed: (value: boolean) => void;
  readonly needsAnyTarget: boolean;
  /** The request, or undefined while a field is missing, a box is not ticked or no tool is chosen. */
  readonly request: () => CreateInboundWebhookGrantRequest | undefined;
}

/**
 * The state of the grant dialog. Nothing is chosen for the person: no tool
 * is ticked and neither confirmation is pre-ticked; the limits start at what
 * the server says is the default, which is also the most it allows for the
 * runs and the spend. The server judges every tool again when the request arrives.
 */
export function useGrantForm(candidates: InboundWebhookGrantCandidates | undefined): GrantForm {
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [typed, setTyped] = useState<Partial<Record<LimitField, string>>>({});
  const [riskConfirmed, setRiskConfirmed] = useState(false);
  const [anyTargetConfirmed, setAnyTargetConfirmed] = useState(false);
  const { defaults, maxima } = limitsOf(candidates?.limits);
  const text = (field: LimitField): string => typed[field] ?? defaults[field];
  const chosen = useMemo(() => (candidates?.tools ?? []).filter((tool) => selected.has(toolKey(tool))), [candidates, selected]);
  const needsAnyTarget = chosen.some((tool) => tool.any_target);

  return {
    selected,
    toggle: (tool) => {
      const next = new Set(selected);
      if (!next.delete(toolKey(tool))) next.add(toolKey(tool));
      setSelected(next);
    },
    text,
    setText: (field, value) => setTyped({ ...typed, [field]: value }),
    valid: (field) => parseField(field, text(field), maxima[field]) !== undefined,
    riskConfirmed,
    setRiskConfirmed,
    anyTargetConfirmed,
    setAnyTargetConfirmed,
    needsAnyTarget,
    request: () =>
      buildRequest(candidates, chosen, riskConfirmed, anyTargetConfirmed, {
        days: wholeNumber(text('days'), maxima.days),
        perHour: wholeNumber(text('perHour'), maxima.perHour),
        perDay: wholeNumber(text('perDay'), maxima.perDay),
        spend: spendNumber(text('spend'), maxima.spend),
      }),
  };
}

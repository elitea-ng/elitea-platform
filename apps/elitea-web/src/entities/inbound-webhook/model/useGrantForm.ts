import { useMemo, useState } from 'react';

import type { CreateInboundWebhookGrantRequest, InboundWebhookGrantCandidate, InboundWebhookGrantCandidates } from '@/shared/api/generated/model';

export function toolKey(tool: InboundWebhookGrantCandidate): string {
  return `${tool.toolkit_name}/${tool.tool_name}`;
}

const DAY_MS = 86_400_000;

function wholeNumber(text: string, max: number): number | undefined {
  const value = Number(text);
  return Number.isInteger(value) && value >= 1 && value <= max ? value : undefined;
}

const NO_LIMITS = {
  defaults: { days: '', perHour: '', perDay: '' },
  maxima: { days: 0, perHour: 0, perDay: 0 },
} as const;

function limitsOf(limits: InboundWebhookGrantCandidates['limits'] | undefined): { defaults: Record<LimitField, string>; maxima: Record<LimitField, number> } {
  if (limits === undefined) return NO_LIMITS;
  return {
    defaults: { days: String(limits.default_days), perHour: String(limits.max_runs_per_hour), perDay: String(limits.max_uses_per_day) },
    maxima: { days: limits.max_days, perHour: limits.max_runs_per_hour, perDay: limits.max_uses_per_day },
  };
}

type LimitField = 'days' | 'perHour' | 'perDay';

interface Numbers {
  readonly days: number | undefined;
  readonly perHour: number | undefined;
  readonly perDay: number | undefined;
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
  const { days, perHour, perDay } = numbers;
  if (days === undefined || perHour === undefined || perDay === undefined) return undefined;
  return {
    tools: chosen.map((tool) => ({ toolkit_name: tool.toolkit_name, tool_name: tool.tool_name, ...(tool.any_target ? {} : { targets: tool.targets }) })),
    expires_at: new Date(Date.now() + days * DAY_MS).toISOString(),
    max_runs_per_hour: perHour,
    max_uses_per_day: perDay,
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
 * runs. The server judges every tool again when the request arrives.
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
    valid: (field) => wholeNumber(text(field), maxima[field]) !== undefined,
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
      }),
  };
}

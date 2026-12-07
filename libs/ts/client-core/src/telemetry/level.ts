/**
 * The effective client telemetry level (ADR-0058 §12, E9.2), decided here so
 * the three clients agree. Inputs: the workspace policy of the client's kind
 * (client contract 1.79 `ClientTelemetry`: the token response for a native
 * app, the platform settings for the web application), the person's choice
 * in Settings, and the level device management set (mobile MDM, desktop
 * profile).
 *
 * The order:
 * 1. `forbidden`: off, the control hidden (reason `forbidden`). Nothing,
 *    a managed level included, turns it on.
 * 2. `required`: the policy level, the control hidden (reason `required`).
 * 3. A managed level: that level, the control hidden (reason `managed`).
 * 4. The person's choice, at most the policy level.
 * 5. No choice yet: `default_on` gives the policy level, `default_off` off.
 *
 * An unknown policy, or none (a server before 1.79, which cannot receive a
 * report), reads as `forbidden`; an unknown level as `errors`. The
 * `errors_and_performance` level is accepted; no performance payload is
 * defined yet, so a reporter sends errors only.
 */

export const TELEMETRY_POLICIES = ['forbidden', 'default_off', 'default_on', 'required'] as const;
export type TelemetryPolicy = (typeof TELEMETRY_POLICIES)[number];

export const TELEMETRY_LEVELS = ['errors', 'errors_and_performance'] as const;
export type TelemetryLevel = (typeof TELEMETRY_LEVELS)[number];

/** A level a client runs at: off or one of the policy levels. */
export type EffectiveTelemetryLevel = 'off' | TelemetryLevel;
const EFFECTIVE_LEVELS: readonly EffectiveTelemetryLevel[] = ['off', ...TELEMETRY_LEVELS];

/** The contract's `ClientTelemetry`, read leniently. */
export interface TelemetryPolicySetting {
  readonly policy?: unknown;
  readonly level?: unknown;
}

export interface TelemetryLevelInput {
  /** The policy of this client's kind, or null/undefined when the server sent none. */
  readonly policy: TelemetryPolicySetting | null | undefined;
  /** The person's choice in Settings, or null/undefined when they have not chosen. */
  readonly userChoice?: EffectiveTelemetryLevel | null | undefined;
  /** The level device management set, or null/undefined when the device is not managed. */
  readonly managedLevel?: unknown;
}

export type TelemetryHiddenReason = 'required' | 'forbidden' | 'managed';

export type ResolvedTelemetryLevel =
  | { readonly level: EffectiveTelemetryLevel; readonly control: 'visible' }
  | { readonly level: EffectiveTelemetryLevel; readonly control: 'hidden'; readonly reason: TelemetryHiddenReason };

function oneOf<T extends string>(values: readonly T[], value: unknown): T | undefined {
  return typeof value === 'string' && (values as readonly string[]).includes(value) ? (value as T) : undefined;
}

function rank(level: EffectiveTelemetryLevel): number {
  return EFFECTIVE_LEVELS.indexOf(level);
}

/** The effective level and whether the Settings control is shown. */
export function resolveTelemetryLevel(input: TelemetryLevelInput): ResolvedTelemetryLevel {
  const policy = oneOf(TELEMETRY_POLICIES, input.policy?.policy) ?? 'forbidden';
  const level = oneOf(TELEMETRY_LEVELS, input.policy?.level) ?? 'errors';
  if (policy === 'forbidden') return { level: 'off', control: 'hidden', reason: 'forbidden' };
  if (policy === 'required') return { level, control: 'hidden', reason: 'required' };
  const managed = oneOf(EFFECTIVE_LEVELS, input.managedLevel);
  if (managed !== undefined) return { level: managed, control: 'hidden', reason: 'managed' };
  const choice = oneOf(EFFECTIVE_LEVELS, input.userChoice);
  if (choice !== undefined) return { level: rank(choice) > rank(level) ? level : choice, control: 'visible' };
  return { level: policy === 'default_on' ? level : 'off', control: 'visible' };
}

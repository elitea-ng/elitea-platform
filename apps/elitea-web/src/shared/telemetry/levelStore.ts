/**
 * The person's own choice of the client telemetry level in the web
 * application (ADR-0058 §12, E9.6): one stored value, `off`, `errors` or
 * `errors_and_performance`, written by Settings › Privacy.
 *
 * It is kept apart from the policy: the effective level is resolved at read
 * time (`resolveTelemetryLevel`: the policy, then this choice, capped at the
 * policy's level), so a later change of the policy never rewrites it. When
 * the policy allows again what it once capped, the choice applies again as
 * it was made. The desktop build keeps its choice in the host instead
 * (`telemetry_set_level`).
 */
import type { EffectiveTelemetryLevel } from '@elitea/client-core/telemetry';

import { createStorage } from '@/shared/lib/storage';

const TELEMETRY_CHOICE_KEY = 'telemetry.level';

function isLevel(value: unknown): value is EffectiveTelemetryLevel {
  return value === 'off' || value === 'errors' || value === 'errors_and_performance';
}

/** The saved choice, or `null` when the person has not chosen (or storage is unavailable). */
export function readTelemetryChoice(): EffectiveTelemetryLevel | null {
  try {
    const raw = createStorage('local').get(TELEMETRY_CHOICE_KEY);
    return isLevel(raw) ? raw : null;
  } catch {
    return null;
  }
}

/** Save the person's choice. Never throws: a browser without storage keeps the choice for this page load only. */
export function writeTelemetryChoice(level: EffectiveTelemetryLevel): void {
  try {
    createStorage('local').set(TELEMETRY_CHOICE_KEY, level);
  } catch {
    // Storage refused (private mode, quota): the level still applies to this page load.
  }
}

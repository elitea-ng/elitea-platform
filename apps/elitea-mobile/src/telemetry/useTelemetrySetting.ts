import { resolveTelemetryLevel, type EffectiveTelemetryLevel, type ResolvedTelemetryLevel } from '@elitea/client-core/telemetry';
import { useCallback, useEffect, useState } from 'react';

import { useManagedConfig } from '@/security/managedConfig';
import { usePolicy } from '@/security/policy';
import { useSession } from '@/state/session';
import { setStoredTelemetryLevel, storedTelemetryLevel, subscribeTelemetryLevel } from '@/telemetry/levelStore';

export interface TelemetrySetting {
  /** The effective level and whether the control is shown (`resolveTelemetryLevel`). */
  resolved: ResolvedTelemetryLevel;
  /** The highest level the policy allows the person to choose. */
  maxLevel: EffectiveTelemetryLevel;
  /** Writes the person's choice; false when it could not be saved. */
  choose: (level: EffectiveTelemetryLevel) => Promise<boolean>;
}

/**
 * The error-reports setting of the active workspace (ADR-0058 E9.7): the workspace policy (the
 * token response's `client_policy.client_telemetry`), the managed (MDM) `telemetry_level` and the
 * person's stored choice, resolved by the shared rule. The managed level is read live and never
 * stored, so it goes when the MDM removes it.
 */
export function useTelemetrySetting(): TelemetrySetting {
  const { policy } = usePolicy();
  const managed = useManagedConfig();
  const workspaceId = useSession((s) => s.workspaceId);
  const [choice, setChoice] = useState<{ workspace: string | null; level: EffectiveTelemetryLevel | null }>({ workspace: null, level: null });

  // Every instance (the Settings row, the first-run notice) re-reads the choice when it changes.
  useEffect(() => {
    let live = true;
    const read = () =>
      void storedTelemetryLevel().then((level) => {
        if (live) setChoice({ workspace: workspaceId, level });
      });
    read();
    const unsubscribe = subscribeTelemetryLevel(read);
    return () => {
      live = false;
      unsubscribe();
    };
  }, [workspaceId]);

  const userChoice = choice.workspace === workspaceId ? choice.level : null;
  const resolved = resolveTelemetryLevel({ policy: policy.client_telemetry, userChoice, managedLevel: managed.telemetryLevel });
  const maxLevel = resolveTelemetryLevel({ policy: policy.client_telemetry, userChoice: 'errors_and_performance' }).level;

  const choose = useCallback(async (level: EffectiveTelemetryLevel): Promise<boolean> => {
    try {
      await setStoredTelemetryLevel(level);
      return true;
    } catch {
      return false;
    }
  }, []);

  return { resolved, maxLevel, choose };
}

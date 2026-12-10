/**
 * The state behind Settings › Privacy and the first-run notice (ADR-0058 §12,
 * E9.6): the effective client telemetry level, whether the person may change
 * it (and why not), the highest level the policy allows, and the write.
 *
 * - Web: the web policy (`client_telemetry` of the platform settings) with
 *   the person's stored choice (`readTelemetryChoice`), resolved by the
 *   shared `resolveTelemetryLevel`; a change writes the choice only.
 * - Desktop build: the host answers (`telemetry_level`: `{level, locked,
 *   ceiling}`) and a change is `telemetry_set_level`, which refuses while
 *   the level is locked.
 *
 * Either way the reporter takes the new level at once
 * (`applyClientTelemetryLevel`), so turning reports off stops the next one.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useState } from 'react';

import {
  TELEMETRY_LEVELS,
  resolveTelemetryLevel,
  type EffectiveTelemetryLevel,
  type TelemetryHiddenReason,
  type TelemetryPolicySetting,
} from '@elitea/client-core/telemetry';

import { useGetPlatformSettings } from '@/shared/api/generated/admin/admin';
import type { HostInvoke } from '@/shared/desktop/hostBridge';
import { applyClientTelemetryLevel, readTelemetryChoice, telemetryHost, writeTelemetryChoice } from '@/shared/telemetry';

export interface PrivacyState {
  readonly level: EffectiveTelemetryLevel;
  /** Why the control is hidden; `undefined` when the person may choose. */
  readonly hidden: TelemetryHiddenReason | undefined;
  /** The levels the control offers: `off` and every level up to the policy's. */
  readonly choices: readonly EffectiveTelemetryLevel[];
}

interface PrivacySettings {
  /** `undefined` until the policy (or the host) has answered. */
  readonly state: PrivacyState | undefined;
  readonly failed: boolean;
  readonly saving: boolean;
  readonly setLevel: (level: EffectiveTelemetryLevel) => void;
}

const LEVEL_ORDER: readonly EffectiveTelemetryLevel[] = ['off', ...TELEMETRY_LEVELS];

/** `off` and every level up to `ceiling`. */
function choicesUpTo(ceiling: EffectiveTelemetryLevel): readonly EffectiveTelemetryLevel[] {
  return LEVEL_ORDER.slice(0, LEVEL_ORDER.indexOf(ceiling) + 1);
}

function asLevel(value: unknown): EffectiveTelemetryLevel {
  return value === 'errors' || value === 'errors_and_performance' ? value : 'off';
}

function asReason(value: unknown): TelemetryHiddenReason | undefined {
  return value === 'required' || value === 'forbidden' || value === 'managed' ? value : undefined;
}

/** The web state from the policy and the stored choice. */
function webPrivacyState(policy: TelemetryPolicySetting | null | undefined, choice: EffectiveTelemetryLevel | null): PrivacyState {
  const resolved = resolveTelemetryLevel({ policy, userChoice: choice });
  const hidden = resolved.control === 'hidden' ? resolved.reason : undefined;
  // The ceiling is the policy's level: the level `default_on` with no choice resolves to.
  const ceiling = hidden === 'forbidden' ? 'off' : resolveTelemetryLevel({ policy: { policy: 'default_on', level: policy?.level } }).level;
  return { level: resolved.level, hidden, choices: choicesUpTo(ceiling) };
}

/** The host's `telemetry_level` answer. */
interface HostLevel {
  readonly level?: unknown;
  readonly locked?: unknown;
  readonly ceiling?: unknown;
}

/** The host's `{level, locked, ceiling}`, read leniently. */
function hostPrivacyState(answer: HostLevel | null | undefined): PrivacyState {
  const hidden = asReason(answer?.locked);
  const ceiling = hidden === 'forbidden' ? 'off' : asLevel(answer?.ceiling ?? 'errors');
  return { level: asLevel(answer?.level), hidden, choices: choicesUpTo(ceiling) };
}

const HOST_LEVEL_KEY = ['client-telemetry', 'host-level'] as const;

function useWebPrivacy(enabled: boolean): PrivacySettings {
  const query = useGetPlatformSettings({ query: { enabled } });
  const [choice, setChoice] = useState(readTelemetryChoice);
  const settings = query.data?.data as { client_telemetry?: TelemetryPolicySetting } | undefined;
  const state = settings === undefined ? undefined : webPrivacyState(settings.client_telemetry, choice);
  const setLevel = (level: EffectiveTelemetryLevel): void => {
    writeTelemetryChoice(level);
    setChoice(level);
    applyClientTelemetryLevel(webPrivacyState(settings?.client_telemetry, level).level);
  };
  return { state, failed: query.isError, saving: false, setLevel };
}

function useHostPrivacy(host: HostInvoke | undefined): PrivacySettings {
  const queryClient = useQueryClient();
  const query = useQuery({
    queryKey: HOST_LEVEL_KEY,
    queryFn: async (): Promise<HostLevel | null> => (host === undefined ? null : host<HostLevel | null>('telemetry_level')),
    enabled: host !== undefined,
  });
  const write = useMutation({
    mutationFn: async (level: EffectiveTelemetryLevel): Promise<HostLevel | null> =>
      host === undefined ? null : host<HostLevel>('telemetry_set_level', { level }),
    onSuccess: (answer) => {
      queryClient.setQueryData(HOST_LEVEL_KEY, answer);
      applyClientTelemetryLevel(hostPrivacyState(answer).level);
    },
  });
  return {
    state: query.data === undefined ? undefined : hostPrivacyState(query.data),
    failed: query.isError || write.isError,
    saving: write.isPending,
    setLevel: (level) => write.mutate(level),
  };
}

/** The privacy state of this build: the host's in the desktop build, the web policy's otherwise. */
export function usePrivacySettings(): PrivacySettings {
  const host = telemetryHost();
  const web = useWebPrivacy(host === undefined);
  const desktop = useHostPrivacy(host);
  return host === undefined ? web : desktop;
}

import { router } from 'expo-router';
import { useEffect, useRef } from 'react';
import { Alert } from 'react-native';

import { displayHost } from '@/features/connect/connectFlow';
import { useLockCovers } from '@/security/lock/useLockController';
import { usePolicy } from '@/security/policy';
import { useSession } from '@/state/session';
import { TELEMETRY_COPY, telemetryStatement } from '@/telemetry/consentCopy';
import { acknowledgeTelemetryNotice, telemetryNoticeAcknowledged } from '@/telemetry/levelStore';
import { useTelemetrySetting } from '@/telemetry/useTelemetrySetting';

/** The notice's body: the current state, then the statement of the Settings control. */
export function telemetryNoticeBody(level: 'off' | 'on', managed: boolean, host: string | null): string {
  const state = managed ? TELEMETRY_COPY.notice.managed : level === 'off' ? TELEMETRY_COPY.notice.off : TELEMETRY_COPY.notice.on;
  return `${state}\n\n${telemetryStatement(host)}`;
}

/**
 * The first-run notice about error reports (ADR-0058 E9.7), once per workspace after the first
 * connect: the reporter sends nothing until it is acknowledged (`appTelemetryContext`). Not shown
 * when the workspace forbids reports (nothing is ever sent then). Both buttons acknowledge it;
 * "Open Settings" also opens the Settings tab, where the control is.
 */
export function useTelemetryNotice(): void {
  const signedIn = useSession((s) => s.credential?.kind === 'oauth' && s.serverOrigin !== null && !s.ending);
  const host = useSession((s) => (s.serverOrigin ? displayHost(s.serverOrigin) : null));
  const workspaceId = useSession((s) => s.workspaceId);
  const { source } = usePolicy();
  const { resolved } = useTelemetrySetting();
  // Never over the app lock: the notice waits until the lock is gone.
  const covered = useLockCovers();
  const shownFor = useRef<string | null>(null);
  const forbidden = resolved.control === 'hidden' && resolved.reason === 'forbidden';
  const managed = resolved.control === 'hidden' && resolved.reason === 'managed';
  const level = resolved.level === 'off' ? 'off' : 'on';

  useEffect(() => {
    if (covered || !signedIn || source !== 'server' || forbidden || workspaceId === null || shownFor.current === workspaceId) return;
    let live = true;
    void telemetryNoticeAcknowledged().then((acknowledged) => {
      if (!live || acknowledged || shownFor.current === workspaceId) return;
      shownFor.current = workspaceId;
      Alert.alert(
        TELEMETRY_COPY.notice.title,
        telemetryNoticeBody(level, managed, host),
        [
          { text: TELEMETRY_COPY.notice.openSettings, onPress: () => void acknowledgeTelemetryNotice().then(() => router.push('/settings')) },
          { text: TELEMETRY_COPY.notice.ok, style: 'cancel', onPress: () => void acknowledgeTelemetryNotice() },
        ],
        { cancelable: false },
      );
    });
    return () => {
      live = false;
    };
  }, [covered, signedIn, source, forbidden, managed, level, host, workspaceId]);
}

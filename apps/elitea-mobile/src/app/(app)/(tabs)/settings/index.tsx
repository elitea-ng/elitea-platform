import { router } from 'expo-router';
import * as WebBrowser from 'expo-web-browser';
import { useState } from 'react';
import { Alert, ScrollView, StyleSheet } from 'react-native';

import { getClientVersion } from '@/api/clientVersion';
import { speaksContract } from '@/api/discovery';
import { identity } from '@/config/identity';
import { openSupportContact, useSupportContact } from '@/security/supportContact';
import { useDesign } from '@/design/DesignProvider';
import { displayHost } from '@/features/connect/connectFlow';
import { useProjectLabel } from '@/features/projects/ProjectChip';
import { useActiveWorkspace } from '@/features/workspaces/activeWorkspace';
import { SettingsList } from '@/features/settings/SettingsList';
import { TelemetryRow } from '@/features/settings/TelemetryRow';
import { useWorkforceAvailable } from '@/features/workforce/useWorkforceAvailable';
import { UsageCard } from '@/features/usage/UsageCard';
import { usePolicy } from '@/security/policy';
import { useSelfProfile } from '@/state/selfIdentity';
import { useSession } from '@/state/session';
import { useWorkspace } from '@/state/workspace';
import { useWorkspaceInfo } from '@/state/workspaceInfo';
import { useWorkspaceList } from '@/state/workspaceList';
import { setSchemePreference, useSchemePreference } from '@/state/appearance';
import { useBrandTheme } from '@/theme/brandStore';
import { TELEMETRY_COPY } from '@/telemetry/consentCopy';
import { SendReportControl } from '@/telemetry/SendReportControl';
import { useTelemetrySetting } from '@/telemetry/useTelemetrySetting';

export default function SettingsScreen() {
  const { colors, space } = useDesign();
  const scheme = useSchemePreference();
  const { serverOrigin, clear } = useWorkspace();
  const credentialKind = useSession((s) => s.credential?.kind ?? null);
  const projectId = useSession((s) => s.projectId);
  const projectName = useProjectLabel();
  const { policy, source, managed } = usePolicy();
  const brand = useBrandTheme();
  const workspaceCount = useWorkspaceList().length;
  const profile = useSelfProfile();
  const activeWorkspace = useActiveWorkspace();
  const host = serverOrigin ? displayHost(serverOrigin) : null;
  const supportContact = useSupportContact();
  // Client contract 1.3: memory and usage.
  const discovery = useWorkspaceInfo()?.discovery;
  const contract13 = speaksContract(discovery, 1, 3);
  // Client contract 1.56: the workforce proposals of the project.
  const workforceAvailable = useWorkforceAvailable();
  // ADR-0058 E9.7: error reports go only with a native sign-in, under the token response's policy.
  const telemetry = useTelemetrySetting();
  const [telemetryError, setTelemetryError] = useState<string | null>(null);

  const onLogOut = () => {
    Alert.alert(
      'Log out & wipe',
      `This signs you out of ${host ?? 'this workspace'} and deletes all data stored on this device for it.${
        workspaceCount > 1 ? ' Your other workspaces stay connected.' : ''
      }`,
      [
        { text: 'Cancel', style: 'cancel' },
        {
          text: 'Log out & wipe',
          style: 'destructive',
          // endSession for THIS workspace: abort in-flight work, server revoke,
          // its encrypted store and secure items; other workspaces are untouched.
          onPress: () => {
            void clear();
          },
        },
      ],
    );
  };

  // The switcher: nothing is wiped, every workspace keeps its data.
  const onSwitchWorkspace = () => {
    router.push('/workspaces');
  };

  const lockText = policy.require_device_lock
    ? policy.idle_lock_seconds === 0
      ? 'When the app starts'
      : `When the app starts and after ${formatIdle(policy.idle_lock_seconds)} in the background`
    : 'Not required';

  return (
    <ScrollView
      contentInsetAdjustmentBehavior="automatic"
      style={{ backgroundColor: colors.background }}
      contentContainerStyle={[styles.content, { paddingHorizontal: space.screenGutterCompact }]}>
      <SettingsList
        userName={profile?.name ?? null}
        serverOrigin={serverOrigin}
        workspaceName={activeWorkspace?.name ?? null}
        logoMark={serverOrigin !== null && brand?.origin === serverOrigin ? brand.logoMark : null}
        projectId={projectId}
        projectName={projectName}
        onProject={() => router.push('/projects')}
        workspaceCount={workspaceCount}
        developerSignIn={credentialKind === 'pat'}
        scheme={scheme}
        onSchemeChange={(next) => void setSchemePreference(next)}
        lockText={lockText}
        screenshotsAllowed={policy.allow_screenshots}
        securityFooter={`${POLICY_SOURCE_TEXT[source]}${managed ? ' ' + MANAGED_TEXT : ''}`}
        telemetry={
          credentialKind === 'oauth' && source === 'server' ? (
            <>
              <TelemetryRow
                resolved={telemetry.resolved}
                maxLevel={telemetry.maxLevel}
                host={host}
                error={telemetryError}
                onChoose={(level) => void telemetry.choose(level).then((saved) => setTelemetryError(saved ? null : TELEMETRY_COPY.failed))}
              />
              {/* ADR-0058 E9.14: the latest error of the last session, sendable after a preview. */}
              <SendReportControl layout="settings" />
            </>
          ) : null
        }
        usage={contract13 && projectId !== null ? <UsageCard projectId={projectId} /> : null}
        onMemory={contract13 && projectId !== null ? () => router.push('/memory') : null}
        onWorkforce={workforceAvailable && projectId !== null ? () => router.push('/workforce-proposals') : null}
        // #3994 L9: the wiki toolkits are listed by type (client contract 1.65).
        onWikis={speaksContract(discovery, 1, 65) && projectId !== null ? () => router.push('/wikis') : null}
        // A developer token is no device session: only a native sign-in lists devices.
        onDevices={credentialKind !== null && credentialKind !== 'pat' ? () => router.push('/devices') : null}
        onAbout={() => router.push('/about')}
        appVersion={getClientVersion()}
        onSwitchWorkspace={onSwitchWorkspace}
        onPrivacy={() => void WebBrowser.openBrowserAsync(identity.privacyUrl)}
        onSupport={() => void WebBrowser.openBrowserAsync(identity.supportUrl)}
        supportContact={supportContact}
        onSupportContact={supportContact ? () => openSupportContact(supportContact) : null}
        onLogOut={onLogOut}
      />
    </ScrollView>
  );
}

const MANAGED_TEXT = "Your organization's device management makes the lock stricter on this device.";

const POLICY_SOURCE_TEXT = {
  default: 'Security settings: strict defaults (the workspace has not sent a policy)',
  discovery: "Security settings: the workspace's public policy, strict otherwise",
  server: 'Security settings: set by the workspace',
} as const;

function formatIdle(seconds: number): string {
  if (seconds % 60 === 0) {
    const minutes = seconds / 60;
    return minutes === 1 ? '1 minute' : `${minutes} minutes`;
  }
  return seconds === 1 ? '1 second' : `${seconds} seconds`;
}

const styles = StyleSheet.create({
  content: { paddingVertical: 16, gap: 28 },
});

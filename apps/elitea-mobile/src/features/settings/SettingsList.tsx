import type { ReactNode } from 'react';
import { StyleSheet, View, type AccessibilityActionEvent } from 'react-native';

import { useDesign } from '@/design/DesignProvider';
import type { SchemePreference } from '@/design/resolve';
import { COPY_ADDRESS_ACTION, copyWorkspaceAddress, workspaceAddressTitle } from '@/features/workspaces/workspaceAddress';
import { WorkspaceMark } from '@/features/workspaces/WorkspaceMark';
import type { BrandImage } from '@/theme/brandPack';
import { Avatar, Icon, ListRow, ListSection, SegmentedControl, Text } from '@/ui';
import { SupportContactRow } from '@/features/settings/SupportContactRow';
import type { SupportContact } from '@elitea/client-core/support';
import { identity } from '@/config/identity';
import type { ObjectId } from '@/api/ids';

export interface SettingsListProps {
  /** The signed-in person's display name ("who am I"), when the workspace has one: the account row. */
  userName?: string | null;
  serverOrigin: string | null;
  /** The workspace's own name (its brand pack), shown above the host; never instead of it. */
  workspaceName?: string | null;
  /** The workspace's brand mark, when its brand is loaded. */
  logoMark: BrandImage | null;
  projectId: ObjectId | null;
  /**
   * The selected project as the switcher names it ("My project", or the project's name), never
   * its internal id.
   */
  projectName?: string | null;
  /** Opens the project switcher; no Project row without it. */
  onProject?: (() => void) | null;
  workspaceCount: number;
  /** Signed in with a personal access token (development): the warning banner. */
  developerSignIn: boolean;
  scheme: SchemePreference;
  onSchemeChange: (next: SchemePreference) => void;
  lockText: string;
  screenshotsAllowed: boolean;
  securityFooter: string;
  /** Settings › Error reports (ADR-0058 E9.7, `TelemetryRow`), or nothing (no native sign-in). */
  telemetry?: ReactNode;
  /** The usage card (client contract 1.3 with a project), or nothing. */
  usage?: ReactNode;
  /** Opens Memory (client contract 1.3 with a project); no row without it. */
  onMemory?: (() => void) | null;
  /** Opens Workforce proposals (client contract 1.56 with a project); no row without it. */
  onWorkforce?: (() => void) | null;
  /** Opens the project's wikis (DeepWiki, read only; client contract 1.65 with a project); no row without it. */
  onWikis?: (() => void) | null;
  /** Opens Signed-in devices (a native sign-in, not a developer token); no row without it. */
  onDevices?: (() => void) | null;
  /** Opens About Elitea AI (the Elitea mark, the version, the links). */
  onAbout?: (() => void) | null;
  /** The app's version, shown on the About row ("0.1.0"). */
  appVersion?: string | null;
  onSwitchWorkspace: () => void;
  onPrivacy: () => void;
  onSupport: () => void;
  /** The IT support line (managed, else the workspace's); no row without it. */
  supportContact?: SupportContact | null;
  onSupportContact?: (() => void) | null;
  /** Development builds: the design gallery row. */
  onDesignGallery?: (() => void) | null;
  onLogOut: () => void;
}

/**
 * The Settings list, fed by the Settings screen (live state) and by its `__DEV__` preview
 * (`/design-settings`, sample values), so the review screenshots show the screen the user
 * gets (D2). Rendered inside the screen's root scroll view.
 */
export function SettingsList({
  userName,
  serverOrigin,
  workspaceName,
  logoMark,
  projectId,
  projectName,
  onProject,
  workspaceCount,
  developerSignIn,
  scheme,
  onSchemeChange,
  lockText,
  screenshotsAllowed,
  securityFooter,
  telemetry,
  usage,
  onMemory,
  onWorkforce,
  onWikis,
  onDevices,
  onAbout,
  appVersion,
  onSwitchWorkspace,
  onPrivacy,
  onSupport,
  supportContact = null,
  onSupportContact = null,
  onDesignGallery,
  onLogOut,
}: SettingsListProps) {
  const { colors } = useDesign();
  return (
    <>
      {developerSignIn ? (
        <View accessibilityRole="alert" style={[styles.banner, { backgroundColor: colors.dangerSoft }]}>
          <View style={styles.bannerTitle}>
            <Icon name="warning" size={18} tone="danger" />
            <Text variant="headline" tone="danger">
              Developer sign-in
            </Text>
          </View>
          <Text variant="footnote" tone="secondary">
            You are signed in with a personal access token. Use this only for development and testing.
          </Text>
        </View>
      ) : null}

      {userName ? (
        <ListSection>
          <ListRow
            title={userName}
            subtitle={serverOrigin ? `Signed in to ${workspaceAddressTitle(serverOrigin)}` : null}
            leading={<Avatar name={userName} size={44} decorative />}
            accessibilityLabel={`Signed in as ${userName}${serverOrigin ? ` to ${workspaceAddressTitle(serverOrigin)}` : ''}`}
          />
        </ListSection>
      ) : null}

      <ListSection title="Workspace">
        <ListRow
          title={workspaceName ?? (serverOrigin ? workspaceAddressTitle(serverOrigin) : 'Not connected')}
          // The host is never dropped for the name (§3.5): with a name it is the line under it.
          subtitle={workspaceName && serverOrigin ? workspaceAddressTitle(serverOrigin) : null}
          leading={serverOrigin ? <WorkspaceMark origin={serverOrigin} image={logoMark} size={28} /> : undefined}
          accessibilityLabel={`Workspace ${[workspaceName, serverOrigin].filter(Boolean).join(', ') || 'not connected'}`}
          {...(serverOrigin
            ? {
                // The full address (with its scheme) can be copied for support: long press, or
                // the "Copy address" action for VoiceOver/TalkBack.
                onLongPress: () => void copyWorkspaceAddress(serverOrigin),
                accessibilityHint: 'Long press to copy the address',
                accessibilityActions: [COPY_ADDRESS_ACTION],
                onAccessibilityAction: (event: AccessibilityActionEvent) => {
                  if (event.nativeEvent.actionName === COPY_ADDRESS_ACTION.name) void copyWorkspaceAddress(serverOrigin);
                },
              }
            : null)}
        />
        {onProject && projectId !== null ? (
          <ListRow icon="project" title="Project" value={projectName ?? 'Loading…'} accessibilityHint="Switch project" onPress={onProject} />
        ) : null}
        <ListRow
          icon="switchWorkspace"
          title={workspaceCount > 1 ? `Switch workspace (${workspaceCount})` : 'Add or switch workspace'}
          onPress={onSwitchWorkspace}
        />
      </ListSection>

      <ListSection title="Appearance" footer="Your workspace may change the accent colour, never the light or dark choice.">
        <View style={styles.segmentRow}>
          <SegmentedControl
            accessibilityLabel="Appearance"
            value={scheme}
            onChange={onSchemeChange}
            segments={[
              { value: 'system', label: 'System' },
              { value: 'light', label: 'Light' },
              { value: 'dark', label: 'Dark' },
            ]}
          />
        </View>
      </ListSection>

      <ListSection title="Security" footer={securityFooter}>
        <ListRow icon="lock" title="Device lock" subtitle={lockText} />
        <ListRow icon="image" title="Screenshots" subtitle={screenshotsAllowed ? 'Allowed' : 'Blocked where the device allows it'} />
        {onDevices ? (
          <ListRow icon="devices" title="Signed-in devices" accessibilityHint="See and sign out the devices that use your account" onPress={onDevices} />
        ) : null}
      </ListSection>

      {telemetry ?? null}

      {usage ?? null}

      {onMemory ? (
        <ListSection>
          <ListRow icon="memory" title="Memory" accessibilityHint="What the workspace remembers about you in this project" onPress={onMemory} />
        </ListSection>
      ) : null}

      {onWikis ? (
        <ListSection>
          <ListRow icon="document" title="Wikis" accessibilityHint="Read the project's DeepWikis" onPress={onWikis} />
        </ListSection>
      ) : null}

      {onWorkforce ? (
        <ListSection>
          <ListRow
            icon="people"
            title="Workforce proposals"
            accessibilityHint="Hire proposals and drafted reports from the project's workforce managers"
            onPress={onWorkforce}
          />
        </ListSection>
      ) : null}

      <ListSection title="About">
        {onAbout ? <ListRow icon="sparkles" title={`About ${identity.displayName}`} value={appVersion ?? null} onPress={onAbout} /> : null}
        <ListRow icon="info" title="Privacy policy" onPress={onPrivacy} />
        <ListRow icon="link" title="Support" onPress={onSupport} />
        <SupportContactRow contact={supportContact} onPress={onSupportContact} />
        {onDesignGallery ? <ListRow icon="palette" title="Design gallery" subtitle="Development builds only" onPress={onDesignGallery} /> : null}
      </ListSection>

      <ListSection>
        <ListRow title="Log out & wipe" destructive onPress={onLogOut} />
      </ListSection>
    </>
  );
}

const styles = StyleSheet.create({
  banner: { borderRadius: 16, borderCurve: 'continuous', padding: 16, gap: 4 },
  bannerTitle: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  segmentRow: { padding: 12 },
});

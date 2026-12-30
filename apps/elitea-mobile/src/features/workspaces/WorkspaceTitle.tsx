import { StyleSheet, useWindowDimensions, View } from 'react-native';

import { displayHost } from '@/features/connect/connectFlow';
import { useActiveWorkspace } from '@/features/workspaces/activeWorkspace';
import { WorkspaceMark } from '@/features/workspaces/WorkspaceMark';
import { useWorkspaceList } from '@/state/workspaceList';
import { Text } from '@/ui';

/**
 * Header title of every signed-in screen. With two or more workspaces on the device, the ACTIVE
 * workspace's mark and host stand under the title, so the user always knows which one they are
 * typing into (two workspaces may share a brand). With one there is nothing to mix up, and the
 * title stands alone. It is a title, not a button: the switcher is on Home and in Settings.
 * `beside` is the width the bar's own buttons take: the bar never narrows a custom title, so a
 * long one would run under them.
 */
export function WorkspaceTitle({ title, beside = 0 }: { title: string; beside?: number }) {
  const workspace = useActiveWorkspace();
  const several = useWorkspaceList().length > 1;
  const { width } = useWindowDimensions();
  const maxWidth = Math.max(MIN_TITLE_WIDTH, Math.min(MAX_TITLE_WIDTH, width - beside));
  if (workspace === null || !several) {
    return (
      <Text variant="headline" heading emphasized numberOfLines={1} style={{ maxWidth }}>
        {title}
      </Text>
    );
  }
  const host = displayHost(workspace.origin);
  return (
    <View accessible accessibilityRole="header" accessibilityLabel={`${title}. Workspace ${host}`} testID="workspace-title" style={[styles.box, { maxWidth }]}>
      <Text variant="headline" emphasized numberOfLines={1}>
        {title}
      </Text>
      <View style={styles.hostRow}>
        <WorkspaceMark origin={workspace.origin} image={workspace.logoMark} brand={workspace.brand} size={14} />
        <Text variant="caption" tone="secondary" numberOfLines={1} style={styles.host}>
          {host}
        </Text>
      </View>
    </View>
  );
}

const MAX_TITLE_WIDTH = 220;
const MIN_TITLE_WIDTH = 88;

const styles = StyleSheet.create({
  box: { alignItems: 'center' },
  host: { flexShrink: 1 },
  hostRow: { flexDirection: 'row', alignItems: 'center', gap: 4, maxWidth: '100%' },
});

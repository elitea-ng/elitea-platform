import type { ReactNode } from 'react';
import { StyleSheet, View } from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';

import { useMessageBarActions } from '@/features/messageBar/MessageBarProvider';
import { MessageBarView } from '@/features/messageBar/MessageBarView';
import { bottomAccessoryAvailable, uiPlatform, useLayoutMargin } from '@/ui';

/**
 * The fixed "Message…" bar above the tab bar where there is no bottom accessory: iOS before 26
 * and Android. On iOS 26 it draws nothing: the tab bar's accessory is the bar there. Each tab's
 * screen puts it under its content, so the content ends above it and nothing scrolls behind it.
 */
export function DockedMessageBar() {
  const actions = useMessageBarActions();
  const margin = useLayoutMargin();
  const insets = useSafeAreaInsets();
  if (bottomAccessoryAvailable()) return null;
  // iOS: the tab screen reaches under the tab bar, and its bottom safe area is the bar. Android: the
  // tab content already ends above the navigation bar.
  const below = uiPlatform === 'ios' ? insets.bottom : 0;
  return (
    <View testID="message-bar-docked" style={[styles.dock, { paddingHorizontal: margin, paddingBottom: below + 8 }]}>
      <MessageBarView variant="docked" {...actions} />
    </View>
  );
}

/**
 * A tab's content with the docked message bar under it. On iOS 26 there is no docked bar, and the
 * content is not wrapped: the system looks for the screen's own scroll view, and shrinks the title
 * and the tab bar only when it finds it.
 */
export function WithMessageBar({ children }: { children: ReactNode }) {
  if (bottomAccessoryAvailable()) return <>{children}</>;
  return (
    <View style={styles.fill}>
      <View style={styles.fill}>{children}</View>
      <DockedMessageBar />
    </View>
  );
}

const styles = StyleSheet.create({
  fill: { flex: 1 },
  dock: { paddingTop: 8 },
});

import { ActivityIndicator, StyleSheet, View } from 'react-native';

import { useDesign } from '@/design/DesignProvider';
import type { ActivityGlyphKind } from '@/features/chats/activity';

const SIZE = 16;

/**
 * A Chats row's activity glyph (client contract 1.12), the mobile twin of the web's
 * `ConversationActivityGlyph`: a spinner while a turn runs, an amber ring with a dot when the
 * conversation waits for the user, a filled dot for an unread answer. A read answer has no
 * glyph. Colours are design tokens, so a brand pack and the dark scheme re-theme it. Decorative: the
 * row's spoken label carries the state (`ACTIVITY_LABEL`).
 */
export function ActivityGlyph({ kind }: { kind: ActivityGlyphKind }) {
  const { colors } = useDesign();
  if (kind === 'done') return null;
  return (
    <View testID={`activity-${kind}`} accessible={false} importantForAccessibility="no-hide-descendants" style={styles.box}>
      {kind === 'running' ? <ActivityIndicator size="small" color={colors.textSecondary} /> : null}
      {kind === 'needs_you' ? (
        <View style={[styles.ring, { borderColor: colors.warning }]}>
          <View style={[styles.dot, { backgroundColor: colors.warning }]} />
        </View>
      ) : null}
      {kind === 'unread' ? <View style={[styles.unread, { backgroundColor: colors.accent }]} /> : null}
    </View>
  );
}

const styles = StyleSheet.create({
  box: { minWidth: SIZE, minHeight: SIZE, alignItems: 'center', justifyContent: 'center' },
  ring: { width: SIZE - 2, height: SIZE - 2, borderRadius: SIZE, borderWidth: 2, alignItems: 'center', justifyContent: 'center' },
  unread: { width: 10, height: 10, borderRadius: 5 },
  dot: { width: 5, height: 5, borderRadius: 3 },
});

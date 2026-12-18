import { StyleSheet, View } from 'react-native';

import { SKIPPED_CAPABILITIES_TITLE, skippedCapabilityLine, type SkippedCapabilities } from '@elitea/client-core/stream';

import { useDesign } from '@/design/DesignProvider';
import { GlassSurface, Icon, Text } from '@/ui';

/**
 * One compact notice under a finished answer naming each capability the
 * agent could not use and why (#3592 on web, #4044 on mobile): "Toolkit Jira
 * (jira): The credential of this toolkit was deleted." The lines are
 * client-core's English source strings, the words web shows.
 */
export function SkippedCapabilitiesNotice({ skipped }: { skipped: SkippedCapabilities }) {
  const design = useDesign();
  const { items, more } = skipped;
  if (items.length === 0) return null;
  return (
    <GlassSurface radius={design.radius.md} style={styles.card} testID="skipped-capabilities-notice">
      <View style={styles.row} accessible accessibilityRole="text">
        <Icon name="info" size={18} tone="secondary" />
        <Text variant="footnote" tone="secondary" emphasized style={styles.flex}>
          {SKIPPED_CAPABILITIES_TITLE}
        </Text>
      </View>
      {items.map((item) => (
        <Text key={`${item.kind}:${item.name}:${item.type ?? ''}:${item.reasonCode}`} variant="footnote" tone="secondary" testID="skipped-capability">
          {skippedCapabilityLine(item)}
        </Text>
      ))}
      {more > 0 ? (
        <Text variant="footnote" tone="secondary">
          {`${more} more not shown.`}
        </Text>
      ) : null}
    </GlassSurface>
  );
}

const styles = StyleSheet.create({
  card: { alignSelf: 'stretch', gap: 4, paddingHorizontal: 12, paddingVertical: 10, marginTop: 6 },
  row: { flexDirection: 'row', alignItems: 'flex-start', gap: 8 },
  flex: { flex: 1 },
});

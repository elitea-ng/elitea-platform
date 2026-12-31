import { Pressable, StyleSheet, View } from 'react-native';

import { useDesign } from '@/design/DesignProvider';
import { GlassSurface, hitTarget, Icon, IconButton, ripple, Text, uiPlatform } from '@/ui';

/**
 * Where the bar is drawn:
 * - `accessory`: the iOS 26 bottom accessory above the tab bar (the system draws its glass);
 * - `inline`: the same accessory while the tab bar is minimised, where only a small capsule is left;
 * - `docked`: iOS before 26 and Android, a fixed bar of our own above the tab bar.
 */
export type MessageBarVariant = 'accessory' | 'inline' | 'docked';

export interface MessageBarActions {
  /** Opens New chat with the keyboard up. */
  onMessage: () => void;
  /** Opens the photo and file menu. */
  onPlus: () => void;
  /** Dictates into a new chat; null where the device cannot dictate on-device. */
  onDictate: (() => void) | null;
}

/** The accessory is a fixed-height system container: its text may grow this much and no more. */
export const ACCESSORY_TEXT_SCALE = 1.3;

/**
 * The "Message…" bar above the tabs (docs/design-system.md §4.12): a plus (photo, file), the
 * "Message…" field that opens New chat, and dictate. At accessibility text sizes, and in the
 * minimised accessory, only the field is left: the plus and dictate are one tap further, in New
 * chat's own composer, because the bar cannot grow with the text.
 */
export function MessageBarView({ variant, onMessage, onPlus, onDictate }: MessageBarActions & { variant: MessageBarVariant }) {
  const design = useDesign();
  const small = variant === 'inline' || design.accessibilityLayout;
  const cap = variant === 'docked' ? undefined : ACCESSORY_TEXT_SCALE;
  const row = (
    <View style={[styles.row, variant === 'docked' ? styles.docked : styles.accessory]}>
      {small ? null : <IconButton testID="message-bar-plus" icon="plus" variant="plain" size={36} accessibilityLabel="Add a photo or file" onPress={onPlus} />}
      <Pressable
        testID="message-bar-open"
        accessibilityRole="button"
        accessibilityLabel="Message"
        accessibilityHint="Opens a new chat with the keyboard ready"
        onPress={onMessage}
        android_ripple={ripple(design)}
        style={({ pressed }) => [styles.field, { minHeight: hitTarget() }, pressed && uiPlatform === 'ios' ? styles.pressed : null]}>
        {small ? <Icon name="newChat" size={20} tone="secondary" /> : null}
        <Text variant="body" tone="secondary" numberOfLines={1} maxFontSizeMultiplier={cap} style={styles.text}>
          Message…
        </Text>
      </Pressable>
      {small || onDictate === null ? null : (
        <IconButton testID="message-bar-dictate" icon="mic" variant="plain" size={36} accessibilityLabel="Dictate a message" onPress={onDictate} />
      )}
    </View>
  );
  if (variant !== 'docked') return row;
  return (
    <GlassSurface radius={design.radius.composer} style={styles.surface}>
      {row}
    </GlassSurface>
  );
}

const styles = StyleSheet.create({
  row: { flexDirection: 'row', alignItems: 'center', gap: 4 },
  accessory: { flex: 1, paddingHorizontal: 8 },
  docked: { paddingHorizontal: 6 },
  surface: { overflow: 'hidden' },
  field: { flex: 1, flexDirection: 'row', alignItems: 'center', gap: 8, paddingHorizontal: 8, justifyContent: 'flex-start' },
  text: { flexShrink: 1 },
  pressed: { opacity: 0.7 },
});

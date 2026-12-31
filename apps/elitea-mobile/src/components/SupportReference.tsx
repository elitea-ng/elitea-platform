import * as Clipboard from 'expo-clipboard';
import { useContext, useEffect, useState } from 'react';
import { StyleSheet, View } from 'react-native';

import { safeSupportRef, supportRefLine } from '@/api/errors';
import { OwnLongPressMenu } from '@/security/textSelection';
import { Button, haptic, Text } from '@/ui';

/**
 * The support reference of a failed request (ADR-0058 E8.13c, issue 2451),
 * with the web's wording (E8.13a): "Support ref: …" as selectable text and a
 * Copy action. The reference is the server's `X-Elitea-Support-Ref`; it is
 * shown and copied, nothing else. Nothing is drawn without one (a network
 * failure has none): a reference is never made up here.
 */

export { supportRefLine };

export const COPY_SUPPORT_REF = 'Copy';
export const COPY_SUPPORT_REF_LABEL = 'Copy support reference';
/** How long "Copied" shows before the button reads Copy again. */
const COPIED_MS = 2000;

export function SupportReference({ supportRef }: { supportRef?: string | null }) {
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return undefined;
    const timer = setTimeout(() => setCopied(false), COPIED_MS);
    return () => clearTimeout(timer);
  }, [copied]);
  const ownMenu = useContext(OwnLongPressMenu);
  const shown = safeSupportRef(supportRef);
  if (shown === undefined) return null;
  return (
    <View style={styles.row} testID="support-reference">
      <Text variant="footnote" tone="secondary" selectable={!ownMenu} testID="support-reference-text">
        {supportRefLine(shown)}
      </Text>
      <Button
        title={copied ? 'Copied' : COPY_SUPPORT_REF}
        icon={copied ? 'check' : 'copy'}
        variant="tonal"
        size="small"
        accessibilityLabel={COPY_SUPPORT_REF_LABEL}
        onPress={() => {
          // A failed write (the app went to the background) leaves the button as it was.
          Clipboard.setStringAsync(shown).then(
            () => {
              haptic('copy');
              setCopied(true);
            },
            () => {},
          );
        }}
      />
    </View>
  );
}

const styles = StyleSheet.create({
  row: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', gap: 8 },
});

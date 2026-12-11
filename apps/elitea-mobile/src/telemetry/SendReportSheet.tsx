import { useState } from 'react';
import { ScrollView, StyleSheet, View } from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { useDesign } from '@/design/DesignProvider';
import { useModalAnimation } from '@/features/a11y/motion';
import { LockAwareModal } from '@/security/lock/LockAwareModal';
import { useShareOut } from '@/security/policy';
import { SEND_REPORT_COPY } from '@/telemetry/consentCopy';
import { clearLocalReport } from '@/telemetry/localReport';
import { sendReportText, type SendOutcome } from '@/telemetry/reporter';
import { Button, Text } from '@/ui';

type Phase = 'preview' | 'sending' | 'failed' | 'forbidden' | 'sent';

export interface SendReportSheetProps {
  visible: boolean;
  /** The kept report text: shown as it is, and posted as it is. */
  text: string;
  /** The workspace host, named as the destination. */
  host: string | null;
  onClose: () => void;
  /** The API client of the workspace (tests); the session's by default. */
  client?: ApiClient;
}

/**
 * The preview of "Send report" (ADR-0058 E9.14): the exact text that would be posted to
 * `POST /api/v2/telemetry/client`, the destination, Send and Cancel. The posted body is that text
 * (`sendReportText`), not a copy rebuilt from fields. A send is one explicit act, whatever the
 * level, and posts once; the local slot is cleared after it succeeded. A failed send keeps the
 * report and offers Send again.
 */
export function SendReportSheet({ visible, text, host, onClose, client }: SendReportSheetProps) {
  const animation = useModalAnimation('slide');
  return (
    <LockAwareModal visible={visible} animationType={animation} presentationStyle="pageSheet" onRequestClose={onClose}>
      {visible ? <SheetBody text={text} host={host} onClose={onClose} client={client} /> : null}
    </LockAwareModal>
  );
}

function SheetBody({ text, host, onClose, client }: Omit<SendReportSheetProps, 'visible'>) {
  const { colors, radius } = useDesign();
  const insets = useSafeAreaInsets();
  const shareOut = useShareOut();
  const [phase, setPhase] = useState<Phase>('preview');
  // The preview is the text from the moment the sheet opened: a later error does not change what Send posts.
  const [shown] = useState(text);

  const send = async () => {
    if (phase === 'sending' || phase === 'sent') return;
    setPhase('sending');
    let outcome: SendOutcome;
    try {
      outcome = await sendReportText(client ?? sessionApiClient(), shown);
    } catch {
      outcome = 'failed';
    }
    if (outcome === 'sent') {
      await clearLocalReport();
      setPhase('sent');
    } else {
      setPhase(outcome === 'forbidden' ? 'forbidden' : 'failed');
    }
  };

  const message =
    phase === 'sent'
      ? SEND_REPORT_COPY.sent
      : phase === 'failed'
        ? SEND_REPORT_COPY.failed
        : phase === 'forbidden'
          ? SEND_REPORT_COPY.forbidden
          : null;

  return (
    <View style={[styles.sheet, { backgroundColor: colors.elevated, paddingTop: Math.max(insets.top, 12), paddingBottom: Math.max(insets.bottom, 12) }]}>
      <Text variant="title3" heading>
        {SEND_REPORT_COPY.previewTitle}
      </Text>
      <Text variant="footnote" tone="secondary">
        {SEND_REPORT_COPY.previewIntro} {SEND_REPORT_COPY.destination(host)}
      </Text>
      <ScrollView style={[styles.body, { backgroundColor: colors.surfaceSunken, borderRadius: radius.md }]} contentContainerStyle={styles.bodyContent}>
        <Text variant="code" selectable={shareOut} testID="send-report-preview">
          {shown}
        </Text>
      </ScrollView>
      {message ? (
        <Text variant="footnote" tone={phase === 'sent' ? 'success' : 'danger'} accessibilityLiveRegion="polite" accessibilityRole={phase === 'sent' ? undefined : 'alert'} testID="send-report-status">
          {message}
        </Text>
      ) : null}
      {phase === 'sent' || phase === 'forbidden' ? (
        <Button title={SEND_REPORT_COPY.done} variant="tonal" onPress={onClose} testID="send-report-done" />
      ) : (
        <View style={styles.actions}>
          <Button
            title={phase === 'sending' ? SEND_REPORT_COPY.sending : SEND_REPORT_COPY.send}
            loading={phase === 'sending'}
            onPress={() => void send()}
            testID="send-report-send"
          />
          <Button title={SEND_REPORT_COPY.cancel} variant="plain" onPress={onClose} disabled={phase === 'sending'} testID="send-report-cancel" />
        </View>
      )}
    </View>
  );
}

const styles = StyleSheet.create({
  sheet: { flex: 1, paddingHorizontal: 16, gap: 12 },
  body: { flex: 1, borderCurve: 'continuous' },
  bodyContent: { padding: 12 },
  actions: { gap: 4 },
});

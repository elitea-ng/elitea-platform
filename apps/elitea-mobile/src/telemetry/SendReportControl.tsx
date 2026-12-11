import { useState } from 'react';

import { SEND_REPORT_COPY } from '@/telemetry/consentCopy';
import { SendReportSheet } from '@/telemetry/SendReportSheet';
import { useSendReport } from '@/telemetry/useSendReport';
import { Button, ListRow, ListSection, Text } from '@/ui';

/**
 * "Send report" (ADR-0058 E9.14): on the error screen a button, in Settings a row beside the
 * error-reports control. Both open the preview. Nothing shows without a kept report; under the
 * workspace's `forbidden` policy the reason shows and there is no button.
 */
export function SendReportControl({ layout }: { layout: 'screen' | 'settings' }) {
  const state = useSendReport();
  const [open, setOpen] = useState(false);
  if (state.kind === 'none') return null;
  if (state.kind === 'forbidden') {
    return layout === 'screen' ? (
      <Text variant="footnote" tone="secondary" testID="send-report-hidden">
        {SEND_REPORT_COPY.hiddenForbidden}
      </Text>
    ) : (
      <ListSection title={SEND_REPORT_COPY.settingsTitle}>
        <ListRow icon="info" title={SEND_REPORT_COPY.button} subtitle={SEND_REPORT_COPY.hiddenForbidden} numberOfLines={2} testID="send-report-hidden" />
      </ListSection>
    );
  }
  const sheet = <SendReportSheet visible={open} text={state.text} host={state.host} onClose={() => setOpen(false)} />;
  return layout === 'screen' ? (
    <>
      <Button title={SEND_REPORT_COPY.button} variant="plain" onPress={() => setOpen(true)} testID="crash-send-report" />
      {sheet}
    </>
  ) : (
    <>
      <ListSection title={SEND_REPORT_COPY.settingsTitle} footer={SEND_REPORT_COPY.settingsSubtitle}>
        <ListRow icon="share" title={SEND_REPORT_COPY.button} onPress={() => setOpen(true)} testID="settings-send-report" />
      </ListSection>
      {sheet}
    </>
  );
}

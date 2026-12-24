import { StyleSheet, View } from 'react-native';

import { useMonitoringNotice } from '@/api/queries/monitoringNotice';
import { Text } from '@/ui';
import type { ObjectId } from '@/api/ids';

export const MONITORING_NOTICE_TEXT = 'This project may score agent answers from chat history. Contact and payment data is masked first, names are not.';

/** One line above the transcript while the project agreed to score answers from chat history (ADR-0040 Amendment 1). */
export function MonitoringNotice({ projectId }: { projectId: ObjectId | null }) {
  const scored = useMonitoringNotice(projectId);
  if (!scored) return null;
  return (
    <View style={styles.wrap} testID="chat-monitoring-notice">
      <Text variant="footnote" tone="secondary">
        {MONITORING_NOTICE_TEXT}
      </Text>
    </View>
  );
}

const styles = StyleSheet.create({
  wrap: { paddingHorizontal: 16, paddingTop: 8, paddingBottom: 4 },
});

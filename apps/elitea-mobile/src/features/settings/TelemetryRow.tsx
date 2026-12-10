import type { EffectiveTelemetryLevel, ResolvedTelemetryLevel } from '@elitea/client-core/telemetry';
import { StyleSheet, View } from 'react-native';

import { TELEMETRY_COPY, telemetryStatement } from '@/telemetry/consentCopy';
import { ListRow, ListSection, SegmentedControl, Text } from '@/ui';

const LEVELS: readonly EffectiveTelemetryLevel[] = ['off', 'errors', 'errors_and_performance'];
const RANK: Record<EffectiveTelemetryLevel, number> = { off: 0, errors: 1, errors_and_performance: 2 };

export interface TelemetryRowProps {
  resolved: ResolvedTelemetryLevel;
  /** The highest level the workspace policy lets the person choose. */
  maxLevel: EffectiveTelemetryLevel;
  /** The workspace host, named as the destination. */
  host: string | null;
  onChoose: (level: EffectiveTelemetryLevel) => void;
  /** A failed save, shown under the control. */
  error?: string | null;
}

/**
 * Settings › Error reports (ADR-0058 E9.7): the control (off / errors / errors and performance,
 * up to the policy's level) with the effective level, the destination, what a report holds and
 * never holds, and that device signals are not error reports. Under a managed level it is read
 * only with "Managed by your organization", the way the support line shows the MDM's; under a
 * `required` or `forbidden` policy it is read only with the reason.
 */
export function TelemetryRow({ resolved, maxLevel, host, onChoose, error = null }: TelemetryRowProps) {
  const statement = telemetryStatement(host);
  if (resolved.control === 'hidden') {
    return (
      <ListSection title={TELEMETRY_COPY.title} footer={statement}>
        <ListRow
          icon="shield"
          title={TELEMETRY_COPY.controlLabel}
          value={TELEMETRY_COPY.levels[resolved.level]}
          subtitle={TELEMETRY_COPY.hidden[resolved.reason]}
          numberOfLines={2}
          testID="telemetry-row-readonly"
        />
      </ListSection>
    );
  }
  const segments = LEVELS.filter((level) => RANK[level] <= RANK[maxLevel]).map((level) => ({ value: level, label: TELEMETRY_COPY.levels[level] }));
  return (
    <ListSection title={TELEMETRY_COPY.title} footer={statement}>
      <View style={styles.segmentRow} testID="telemetry-row-control">
        <SegmentedControl accessibilityLabel={TELEMETRY_COPY.controlLabel} value={resolved.level} onChange={onChoose} segments={segments} />
        {error ? (
          <Text variant="footnote" tone="danger" accessibilityRole="alert">
            {error}
          </Text>
        ) : null}
      </View>
    </ListSection>
  );
}

const styles = StyleSheet.create({
  segmentRow: { padding: 12, gap: 8 },
});

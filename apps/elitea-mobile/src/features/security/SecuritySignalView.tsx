import { ActivityIndicator, ScrollView, StyleSheet, View } from 'react-native';

import { SECURITY_SIGNAL_COPY as COPY, signalLabels, type SecuritySignalView as Signal } from '@/api/queries/securitySignal';
import { useDesign } from '@/design/DesignProvider';
import { parseServerTime } from '@/lib/time';
import { EmptyState, ListRow, ListSection, Text, useLayoutMargin } from '@/ui';

export type SecuritySignalStatus =
  | { kind: 'loading' }
  | { kind: 'ready'; signal: Signal }
  /** One state for "no permission", "gone", offline or an older workspace: a message and no retry. */
  | { kind: 'unavailable'; title: string; message: string };

/** The signal's time in the device's locale and zone, or the server's value when it does not parse. */
export function signalTime(value: string, locale?: string, timeZone?: string): string {
  const ms = parseServerTime(value);
  if (ms === null) return value;
  return new Intl.DateTimeFormat(locale, { dateStyle: 'medium', timeStyle: 'short', timeZone }).format(ms);
}

const capitalised = (word: string): string => (word === '' ? word : word.charAt(0).toUpperCase() + word.slice(1));

/**
 * The read-only detail of one security signal (ADR-0058 E5.16): its type, severity, confidence,
 * category, time, project or "Platform", and the labels of the actor's role and the provenance.
 * Nothing on it acts: no row is pressable, and review, triage and rules are on the web.
 */
export function SecuritySignalView({ status }: { status: SecuritySignalStatus }) {
  const { colors } = useDesign();
  const margin = useLayoutMargin();
  if (status.kind === 'loading') {
    return (
      <View style={[styles.flex, styles.center, { backgroundColor: colors.background }]}>
        <ActivityIndicator color={colors.accent} />
      </View>
    );
  }
  if (status.kind === 'unavailable') {
    return (
      <View style={[styles.flex, { backgroundColor: colors.background }]}>
        <EmptyState mark="none" title={status.title} body={status.message} />
      </View>
    );
  }
  const { signal } = status;
  const labels = signalLabels(signal);
  return (
    <ScrollView
      contentInsetAdjustmentBehavior="automatic"
      style={{ backgroundColor: colors.background }}
      contentContainerStyle={[styles.content, { paddingHorizontal: margin }]}>
      <ListSection title={COPY.sectionSignal}>
        <ListRow title={COPY.type} value={signal.type} />
        <ListRow title={COPY.severity} value={capitalised(signal.severity)} />
        <ListRow title={COPY.confidence} value={signal.confidence ? capitalised(signal.confidence) : COPY.noConfidence} />
        <ListRow title={COPY.category} value={signal.category} />
        <ListRow title={COPY.time} value={signalTime(signal.time)} />
        <ListRow title={COPY.scope} value={signal.projectId === null ? COPY.platform : COPY.project(signal.projectId)} />
      </ListSection>
      {labels.length > 0 ? (
        <ListSection title={COPY.sectionActor} footer={COPY.footer}>
          {labels.map((label) => (
            <ListRow key={label} title={label} numberOfLines={3} />
          ))}
        </ListSection>
      ) : (
        <Text variant="footnote" tone="secondary">
          {COPY.footer}
        </Text>
      )}
    </ScrollView>
  );
}

const styles = StyleSheet.create({
  flex: { flex: 1 },
  center: { alignItems: 'center', justifyContent: 'center' },
  content: { paddingTop: 16, paddingBottom: 32, gap: 8 },
});

import * as Clipboard from 'expo-clipboard';
import { useState } from 'react';
import { StyleSheet, View } from 'react-native';

import { BLOCKED_NOTICE_LINES, fillBlockedNoticeMessage, type BlockedNotice } from '@elitea/client-core/stream';

import { blockedNoticeLines } from '@/features/chat/blockedNotice';
import type { ChatMessage } from '@/features/chat/messageModel';
import { useStoredBlockedNotices } from '@/features/chat/useStoredBlockedNotices';
import { Button, haptic, Text } from '@/ui';

/**
 * The blocked notice on mobile (ADR-0058 decision 10, E6.6 #2426): the
 * client-core source strings of a notice, plain text, one line each, then
 * the support reference as selectable text with a Copy reference action.
 * Every field is untrusted and rendered as text, never as markup. There is
 * no cap override here: the cap stop notice says to ask an administrator.
 */

/** The reference line, as the person reads it and an administrator looks it up. */
export function referenceLine(reference: string): string {
  return fillBlockedNoticeMessage({ ...BLOCKED_NOTICE_LINES.reference, values: { reference } });
}

export const COPY_REFERENCE = 'Copy reference';

function ReferenceRow({ reference }: { reference: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <View style={styles.reference}>
      <Text variant="footnote" tone="secondary" selectable testID="blocked-notice-reference">
        {referenceLine(reference)}
      </Text>
      <Button
        title={copied ? 'Copied' : COPY_REFERENCE}
        icon={copied ? 'check' : 'copy'}
        variant="tonal"
        size="small"
        accessibilityLabel={COPY_REFERENCE}
        onPress={() => {
          void Clipboard.setStringAsync(reference).then(() => {
            haptic('copy');
            setCopied(true);
          });
        }}
      />
    </View>
  );
}

/** One notice: the headline in the danger tone (info for a throttle with a wait), the other lines muted. */
export function BlockedNoticeCard({ notice, cap }: { notice: BlockedNotice; cap?: string | null }) {
  const [headline, ...rest] = blockedNoticeLines(notice, cap);
  const tone = notice.kind === 'rate_limited' && notice.retryAfter !== undefined ? 'secondary' : 'danger';
  return (
    <View style={styles.notice} testID={`blocked-notice-${notice.kind}`}>
      <View accessible accessibilityRole="alert">
        <Text variant="footnote" tone={tone} emphasized>
          {headline}
        </Text>
        {rest.map((line) => (
          <Text key={line} variant="footnote" tone="secondary">
            {line}
          </Text>
        ))}
      </View>
      {notice.reference !== undefined ? <ReferenceRow reference={notice.reference} /> : null}
    </View>
  );
}

/** The blocked notices of one answer, one card each (at most 16, the parser's bound). */
export function BlockedNoticeList({ notices, cap }: { notices: readonly BlockedNotice[]; cap?: string | null }) {
  if (notices.length === 0) return null;
  return (
    <View style={styles.list} testID="blocked-notices">
      {notices.map((notice, index) => (
        <BlockedNoticeCard key={`${notice.kind}:${notice.stage ?? ''}:${notice.reference ?? index}`} notice={notice} cap={notice.kind === 'cap_reached' ? cap : null} />
      ))}
    </View>
  );
}

/** A stored failed answer's notices: the cap stop at once, the route's (with the reference) once read. */
export function StoredBlockedNotices({ projectId, message }: { projectId: number | null; message: ChatMessage }) {
  const notices = useStoredBlockedNotices(projectId, message);
  return <BlockedNoticeList notices={notices} cap={message.failure?.cap ?? null} />;
}

const styles = StyleSheet.create({
  list: { alignSelf: 'stretch', gap: 8 },
  notice: { gap: 4, paddingVertical: 2 },
  reference: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', gap: 8 },
});

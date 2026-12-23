import { router, type Href } from 'expo-router';
import * as WebBrowser from 'expo-web-browser';
import { useMemo } from 'react';
import { StyleSheet, View } from 'react-native';

import { useCitedEntities, type PersistedToolStep } from '@/api/queries/messageTraces';
import { useDesign } from '@/design/DesignProvider';
import { chatSources, liveCitedEntities, type ChatSource, type CitedEntity } from '@/features/chat/chatSources';
import type { ToolStep } from '@/features/chat/toolActivity';
import { confirmAndOpenLink, safeLinkHost } from '@/features/markdown/links';
import { useSession } from '@/state/session';
import { Chip, Icon, Text } from '@/ui';
import type { IconName } from '@/ui';
import type { ObjectId } from '@/api/ids';

const ICON: Record<ChatSource['kind'], IconName> = { wiki: 'document', code: 'code', document: 'document', entity: 'grid' };

/** The in-app wiki reader at a page (and heading). */
export function wikiPageHref(toolkitId: ObjectId, page: string, slug: string | null): Href {
  return { pathname: '/wiki/[toolkitId]/page', params: { toolkitId: String(toolkitId), page, ...(slug === null ? {} : { slug }) } } as Href;
}

/** What a tap on a source does. */
export function openSource(source: ChatSource): void {
  const target = source.target;
  if (target === null) return;
  if (target.kind === 'wiki') {
    router.push(wikiPageHref(target.toolkitId, target.page, target.slug));
  } else if (target.kind === 'web') {
    // The workspace's own web app: no host to confirm.
    void WebBrowser.openBrowserAsync(target.url).catch(() => {});
  } else {
    const host = safeLinkHost(target.url);
    if (host !== null) confirmAndOpenLink(target.url, host);
  }
}

/** A source without a place to go: a label a screen reader still reads. */
function SourceLabel({ source }: { source: ChatSource }) {
  const { colors, radius } = useDesign();
  return (
    <View
      accessible
      accessibilityRole="text"
      accessibilityLabel={source.accessibilityLabel}
      testID={`source-label-${source.kind}`}
      style={[styles.label, { borderColor: colors.separator, borderRadius: radius.pill }]}>
      <Icon name={ICON[source.kind]} size={14} tone="secondary" />
      <Text variant="footnote" tone="secondary" numberOfLines={1} style={styles.labelText}>
        {source.label}
      </Text>
    </View>
  );
}

/** The row itself: "Sources", then a chip per source. Nothing when there are none. */
export function SourceChips({ sources }: { sources: readonly ChatSource[] }) {
  if (sources.length === 0) return null;
  return (
    <View style={styles.row} testID="answer-sources">
      <Text variant="footnote" tone="secondary">
        Sources
      </Text>
      {sources.map((source) =>
        source.target === null ? (
          <SourceLabel key={source.id} source={source} />
        ) : (
          <Chip
            key={source.id}
            label={source.label}
            icon={ICON[source.kind]}
            accessibilityLabel={source.accessibilityLabel}
            accessibilityRole="link"
            testID={`source-chip-${source.kind}`}
            onPress={() => openSource(source)}
          />
        ),
      )}
    </View>
  );
}

/** A live answer's sources: everything it needs is in the turn. */
export function LiveAnswerSources({ text, steps }: { text: string; steps: readonly ToolStep[] }) {
  const origin = useSession((s) => s.serverOrigin);
  const sources = useMemo(() => chatSources(text, steps, liveCitedEntities(steps), origin), [text, steps, origin]);
  return <SourceChips sources={sources} />;
}

const isPersisted = (step: ToolStep): step is PersistedToolStep => typeof (step as Partial<PersistedToolStep>).traceId === 'number';

/** A stored answer's sources: its Inventory citations are read from the trace once (the step list carries no output). */
export function StoredAnswerSources({ text, steps, projectId, online }: { text: string; steps: readonly ToolStep[]; projectId: ObjectId | null; online: boolean }) {
  const origin = useSession((s) => s.serverOrigin);
  const stored = useMemo(() => steps.filter(isPersisted), [steps]);
  const cited = useCitedEntities(projectId, stored, online);
  const entities: CitedEntity[] = useMemo(() => [...liveCitedEntities(steps), ...(cited.data ?? [])], [steps, cited.data]);
  const sources = useMemo(() => chatSources(text, steps, entities, origin), [text, steps, entities, origin]);
  return <SourceChips sources={sources} />;
}

const styles = StyleSheet.create({
  row: { alignSelf: 'stretch', flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', gap: 6, paddingTop: 6 },
  label: { flexDirection: 'row', alignItems: 'center', gap: 4, minHeight: 32, maxWidth: '100%', paddingHorizontal: 10, borderWidth: StyleSheet.hairlineWidth },
  labelText: { flexShrink: 1 },
});

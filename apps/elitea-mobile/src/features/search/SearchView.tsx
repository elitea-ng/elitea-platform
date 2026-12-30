import type { ReactElement } from 'react';
import { ActivityIndicator, StyleSheet, View } from 'react-native';

import type { ObjectId } from '@/api/ids';
import type { PublicAgent } from '@/api/queries/discover';
import { useDesign } from '@/design/DesignProvider';
import { ConversationList, type ChatListItem, type ChatRowActions } from '@/features/chats/ConversationList';
import { AgentIcon } from '@/features/discover/AgentIcon';
import { agentCardLabel } from '@/features/discover/DiscoverView';
import { TagList } from '@/features/discover/TagList';
import type { AgentSearchStatus } from '@/features/search/useGlobalSearch';
import { Button, EmptyState, ListRow, ListSection, Text, useLayoutMargin } from '@/ui';

/** Said once, above the results: the chat half of the search reaches only what this device has saved. */
export const CHATS_ON_DEVICE_NOTE = 'Chats are searched on this device only: their titles and the messages it has saved. Older chats show here once they are on this device.';

/** The two groups' labels. */
export const CHATS_GROUP = 'Chats';
export const MARKETPLACE_GROUP = 'Marketplace';

export interface SearchViewProps {
  /** What was typed, trimmed; '' before anything is typed. */
  query: string;
  chats: readonly ChatListItem[];
  agents: readonly PublicAgent[];
  agentStatus: AgentSearchStatus;
  projectId: ObjectId | null;
  now?: number;
  onOpenChat: (row: ChatListItem) => void;
  onOpenAgent: (agent: PublicAgent) => void;
  onRetryAgents: () => void;
  /** The chat rows' swipe, long-press and accessibility actions: as on Chats. */
  actions?: ChatRowActions | null;
  busyId?: ObjectId | null;
  busyText?: string;
  /** Room at the end of the list for the bars over it; see `bottomBarsClearance`. */
  bottomInset?: number;
  /** Above the results, under the large title (the workspace pill). */
  header?: ReactElement;
}

/**
 * The Search tab's results (docs/screens.md §3a): one scroll, two labelled groups. Chats are the
 * Chats list's own rows (swipe, long press, accessibility actions); the Marketplace group lists the
 * agents the server found, each opening the agent's sheet. Before anything is typed the screen says
 * what is searched, and where the chat part stops.
 */
export function SearchView({
  query,
  chats,
  agents,
  agentStatus,
  projectId,
  now,
  onOpenChat,
  onOpenAgent,
  onRetryAgents,
  actions,
  busyId,
  busyText,
  bottomInset = 0,
  header,
}: SearchViewProps) {
  const margin = useLayoutMargin();
  const searching = query !== '';
  const nothing = chats.length === 0 && agents.length === 0 && agentStatus !== 'loading' && agentStatus !== 'error';
  const empty = !searching ? (
    <EmptyState
      mark="small"
      title="Search chats and agents"
      body="Finds your chats by title or message, and agents in the Marketplace. Chats are searched on this device only."
      // At the top: the keyboard and the search field over it cover the lower half of the screen.
      style={styles.atTop}
    />
  ) : nothing ? (
    <EmptyState mark="small" title={`Nothing found for “${query}”`} body="Try another word from a chat's title or messages, or an agent's name or description." style={styles.atTop} />
  ) : (
    <View style={[styles.note, { paddingHorizontal: margin }]}>
      <Text variant="subheadline" tone="secondary" testID="search-no-chats">
        No chats found on this device.
      </Text>
    </View>
  );
  return (
    <ConversationList
      rows={chats}
      now={now}
      results={searching}
      resultsTitle={CHATS_GROUP}
      onOpen={onOpenChat}
      actions={actions}
      busyId={busyId}
      busyText={busyText}
      bottomInset={bottomInset}
      header={
        <>
          {header}
          {searching ? (
            <View style={[styles.note, { paddingHorizontal: margin }]}>
              <Text variant="footnote" tone="secondary" testID="search-device-note">
                {CHATS_ON_DEVICE_NOTE}
              </Text>
            </View>
          ) : null}
        </>
      }
      empty={empty}
      footer={searching && !nothing ? <AgentGroup agents={agents} status={agentStatus} projectId={projectId} onOpen={onOpenAgent} onRetry={onRetryAgents} /> : undefined}
    />
  );
}

/** The Marketplace group under the chats. Absent when the workspace does not offer the Marketplace. */
function AgentGroup({
  agents,
  status,
  projectId,
  onOpen,
  onRetry,
}: {
  agents: readonly PublicAgent[];
  status: AgentSearchStatus;
  projectId: ObjectId | null;
  onOpen: (agent: PublicAgent) => void;
  onRetry: () => void;
}) {
  const { colors, space } = useDesign();
  if (status === 'unavailable' || status === 'idle') return null;
  return (
    <View testID="search-agents">
      {status === 'loading' ? (
        <>
          <GroupTitle />
          <ActivityIndicator style={styles.loading} color={colors.accent} accessibilityLabel="Searching the Marketplace" />
        </>
      ) : status === 'error' ? (
        <>
          <GroupTitle />
          <View style={styles.error}>
            <Text variant="subheadline" tone="secondary">
              {"Couldn't search the Marketplace. Check your connection and try again."}
            </Text>
            <Button title="Try again" size="small" variant="tonal" onPress={onRetry} />
          </View>
        </>
      ) : agents.length === 0 ? (
        <>
          <GroupTitle />
          <Text variant="subheadline" tone="secondary" style={styles.error} testID="search-no-agents">
            No agents found in the Marketplace.
          </Text>
        </>
      ) : (
        <ListSection title={MARKETPLACE_GROUP} style={{ marginHorizontal: space.screenGutterCompact }}>
          {agents.map((agent) => (
            <ListRow
              key={String(agent.id)}
              testID={`search-agent-${agent.id}`}
              title={agent.name}
              subtitle={agent.description || null}
              leading={<AgentIcon name={agent.name} iconPath={agent.iconPath} projectId={projectId} size={40} />}
              footer={
                agent.category !== null || agent.tags.length > 0 ? (
                  <View style={styles.tags}>
                    <TagList category={agent.category} tags={agent.tags} limit={2} />
                  </View>
                ) : null
              }
              accessibilityLabel={agentCardLabel(agent)}
              accessibilityHint="Opens the agent's details"
              onPress={() => onOpen(agent)}
            />
          ))}
        </ListSection>
      )}
    </View>
  );
}

/** The group's title when it has no rows to carry it. */
function GroupTitle() {
  const { space } = useDesign();
  return (
    <Text heading variant="footnote" tone="secondary" style={[styles.title, { marginHorizontal: space.screenGutterCompact + 16 }]}>
      {MARKETPLACE_GROUP}
    </Text>
  );
}

const styles = StyleSheet.create({
  atTop: { justifyContent: 'flex-start' },
  note: { paddingTop: 4, paddingBottom: 12 },
  loading: { padding: 24 },
  error: { gap: 12, alignItems: 'flex-start', paddingHorizontal: 20, paddingBottom: 16 },
  tags: { paddingTop: 4 },
  title: { marginTop: 4, marginBottom: 4 },
});

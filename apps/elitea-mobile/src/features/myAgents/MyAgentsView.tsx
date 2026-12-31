import type { ReactElement } from 'react';
import { ActivityIndicator, ScrollView, StyleSheet, View, type RefreshControlProps } from 'react-native';

import type { ObjectId } from '@/api/ids';
import type { MyAgent } from '@/api/queries/myAgents';
import { useDesign } from '@/design/DesignProvider';
import { AgentIcon } from '@/features/discover/AgentIcon';
import { EmptyState, ListRow, ListSection, useLayoutMargin } from '@/ui';

export interface MyAgentsViewProps {
  agents: readonly MyAgent[];
  projectId: ObjectId | null;
  status: 'loading' | 'error' | 'ready';
  onOpen: (agent: MyAgent) => void;
  onRetry: () => void;
  /** Absent when this workspace cannot create agents from the app. */
  onCreate?: () => void;
  header?: ReactElement;
  refreshControl?: ReactElement<RefreshControlProps>;
  bottomInset?: number;
}

/**
 * Marketplace → My agents (docs/screens.md §6): the agents the person wrote in the active project,
 * the last changed first, as one inset-grouped section. A row opens the agent, where a chat starts
 * and its text is edited.
 */
export function MyAgentsView({ agents, projectId, status, onOpen, onRetry, onCreate, header, refreshControl, bottomInset = 0 }: MyAgentsViewProps) {
  const { colors } = useDesign();
  const margin = useLayoutMargin();
  return (
    <ScrollView
      testID="my-agents"
      contentInsetAdjustmentBehavior="automatic"
      style={{ backgroundColor: colors.background }}
      contentContainerStyle={{ paddingBottom: 32 + bottomInset }}
      refreshControl={refreshControl}>
      {header}
      {agents.length > 0 ? (
        <ListSection style={{ marginHorizontal: margin }}>
          {agents.map((agent) => (
            <ListRow
              key={agent.id}
              testID={`my-agent-${agent.id}`}
              title={agent.name}
              subtitle={agent.description || null}
              value={agent.published ? 'Published' : undefined}
              leading={<AgentIcon name={agent.name} iconPath={agent.iconPath} projectId={projectId} size={40} />}
              onPress={() => onOpen(agent)}
            />
          ))}
        </ListSection>
      ) : (
        <View style={styles.empty}>
          {status === 'loading' ? (
            <ActivityIndicator color={colors.accent} />
          ) : status === 'error' ? (
            <EmptyState mark="none" title="Couldn't load your agents" body="Check your connection and try again." action={{ title: 'Try again', onPress: onRetry }} />
          ) : (
            <EmptyState
              mark="small"
              title="No agents of yours yet"
              body={onCreate ? 'Describe what an agent should do; AI writes it and you review it.' : 'Agents you create in this project appear here.'}
              action={onCreate ? { title: 'New agent', onPress: onCreate } : undefined}
            />
          )}
        </View>
      )}
    </ScrollView>
  );
}

const styles = StyleSheet.create({ empty: { paddingTop: 40 } });

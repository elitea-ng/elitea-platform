import { router } from 'expo-router';
import { useState } from 'react';
import { ActivityIndicator, Pressable, SectionList, StyleSheet, TextInput, View } from 'react-native';

import { speaksContract } from '@/api/discovery';
import { useAgents } from '@/api/queries/agents';
import { useModels } from '@/api/queries/models';
import { useRecommendations } from '@/api/queries/recommendations';
import { useDesign } from '@/design/DesignProvider';
import { agentChoice, modelChoice, type Choice } from '@/features/chat/newChat/choice';
import { SuggestionStrip } from '@/features/chat/SuggestionStrip';
import { useWorkspaceInfo } from '@/state/workspaceInfo';
import type { ObjectId } from '@/api/ids';
import { Avatar, EmptyState, hitTarget, Icon, IconTile, ListRow, maxScale, ramp, sectionTitle, Text, uiPlatform, useLayoutMargin } from '@/ui';

/**
 * The list behind New chat's chip: search, suggested agents, agents, models, and "Create an agent"
 * below them. A pick goes back to the composer (nothing is created here).
 */
export function NewChatPicker({ projectId, onPick, onCancel }: { projectId: ObjectId; onPick: (choice: Choice) => void; onCancel: () => void }) {
  const { colors, radius } = useDesign();
  const margin = useLayoutMargin();
  const [search, setSearch] = useState('');
  const agents = useAgents(projectId, search);
  const models = useModels(projectId);
  // Suggested agents (client contract 1.3) on the empty list: no search typed.
  const workspace = useWorkspaceInfo();
  const suggested = useRecommendations(projectId, speaksContract(workspace?.discovery, 1, 3));
  // Create an agent (client contract 1.28, ADR-0037): the builder replaces this screen.
  const canCreateAgent = speaksContract(workspace?.discovery, 1, 28);

  const needle = search.trim().toLowerCase();
  const modelChoices = (models.data?.models ?? [])
    .filter((m) => needle === '' || m.displayName.toLowerCase().includes(needle) || m.name.toLowerCase().includes(needle))
    .map(modelChoice);
  const agentChoices = (agents.data ?? []).map((agent) => agentChoice(agent));
  const sections = [
    ...(agentChoices.length > 0 ? [{ title: 'Agents', data: agentChoices }] : []),
    ...(modelChoices.length > 0 ? [{ title: 'Chat with a model', data: modelChoices }] : []),
  ];
  const suggestions = needle === '' ? (suggested.data ?? []) : [];
  const loading = agents.isLoading || models.isLoading;
  const failed = agents.error && models.error;

  return (
    <View style={[styles.flex, { backgroundColor: colors.background }]}>
      <View style={[styles.top, { marginHorizontal: margin }]}>
        <View style={[styles.search, { backgroundColor: colors.surfaceSunken, borderColor: colors.separatorStrong, borderRadius: radius.md }]}>
          <Icon name="search" size={18} tone="secondary" />
          <TextInput
            value={search}
            onChangeText={setSearch}
            placeholder="Search agents and models"
            placeholderTextColor={colors.textTertiary}
            autoCorrect={false}
            autoCapitalize="none"
            clearButtonMode="while-editing"
            returnKeyType="search"
            accessibilityLabel="Search agents and models"
            maxFontSizeMultiplier={maxScale.body}
            style={[ramp.body, styles.flex, { color: colors.textPrimary, minHeight: hitTarget() }]}
          />
        </View>
        <Pressable accessibilityRole="button" accessibilityLabel="Cancel" onPress={onCancel} hitSlop={8} style={{ minHeight: hitTarget(), justifyContent: 'center' }}>
          <Text variant="body" tone="accent">
            Cancel
          </Text>
        </Pressable>
      </View>
      {loading && sections.length === 0 ? (
        <ActivityIndicator style={styles.loading} color={colors.accent} />
      ) : failed ? (
        <EmptyState
          mark="none"
          title="Couldn't load agents or models"
          body="Check your connection and try again."
          action={{
            title: 'Try again',
            onPress: () => {
              void agents.refetch();
              void models.refetch();
            },
          }}
        />
      ) : (
        <SectionList
          sections={sections}
          keyExtractor={(choice) => choice.key}
          keyboardShouldPersistTaps="handled"
          keyboardDismissMode="on-drag"
          stickySectionHeadersEnabled={false}
          contentContainerStyle={[styles.list, { paddingHorizontal: margin }]}
          ListHeaderComponent={
            suggestions.length > 0 ? (
              <View style={styles.suggested}>
                <Text heading variant="footnote" tone="secondary" emphasized style={styles.sectionHeader}>
                  Suggested
                </Text>
                <SuggestionStrip
                  inline
                  label="Suggested agents"
                  state={{ items: suggestions.map((agent) => ({ key: `suggested:${agent.id}`, title: agent.name, subtitle: agent.description || 'Agent', badge: null })) }}
                  onPick={(item) => {
                    const agent = suggestions.find((a) => `suggested:${a.id}` === item.key);
                    if (agent) onPick(agentChoice(agent, item.key));
                  }}
                />
              </View>
            ) : undefined
          }
          ListFooterComponent={
            canCreateAgent && needle === '' ? (
              <View style={[styles.cell, { backgroundColor: colors.surface, borderRadius: radius.listRow }]}>
                <ListRow
                  title="Create an agent"
                  subtitle="Describe it; AI writes it and you review it"
                  leading={<IconTile icon="sparkles" size={36} tone="accent" />}
                  onPress={() => router.replace('/agent-new')}
                  testID="new-create-agent"
                />
              </View>
            ) : undefined
          }
          ListEmptyComponent={
            needle !== '' ? (
              <EmptyState mark="small" title="No agents or models found" body={`Nothing matches “${search.trim()}”.`} />
            ) : (
              <EmptyState mark="small" title="No agents or models found" body="This project has no agents or models you can chat with yet." />
            )
          }
          renderSectionHeader={({ section }) => (
            <Text
              heading
              variant={uiPlatform === 'ios' ? 'footnote' : 'subheadline'}
              tone={uiPlatform === 'ios' ? 'secondary' : 'accent'}
              style={styles.sectionHeader}>
              {sectionTitle(section.title)}
            </Text>
          )}
          renderItem={({ item, index, section }) => {
            const title = item.kind === 'agent' ? item.agent.name : item.model.displayName;
            const subtitle =
              item.kind === 'agent'
                ? item.agent.description
                : item.model.isDefault
                  ? 'Default model'
                  : item.model.displayName !== item.model.name
                    ? item.model.name
                    : '';
            const first = index === 0;
            const last = index === section.data.length - 1;
            return (
              <View
                style={[
                  styles.cell,
                  { backgroundColor: colors.surface },
                  first ? { borderTopLeftRadius: radius.listRow, borderTopRightRadius: radius.listRow } : null,
                  last ? { borderBottomLeftRadius: radius.listRow, borderBottomRightRadius: radius.listRow, marginBottom: 20 } : null,
                ]}>
                {first ? null : <View style={[styles.divider, { backgroundColor: colors.separator }]} />}
                <ListRow
                  title={title}
                  subtitle={subtitle || null}
                  numberOfLines={1}
                  leading={item.kind === 'agent' ? <Avatar name={title} kind="agent" size={36} decorative /> : <IconTile icon="cpu" size={36} tone="secondary" />}
                  onPress={() => onPick(item)}
                />
              </View>
            );
          }}
        />
      )}
    </View>
  );
}

const styles = StyleSheet.create({
  flex: { flex: 1 },
  top: { flexDirection: 'row', alignItems: 'center', gap: 12, marginVertical: 12 },
  search: { flex: 1, flexDirection: 'row', alignItems: 'center', gap: 8, paddingHorizontal: 12, borderWidth: 1, borderCurve: 'continuous' },
  loading: { padding: 32, alignItems: 'center' },
  list: { paddingBottom: 32, flexGrow: 1 },
  sectionHeader: { paddingHorizontal: 16, paddingBottom: 6 },
  suggested: { paddingBottom: 20, gap: 6 },
  cell: { overflow: 'hidden', borderCurve: 'continuous' },
  divider: { height: StyleSheet.hairlineWidth, marginStart: 64 },
});

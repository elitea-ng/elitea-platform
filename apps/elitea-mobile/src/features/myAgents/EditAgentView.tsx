import { ScrollView, StyleSheet } from 'react-native';

import type { AgentText, EditableAgent } from '@/api/queries/myAgents';
import { useDesign } from '@/design/DesignProvider';
import { NAME_MAX_LENGTH } from '@elitea/client-core/limits';
import { Button, DESCRIPTION_MAX_LENGTH, exceedsLimit, Text, TextField } from '@/ui';

export interface EditAgentViewProps {
  value: AgentText;
  onChange: (next: AgentText) => void;
  /** Why the text cannot be changed here, or null. */
  lockedText: string | null;
  error: string | null;
  starting: boolean;
  /** Unsaved text: a chat would run the agent as saved, so it starts only after Save. */
  dirty: boolean;
  onStart: () => void;
}

export function isDirty(value: AgentText, saved: AgentText): boolean {
  return value.name !== saved.name || value.description !== saved.description || value.instructions !== saved.instructions;
}

export function canSaveAgent(value: AgentText, saved: AgentText): boolean {
  return isDirty(value, saved) && value.name.trim() !== '' && value.instructions.trim() !== '' && !exceedsLimit(value.name, NAME_MAX_LENGTH) && !exceedsLimit(value.description, DESCRIPTION_MAX_LENGTH);
}

/** Why an agent's text is read-only on the phone. */
export function lockedReason(readOnly: EditableAgent['readOnly'], allowed: boolean): string | null {
  if (readOnly === 'published') return 'This version is published, so its text can’t be changed. Edit a draft version on the web.';
  if (readOnly === 'installed') return 'This agent comes from the Marketplace, so its text can’t be changed.';
  if (readOnly === 'pipeline') return 'Pipelines are edited on the web.';
  return allowed ? null : 'You can use this agent, but you can’t change it in this project.';
}

/** One of my agents (docs/screens.md §6): Start chat, then its name, description and instructions. */
export function EditAgentView({ value, onChange, lockedText, error, starting, dirty, onStart }: EditAgentViewProps) {
  const { colors } = useDesign();
  const editable = lockedText === null;
  return (
    <ScrollView
      style={{ backgroundColor: colors.background }}
      contentContainerStyle={styles.content}
      contentInsetAdjustmentBehavior="automatic"
      automaticallyAdjustKeyboardInsets
      keyboardDismissMode="interactive"
      keyboardShouldPersistTaps="handled">
      {error ? (
        <Text accessibilityRole="alert" variant="callout" tone="danger">
          {error}
        </Text>
      ) : null}
      {lockedText ? (
        <Text variant="callout" tone="secondary">
          {lockedText}
        </Text>
      ) : null}
      <Button title="Start chat" icon="newChat" block loading={starting} disabled={dirty} accessibilityHint={dirty ? 'Save your changes first' : undefined} onPress={onStart} testID="my-agent-start" />
      <TextField label="Name" value={value.name} editable={editable} characterLimit={NAME_MAX_LENGTH} onChangeText={(name) => onChange({ ...value, name })} />
      <TextField label="Description" value={value.description} editable={editable} multiline characterLimit={DESCRIPTION_MAX_LENGTH} onChangeText={(description) => onChange({ ...value, description })} />
      <TextField
        label="Instructions"
        value={value.instructions}
        editable={editable}
        multiline
        scrollEnabled={false}
        onChangeText={(instructions) => onChange({ ...value, instructions })}
        note={editable ? 'The model, tools and starters are edited on the web.' : null}
      />
    </ScrollView>
  );
}

const styles = StyleSheet.create({ content: { padding: 16, paddingBottom: 40, gap: 16 } });

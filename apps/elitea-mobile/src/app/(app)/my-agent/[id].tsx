import { useQueryClient } from '@tanstack/react-query';
import { router, Stack, useLocalSearchParams, useNavigation, usePreventRemove } from 'expo-router';
import { useState } from 'react';
import { Alert } from 'react-native';

import { parseObjectId } from '@/api/ids';
import { startConversationWithAgent } from '@/api/queries/agents';
import { queryKeys } from '@/api/queries/keys';
import { AGENT_UPDATE_PERMISSION, AgentChangedError, saveAgentText, useEditableAgent, useRefreshAgents, type AgentText, type EditableAgent } from '@/api/queries/myAgents';
import { useHasProjectPermission } from '@/api/queries/permissions';
import { StatusScreen } from '@/components/StatusScreen';
import { canSaveAgent, EditAgentView, isDirty, lockedReason } from '@/features/myAgents/EditAgentView';
import { useSession } from '@/state/session';
import { Button } from '@/ui';

/** One of my agents: start a chat with it, or change its name, description and instructions. */
export default function MyAgentScreen() {
  const id = parseObjectId(useLocalSearchParams<{ id?: string }>().id);
  const projectId = useSession((s) => s.projectId);
  const allowed = useHasProjectPermission(projectId, AGENT_UPDATE_PERMISSION);
  const agent = useEditableAgent(projectId, id);
  const refresh = useRefreshAgents(projectId);
  const queries = useQueryClient();
  // What the server holds, and the text on screen; both start with the first answer.
  const [saved, setSaved] = useState<EditableAgent | null>(null);
  const [value, setValue] = useState<AgentText | null>(null);
  const [busy, setBusy] = useState<'save' | 'start' | null>(null);
  const [error, setError] = useState<string | null>(null);
  if (saved === null && agent.data) {
    setSaved(agent.data);
    setValue({ name: agent.data.name, description: agent.data.description, instructions: agent.data.instructions });
  }
  const dirty = saved !== null && value !== null && isDirty(value, saved);
  const navigation = useNavigation();
  usePreventRemove(dirty, ({ data }) => {
    Alert.alert('Discard your changes?', 'The agent stays as it was last saved.', [
      { text: 'Keep editing', style: 'cancel' },
      { text: 'Discard', style: 'destructive', onPress: () => navigation.dispatch(data.action) },
    ]);
  });

  if (id === null || projectId === null) return <StatusScreen title="This agent can't be opened" />;
  if (saved === null || value === null) {
    if (agent.error) {
      return (
        <StatusScreen title="Couldn't load the agent" body="Check your connection and try again.">
          <Button title="Try again" size="small" variant="tonal" onPress={() => void agent.refetch()} />
        </StatusScreen>
      );
    }
    return <StatusScreen busy title="Loading the agent" />;
  }

  const lockedText = lockedReason(saved.readOnly, allowed);
  const canSave = lockedText === null && busy === null && canSaveAgent(value, saved);

  const save = async () => {
    if (!canSave) return;
    setBusy('save');
    setError(null);
    try {
      await saveAgentText(projectId, id, saved, value);
      const next = { ...value, name: value.name.trim(), description: value.description.trim() };
      setSaved({ ...saved, ...next });
      setValue(next);
      void refresh();
    } catch (failure) {
      setError(
        failure instanceof AgentChangedError
          ? 'This agent was changed somewhere else, so nothing was saved. Copy your text, go back and open it again.'
          : "Couldn't save the agent. Check your connection and try again.",
      );
    } finally {
      setBusy(null);
    }
  };

  const start = async () => {
    if (busy !== null || dirty) return;
    setBusy('start');
    setError(null);
    try {
      const chat = await startConversationWithAgent(projectId, { id, name: saved.name, description: saved.description });
      void queries.invalidateQueries({ queryKey: queryKeys.conversations(projectId) });
      router.push({ pathname: '/c/[id]', params: { id: String(chat.id) } });
    } catch {
      setError("Couldn't start the chat. Check your connection and try again.");
    } finally {
      setBusy(null);
    }
  };

  return (
    <>
      <Stack.Screen
        options={{
          title: saved.name,
          headerRight: lockedText === null ? () => <Button title="Save" variant="plain" size="small" loading={busy === 'save'} disabled={!canSave} onPress={() => void save()} /> : undefined,
        }}
      />
      <EditAgentView
        value={value}
        // While a save is under way the text stays as it was sent.
        onChange={(next) => {
          if (busy !== 'save') setValue(next);
        }}
        lockedText={lockedText}
        error={error}
        starting={busy === 'start'}
        dirty={dirty}
        onStart={() => void start()}
      />
    </>
  );
}

import { useState } from 'react';
import { Alert } from 'react-native';
import { useKeyboardState } from 'react-native-keyboard-controller';

import { useAgentVersion } from '@/api/queries/agents';
import type { ObjectId } from '@/api/ids';
import { useAgentIconUri } from '@/features/chat/AssistantAvatar';
import { ActionMenu } from '@/features/chat/ActionMenu';
import { ChatEmptyState, MODEL_CHAT_SUGGESTIONS } from '@/features/chat/ChatEmptyState';
import { Composer } from '@/features/chat/Composer';
import { composerDrafts, draftKey } from '@/features/chat/composerDrafts';
import { chipLabel, type Choice } from '@/features/chat/newChat/choice';
import type { StartPlan } from '@/features/chat/newChat/useStartChat';
import { TargetChip } from '@/features/chat/TargetChip';
import { ThreadLayout } from '@/features/chat/ThreadLayout';
import { IconButton } from '@/ui';

/**
 * New chat's frame: the real thread layout, empty state, composer and target chip, with no
 * conversation behind them yet. Send and Attach hand what the user did to `onStart`; the chip asks
 * `onChoose` to open the list. The unsent text is kept under `draftKey(projectId, null)`.
 */
export function NewChatView({
  projectId,
  target,
  chosen,
  prefill,
  dictation,
  autoDictate,
  onChoose,
  onStart,
}: {
  projectId: ObjectId;
  /** What the first message goes to; null while the default model is not known. */
  target: Choice | null;
  /** The user's own choice (null: the project default). */
  chosen: Choice | null;
  prefill: string | null;
  dictation: boolean;
  autoDictate: boolean;
  onChoose: () => void;
  onStart: (plan: StartPlan) => Promise<string | null>;
}) {
  const keyboardUp = useKeyboardState((state) => state.isVisible);
  const [draft, setDraft] = useState<{ text: string; key: number } | null>(null);
  const [attachOpen, setAttachOpen] = useState(false);
  const agent = target?.kind === 'agent' ? target.agent : null;
  const version = useAgentVersion(agent ? projectId : null, agent?.id ?? null);
  const iconUri = useAgentIconUri(agent ? projectId : null, version.data?.iconPath ?? null);
  const key = draftKey(projectId, null);
  const label = chipLabel(chosen);
  const attach = (source: 'photos' | 'files') => {
    setAttachOpen(false);
    // Files are stored in a conversation, so Attach is the one action that makes it before Send.
    void onStart({ kind: 'attach', source, text: composerDrafts.get(key) ?? '' }).then((problem) => {
      if (problem !== null) Alert.alert("Couldn't start the chat", problem);
    });
  };
  return (
    <>
      <ThreadLayout
        renderTranscript={(composerHeight) => (
          <ChatEmptyState
            agentName={agent?.name ?? null}
            iconUri={iconUri}
            welcome={version.data?.welcomeMessage ?? null}
            suggestions={agent ? (version.data?.starters ?? []) : MODEL_CHAT_SUGGESTIONS}
            onSuggestion={(text) => setDraft((current) => ({ text, key: (current?.key ?? 0) + 1 }))}
            bottomInset={composerHeight}
            compact={keyboardUp}
          />
        )}
        composer={
          <Composer
            busy={false}
            placeholder={agent ? `Message ${agent.name}…` : 'Message'}
            initialText={prefill}
            draft={draft}
            unsentKey={key}
            dictation={dictation}
            autoDictate={autoDictate}
            autoFocus
            accessory={
              <TargetChip
                current={{ participantId: agent?.id ?? projectId, name: label, agentId: null, agentProjectId: null, versionId: null }}
                choices={[]}
                onChoose={() => {}}
                open={false}
                onOpenChange={(open) => open && onChoose()}
              />
            }
            leading={<IconButton icon="attach" variant="plain" size={36} accessibilityLabel="Attach files" onPress={() => setAttachOpen(true)} />}
            onSend={({ text }) => onStart({ kind: 'send', text })}
          />
        }
      />
      <ActionMenu
        visible={attachOpen}
        title="Attach"
        onClose={() => setAttachOpen(false)}
        items={[
          { key: 'photos', label: 'Photo library', icon: 'photoLibrary', onPress: () => attach('photos') },
          { key: 'files', label: 'Files', icon: 'document', onPress: () => attach('files') },
        ]}
      />
    </>
  );
}

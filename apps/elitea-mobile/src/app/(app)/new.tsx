import { router, Stack, useLocalSearchParams } from 'expo-router';
import { useState } from 'react';

import { StatusScreen } from '@/components/StatusScreen';
import { NewChatPicker } from '@/features/chat/newChat/NewChatPicker';
import { NewChatView } from '@/features/chat/newChat/NewChatView';
import { useNewChat } from '@/features/chat/newChat/useNewChat';
import { canDictateOnDevice } from '@/features/speech/dictation';
import { useSession } from '@/state/session';
import { Button } from '@/ui';
import type { ObjectId } from '@/api/ids';

/**
 * New chat: the text field with the keyboard ready, and a chip that names what the message goes
 * to ("Default model", or an agent or a model). The conversation is created by the first Send
 * (or by Attach, which needs one to store a file in) and never by opening or leaving this screen.
 *
 * Opened by Siri / Shortcuts / Home with `intent`, the id of an in-memory hand-over
 * (src/features/intents/intentHandoff.ts), never with the agent or the text as route params: a
 * URL any app can build starts nothing and types nothing. See `useNewChat`.
 */
export default function NewConversationScreen() {
  const projectId = useSession((s) => s.projectId);
  if (projectId === null) return <StatusScreen title="No project selected" />;
  return <NewChat projectId={projectId} />;
}

function NewChat({ projectId }: { projectId: ObjectId }) {
  const { intent } = useLocalSearchParams<{ intent?: string }>();
  const chat = useNewChat(projectId, intent);
  const [dictation] = useState(canDictateOnDevice);
  // One way out at a time, always in the bar: Back from the list, Cancel from New chat.
  const bar = (
    <Stack.Screen
      options={{
        title: chat.picking ? 'Agents and models' : 'New chat',
        headerLeft: () => <Button title={chat.picking ? 'Back' : 'Cancel'} variant="plain" size="small" onPress={chat.picking ? chat.cancel : () => router.back()} />,
      }}
    />
  );
  if (chat.picking) {
    return (
      <>
        {bar}
        <NewChatPicker projectId={projectId} onPick={chat.pick} />
      </>
    );
  }
  return (
    <>
      {bar}
      <NewChatView
        projectId={projectId}
        target={chat.target}
        chosen={chat.chosen}
        prefill={chat.prefill}
        dictation={dictation}
        autoDictate={chat.autoDictate && dictation}
        onChoose={chat.openList}
        onStart={chat.start}
      />
    </>
  );
}

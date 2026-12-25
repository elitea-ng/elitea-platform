import type { ComponentProps, ReactNode } from 'react';

import { NewChatInput } from '@/features/chat-input';
import { PlusChatButton, SendButton } from '@/widgets/chat';
import { LLMModelSelector } from '@/widgets/llm-model-selector';

const noop = (): void => undefined;

export const STORY_MODEL = { id: '00000001-0000-4000-8001-000000000000', name: 'claude-sonnet', display_name: 'Claude Sonnet' };

type InputProps = ComponentProps<typeof NewChatInput>;

const agentEditor: InputProps['agentEditor'] = {
  activeParticipant: undefined,
  activeParticipantDetails: undefined,
  onSelectVersion: noop,
  variables: [],
  onChangeVariables: noop,
};

const slots: InputProps['slots'] = {
  attachmentButton: <PlusChatButton />,
  modelSelector: <LLMModelSelector models={[STORY_MODEL]} selectedModel={STORY_MODEL} onSelectModel={noop} />,
  sendControl: ({ question, disabledSend, onSend }) => (
    <SendButton question={question} disabledSend={disabledSend} onSend={onSend} />
  ),
};

/**
 * The chat's own message input for a page story, with data as props. It asks
 * for a query client. `ready`: the person can type; while the conversation
 * loads, the input is off.
 */
export function StoryChatInput({ ready = true }: { readonly ready?: boolean }): ReactNode {
  return (
    <NewChatInput
      agentEditor={agentEditor}
      slots={slots}
      state={{ disabledInput: !ready, disabledSend: !ready }}
      content={{ placeholder: 'Type your message...' }}
    />
  );
}

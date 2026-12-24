/**
 * The chat composer block, split out of `ChatBox.tsx` (issue 1808) to keep the
 * composition root under the §3.5 file-length budget: the read-aloud player,
 * the A17 queue and steering notices, the mention popups, the host's context
 * indicator, "To:" and `NewChatInput` with its props. `ChatBox` renders it in
 * place of a read-only notice; its hook wiring is `useChatBoxComposer`.
 */
import { useCallback, useEffect } from 'react';
import type { ComponentRef, ReactNode, RefObject } from 'react';

import type { AttachmentButtonHandle, PlusChatButtonEntitySubmenus, PlusChatButtonInvite, VoiceButtonHandle } from '@/widgets/chat';
import { NewChatInput, type voiceHooks } from '@/features/chat-input';
import { t } from '@/shared/i18n';

import { buildAgentEditorProps, buildCreateHandlerProps, shouldDisableClearChat, type ChatBoxEditorCallbacks, type deriveChatBoxInputState } from './ChatBox.helpers';
import { switchToModel } from './switchToModel';
import { chatDraftKey, rememberConversationDraftIds } from './ChatBox.draft';
import { ChatBoxComposerQueue } from './ChatBoxComposerQueue';
import { ChatBoxFloorTarget } from './ChatBoxFloorTarget';
import { buildChatBoxAttachmentProps, buildChatBoxInputSlots } from './ChatBoxInputSlots';
import { buildChatBoxPopupsProps, ChatBoxPopups } from './ChatBoxPopups';
import { ChatBoxSteeringNotice, ChatBoxSteeringOffer } from './ChatBoxQueuedMessages';
import { ChatBoxStatusPill, chatStatusOf } from './ChatBoxStatusPill';
import { useChatBoxAttachmentFeedback } from './ChatBoxAttachmentFeedback';
import { useChatBoxSkillsMenu, type NewChatConversation } from './hooks/useChatBoxSkillsMenu';
import type { ChatBoxVoiceFeedback } from './ChatBoxVoiceFeedback';
import { ChatBoxVoicePlayer } from './ChatBoxVoicePlayer';
import type { useAddEntityParticipant } from './hooks/useAddEntityParticipant';
import type { ChatBoxComposerModel } from './hooks/useChatBoxComposer';
import type { useChatBoxData } from './hooks/useChatBoxData';
import type { useChatBoxInternalTools } from './hooks/useChatBoxInternalTools';
import type { useChatBoxModelSelection } from './hooks/useChatBoxModelSelection';
import type { useChatBoxParticipant } from './hooks/useChatBoxParticipant';
import type { useChatBoxState } from './hooks/useChatBoxState';
import { isPipelineParticipant, type ChatBoxUnattended } from './hooks/useChatBoxUnattended';
import { agentDisplayName } from './hooks/useChatBoxAgentMentions';
import { isApplicationParticipant } from './hooks/useChatBoxSend.helpers';
import { offeredModules } from './orchestratorModules';
import { useHeldEditorTestSend } from './hooks/useHeldEditorTestSend';
import type { ResolvedTarget } from './hooks/useResolvedTarget';
import type { ChatId, ProjectId } from '@elitea/client-core/ids';

type NewChatInputHandle = ComponentRef<typeof NewChatInput>;

interface ChatBoxComposerProps {
  readonly chatInputRef: RefObject<NewChatInputHandle | null>;
  readonly refs: {
    readonly attachmentButtonRef: RefObject<AttachmentButtonHandle | null>;
    readonly voiceButtonRef: RefObject<VoiceButtonHandle | null>;
  };
  readonly composer: ChatBoxComposerModel;
  readonly state: ReturnType<typeof useChatBoxState>;
  readonly data: ReturnType<typeof useChatBoxData>;
  readonly conversation: {
    readonly projectId: ProjectId | undefined;
    readonly projectIdString: string | undefined;
    readonly conversationId: ChatId | undefined;
    readonly pendingConversationId: ChatId | undefined;
    readonly conversationUuid: string | undefined;
    readonly conversationMeta: Readonly<Record<string, unknown>> | undefined;
    readonly conversationParticipants: unknown[] | undefined;
    readonly isAgentsPage: boolean | undefined;
    readonly editorTest: unknown;
    readonly messageCount: number;
    /** The reader: the run status shows on their own turns only (#3544). */
    readonly userId?: string | undefined;
    readonly isPipelineTarget?: boolean | undefined;
  };
  readonly participant: Pick<ReturnType<typeof useChatBoxParticipant>, 'participantForEditor' | 'agentEditorParticipantDetails' | 'normalisedParticipants'> & {
    readonly target: ResolvedTarget;
    readonly onChangeParticipant: (participant: unknown) => void;
    readonly onSelectVersion: (version: Parameters<NonNullable<ReturnType<typeof buildAgentEditorProps>['onSelectVersion']>>[0]) => Promise<unknown>;
    readonly entityActions: ReturnType<typeof useAddEntityParticipant>;
  };
  readonly inputState: ReturnType<typeof deriveChatBoxInputState> & {
    readonly isStreaming: boolean;
    readonly isStopping?: boolean | undefined;
    readonly areAttachmentsDisabled: boolean;
  };
  readonly media: {
    readonly readAloud: ReturnType<typeof voiceHooks.useReadAloud>;
    readonly voiceFeedback: ChatBoxVoiceFeedback;
  };
  readonly tools: {
    readonly internal: ReturnType<typeof useChatBoxInternalTools>;
    readonly model: ReturnType<typeof useChatBoxModelSelection>;
    readonly llmSettings: Readonly<Record<string, unknown>> | undefined;
    readonly onSetLLMSettings: ((settings: Readonly<Record<string, unknown>>) => void) | undefined;
    /** Clears a public agent's model choice (#3580); undefined for every other target. */
    readonly onResetLLMSettings?: (() => void) | undefined;
    readonly onEditLlmSettings: () => void;
    readonly unattended: ChatBoxUnattended;
    readonly orchestrator?: { readonly enabled: boolean; readonly onToggle: () => void } | undefined;
  };
  readonly extensions: {
    readonly contextIndicator: ReactNode;
    readonly editorCallbacks: ChatBoxEditorCallbacks | undefined;
    readonly entitySubmenus: PlusChatButtonEntitySubmenus | undefined;
    /** "Invite Users" in the "+" menu (issue 3708); absent when the chat cannot take an invite. */
    readonly invite?: PlusChatButtonInvite | undefined;
    /** Creates the conversation of a new chat for a "+" pick. */
    readonly newChat?: NewChatConversation | undefined;
  };
}

/** Whether the host asked to hold an Enter pressed while its test conversation is being set up (issue 3568). */
function holdsSendWhileStarting(editorTest: unknown): boolean {
  return (editorTest as { readonly holdSendWhileStarting?: unknown } | undefined)?.holdSendWhileStarting === true;
}

/** The kind of the turn's target for the run status: none for a chat with a model only. */
function statusEntity(isPipelineTarget: boolean | undefined, target: unknown): 'agent' | 'pipeline' | undefined {
  if (isPipelineTarget) return 'pipeline';
  return isApplicationParticipant(target) ? 'agent' : undefined;
}

/** Whether the first send or "+" pick still has to create the conversation: none is saved, and none is loading. */
function isNewChat({ conversationId, conversationUuid, pendingConversationId, isAgentsPage, editorTest }: ChatBoxComposerProps['conversation']): boolean {
  return [conversationId, conversationUuid, pendingConversationId].every((id) => id === undefined) && !isAgentsPage && !editorTest;
}

/** The empty field names the agent or pipeline that the next message goes to (issue 4063). */
function composerPlaceholder(target: unknown): string {
  const name = isApplicationParticipant(target) || isPipelineParticipant(target) ? agentDisplayName(target) : '';
  return name === '' ? t('widgets.chatBox.inputPlaceholder', 'Type your message...') : t('widgets.chatBox.replyPlaceholder', 'Reply to {{name}}…', { name });
}

export function ChatBoxComposer(props: ChatBoxComposerProps): ReactNode {
  const { chatInputRef, refs, composer, state, data, conversation, participant, inputState, media, tools, extensions } = props;
  const heldSend = useHeldEditorTestSend({
    enabled: holdsSendWhileStarting(conversation.editorTest),
    isReady: conversation.conversationId !== undefined,
    isStarting: inputState.isComposerLoading,
    disabledSend: inputState.disabledSend,
    input: chatInputRef,
    onNormalKeyDown: state.onNormalKeyDown,
  });
  const { mentions, queued, steering } = composer;
  const { readAloud, voiceFeedback } = media;
  const { isStreaming, isStopping = false, areAttachmentsDisabled, isInputLoading } = inputState;
  const { projectId, conversationId, isAgentsPage } = conversation;
  const { participantForEditor, entityActions } = participant;
  const attachmentFeedback = useChatBoxAttachmentFeedback();
  const skillsMenu = useChatBoxSkillsMenu(state.skill, attachmentFeedback.onError, { projectId: conversation.projectIdString, newChat: isNewChat(conversation) ? extensions.newChat : undefined });
  const { conversationUuid, editorTest } = conversation;
  const orchestrator = isApplicationParticipant(participant.target.participant) ? undefined : tools.orchestrator;
  useEffect(() => {
    rememberConversationDraftIds({ projectId, conversationId, conversationUuid, scratch: [isAgentsPage, editorTest] });
  }, [projectId, conversationId, conversationUuid, isAgentsPage, editorTest]);
  const onInputChange = mentions.onInputChange;
  const { onEdit } = heldSend;
  // An edit releases a held first send (issue 3568): only the text Enter was pressed on is ever sent.
  const onEditInput = useCallback((value: string) => {
    onEdit();
    onInputChange(value);
  }, [onEdit, onInputChange]);
  return (
    <>
      <ChatBoxVoicePlayer showPlayer={readAloud.showPlayer} voicePlayerProps={readAloud.voicePlayerProps} />
      <ChatBoxComposerQueue queue={queued} steering={steering} conversationKey={composer.queueKey} isStreaming={isStreaming} onInterrupt={composer.stopGeneration} input={chatInputRef} />
      <ChatBoxSteeringNotice notice={steering.notice} onDismiss={steering.dismissNotice} />
      <ChatBoxSteeringOffer offer={steering.offer} onSend={steering.acceptOffer} onDismiss={steering.dismissOffer} />
      <ChatBoxPopups
        {...buildChatBoxPopupsProps({
          state,
          onChangeParticipant: participant.onChangeParticipant,
          existingParticipants: conversation.conversationParticipants ?? [],
          projectId: conversation.projectIdString,
          onSelectUser: mentions.handleSelectUserMention,
          onSelectTool: mentions.handleSelectSkillTool,
          onAddParticipant: entityActions.onSelectParticipant,
          mentions,
        })}
      />
      {extensions.contextIndicator}
      <ChatBoxFloorTarget
        agents={mentions.addressableAgents}
        meta={conversation.conversationMeta}
        target={participant.target}
        participants={conversation.conversationParticipants}
        onSelect={participant.onChangeParticipant}
        onAddress={mentions.handleAddressAgent}
      />
      <ChatBoxStatusPill status={chatStatusOf(data.messageList.messages, { userId: conversation.userId, entity: statusEntity(conversation.isPipelineTarget, participant.target.participant) })} />
      <NewChatInput
        ref={chatInputRef}
        conversationId={conversationId !== undefined ? String(conversationId) : undefined}
        state={{ isLoading: inputState.isComposerLoading, disabledInput: inputState.isDraftInputBusy, isStreaming, isStopping, disabledSend: inputState.disabledSend, isCreatingConversation: data.lifecycle.isCreating, allowSendWhileStreaming: true }}
        content={{ placeholder: composerPlaceholder(isAgentsPage ? undefined : participant.target.participant), clearInputAfterSubmit: true, slashHighlights: mentions.highlightRanges, argumentHintFor: mentions.skillArgumentHintFor, draftKey: chatDraftKey({ projectId, conversationId, pendingConversationId: conversation.pendingConversationId, scratch: [isAgentsPage, conversation.editorTest] }) }}
        callbacks={{ onSend: steering.onSend, onStopGeneration: composer.stopTurn, onNormalKeyDown: heldSend.onNormalKeyDown, onInputChange: onEditInput }}
        agentEditor={buildAgentEditorProps({
          participantForEditor,
          activeParticipantDetails: participant.agentEditorParticipantDetails,
          isAgentsPage,
          selectSavedOrDefaultModel: switchToModel(participant.onChangeParticipant, data.selectSavedOrDefaultModel),
          onShowParticipantsList: () => state.setShowRecommendationList(!state.showRecommendationList),
          onSelectVersion: (version) => {
            void participant.onSelectVersion(version);
          },
          editorCallbacks: extensions.editorCallbacks,
          onEditLlmSettings: tools.onEditLlmSettings,
        })}
        attachments={buildChatBoxAttachmentProps(data.attachments, areAttachmentsDisabled)}
        mentions={{ users: state.users, onMentionChange: mentions.handleMentionChange }}
        voice={{ isSpeakingMode: state.isSpeakingMode, onSpeakingModeToggle: () => state.setIsSpeakingMode(!state.isSpeakingMode), isTTSPlaying: readAloud.isPlaying, isRecording: voiceFeedback.isRecording, onError: voiceFeedback.onError }}
        slots={buildChatBoxInputSlots({
          attachments: { attachments: data.attachments.state.attachments, onAttachFiles: data.attachments.state.onAttachFiles, disabled: areAttachmentsDisabled, onError: attachmentFeedback.onError },
          internalTools: { disabled: isInputLoading, tools: offeredModules(tools.internal.internalToolsButtonTools, orchestrator?.enabled === true), onToolChange: tools.internal.handleInternalToolChange, projectId: conversation.projectIdString },
          model: { llmSettings: tools.llmSettings, onSetLLMSettings: tools.onSetLLMSettings, onResetLLMSettings: tools.onResetLLMSettings, selectedModel: tools.model.selectedLlmModel, onSelectModel: tools.model.handleSelectModel, models: tools.model.modelsList, shown: !participantForEditor },
          ...(orchestrator !== undefined ? { orchestrator: { ...orchestrator, disabled: isInputLoading } } : {}),
          clearChat: { disabled: shouldDisableClearChat(isStreaming, conversation.messageCount), onClear: composer.actions.handleClear },
          refs: { attachmentButtonRef: refs.attachmentButtonRef, voiceButtonRef: refs.voiceButtonRef, voiceInputRef: chatInputRef },
          voice: readAloud.voicePlayerProps,
          voiceInput: { onRecordingChange: voiceFeedback.onRecordingChange, onError: voiceFeedback.onError },
          isAgentsPage: !!isAgentsPage,
          participants: participant.normalisedParticipants,
          runToCompletion: { unattended: tools.unattended, disabled: isInputLoading },
          entitySubmenus: { ...extensions.entitySubmenus, onSelectParticipant: entityActions.onSelectParticipant, getParticipantMenuState: entityActions.getParticipantMenuState, invite: extensions.invite },
          ...buildCreateHandlerProps(extensions.editorCallbacks),
          skills: skillsMenu,
        })}
        refs={refs}
      />
      {attachmentFeedback.alert}
    </>
  );
}

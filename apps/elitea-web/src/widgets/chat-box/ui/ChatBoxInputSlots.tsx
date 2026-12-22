/**
 * Split out of `ChatBox.tsx` to stay under the file-length/complexity
 * budgets (§3.5) — `NewChatInput`'s `slots`/`refs` prop bundles (send
 * control, highlight overlay, attachment button, internal-tools-config
 * button, voice button, LLM model selector), grouped into option objects
 * the same way `ChatBoxPopups` groups its own props.
 *
 * `sendControl`/`highlightOverlay`/the attachment+voice imperative refs
 * were a disclosed open gap (see `NewChatInput.types.ts`'s module doc) —
 * this is that composition-root wiring landing. `SendButton`'s own props
 * are a strict subset of `UserInputSendControlSlotProps` (it doesn't
 * consume `config`), so the slot function just forwards the rest;
 * `HighlightedText`'s `{text, ranges}` match `UserInputHighlightOverlaySlotProps`
 * exactly.
 */
import type { ComponentProps, ReactNode, RefObject } from 'react';

import { Box } from '@mui/material';
import { AttachmentButton, ChatInternalToolsConfigButton, ClearChatButton, PlusChatButton, SendButton, VoiceButton } from '@/widgets/chat';
import type { AttachmentButtonHandle, PlusChatButtonEntitySubmenus, PlusChatButtonSkills, VoiceButtonHandle, VoiceButtonInputHandle } from '@/widgets/chat';
import { FileList, HighlightedText } from '@/features/chat-messages';
import { NewChatInput, VoiceControlButton } from '@/features/chat-input';
import { LLMModelSelector, OrchestratorModeBadge } from '@/widgets/llm-model-selector';
import { RunToCompletionControl } from '@/features/unattended';
import { t } from '@/shared/i18n';

import { optField } from './ChatBox.helpers';
import { ChatBoxComposerTools } from './ChatBoxComposerTools';
import type { ChatBoxUnattended } from './hooks/useChatBoxUnattended';

/** The desktop build's composer row (a literal MODE test: the web keeps its look) — see `nativeSlots`. */
const NATIVE = import.meta.env.MODE === 'desktop';

/** `NewChatInputSlots`/its two slot-prop types stay unexported from `features/chat-input`'s barrel (same convention as `NewChatInputHandle`/`NewChatInputProps`) — derived the same way. */
type NewChatInputSlotsType = NonNullable<ComponentProps<typeof NewChatInput>['slots']>;
type SendControlSlotProps = Parameters<NonNullable<NewChatInputSlotsType['sendControl']>>[0];
type HighlightOverlaySlotProps = Parameters<NonNullable<NewChatInputSlotsType['highlightOverlay']>>[0];
type AttachmentListSlotProps = Parameters<NonNullable<NewChatInputSlotsType['attachmentList']>>[0];

type LLMSettingsValues = NonNullable<ComponentProps<typeof LLMModelSelector>['llmSettings']>;
type LLMModelListItem = NonNullable<ComponentProps<typeof LLMModelSelector>['models']>[number];
type InternalToolItem = NonNullable<ComponentProps<typeof ChatInternalToolsConfigButton>['tools']>[number];
/** `voiceHooks.useReadAloud()`'s unexported `VoicePlayerProps` — same `ComponentProps`-derivation convention as the other slot-prop types in this file (see `features/chat-input/index.ts`'s own doc comment for why that type stays intra-slice). */
type VoiceControlProps = ComponentProps<typeof VoiceControlButton>;

interface ChatBoxInputSlotsAttachments {
  readonly attachments: ComponentProps<typeof AttachmentButton>['attachments'] | undefined;
  readonly onAttachFiles: ComponentProps<typeof AttachmentButton>['onAttachFiles'] | undefined;
  /**
   * A17 (ELITEA-2867): attachments are refused for the whole of an open run.
   * `disableAttachments` is the one switch that covers every way in — the "+"
   * menu's own Attach Files row, the bare paperclip, AND the drop/paste bridge,
   * which delivers files through `attachmentButtonRef.current.onDrop(...)` and
   * is gated on the same flag inside `AttachmentButton`. Gating only the button
   * would leave drag-and-drop and Ctrl+V attaching to a turn already in flight.
   */
  readonly disabled: boolean;
  /**
   * Issue 3561: the message for a refused file (wrong type, too large, over a
   * count) from every way in: the "+" menu, the paperclip, drop and paste.
   * Absent, `AttachmentButton` drops the message and the file vanishes
   * without a word.
   */
  readonly onError?: ((message: string) => void) | undefined;
}

interface ChatBoxInputSlotsInternalTools {
  readonly disabled: boolean;
  readonly tools: readonly InternalToolItem[];
  readonly onToolChange: ComponentProps<typeof ChatInternalToolsConfigButton>['onToolChange'] | undefined;
  readonly projectId?: string | undefined;
}

interface ChatBoxInputSlotsModel {
  readonly llmSettings: LLMSettingsValues | undefined;
  readonly onSetLLMSettings: ((settings: Readonly<Record<string, unknown>>) => void) | undefined;
  /** "Reset to defaults" in the model settings dialog: a public agent's choice is cleared (#3580). */
  readonly onResetLLMSettings?: (() => void) | undefined;
  readonly selectedModel: ComponentProps<typeof LLMModelSelector>['selectedModel'];
  readonly onSelectModel: ComponentProps<typeof LLMModelSelector>['onSelectModel'];
  readonly models: readonly LLMModelListItem[];
  /** The web footer's own rule for its selector (no active participant); the desktop's picker and "Model settings…" follow it. Default shown. */
  readonly shown?: boolean;
}

/**
 * The conversation-surface "clear the history" control (gap G1).
 *
 * The mechanism behind it was complete and unreachable: `ChatBox` exposes
 * `onClear` on its imperative handle, `useChatBoxActions.handleClear` opens
 * the delete-all confirmation, `useDeleteMessageAlert`'s `ALL_MESSAGES`
 * sentinel routes the confirm to `clearChat`, and `clearChat` issues
 * `DELETE /elitea_core/messages/prompt_lib/{projectId}/{conversationId}`.
 * The ONLY caller was the pipeline editor's test-chat panel, which reaches
 * the handle through a ref. On `/chat` nothing called it, so a user could
 * empty a conversation only by deleting one message at a time or deleting
 * the conversation itself. Both halves were correct; the composition was
 * missing.
 *
 * `disabled` reproduces the baseline's own `shouldDisableClear`
 * (`!chat_history.length || isStreaming`): there is nothing to clear in an
 * empty transcript, and clearing mid-turn would delete rows the running turn
 * is still writing.
 */
interface ChatBoxInputSlotsClearChat {
  readonly disabled: boolean;
  readonly onClear: () => void;
}

/**
 * `VoiceButton`'s two feedback callbacks (#932/#934) — see
 * `ChatBoxVoiceFeedback.tsx` for what the chat surface does with them. They
 * used to be `onRecordingChange={() => {}}` and no `onError` at all.
 */
interface ChatBoxInputSlotsVoiceInput {
  readonly onRecordingChange: (isRecording: boolean) => void;
  readonly onError: (message: string) => void;
}

interface ChatBoxInputSlotsRefs {
  readonly attachmentButtonRef: RefObject<AttachmentButtonHandle | null>;
  readonly voiceButtonRef: RefObject<VoiceButtonHandle | null>;
  readonly voiceInputRef: RefObject<VoiceButtonInputHandle | null>;
}

export interface ChatBoxInputSlotsProps {
  readonly attachments: ChatBoxInputSlotsAttachments;
  readonly internalTools: ChatBoxInputSlotsInternalTools;
  readonly model: ChatBoxInputSlotsModel;
  readonly clearChat: ChatBoxInputSlotsClearChat;
  readonly refs: ChatBoxInputSlotsRefs;
  /**
   * `voiceHooks.useReadAloud()`'s `voicePlayerProps` (A9, ELITEA-1312/1313/
   * 1315) — spread directly onto `VoiceControlButton`, the gear-icon control
   * that opens `VoiceConfigDialog` beside the composer's mic button. See
   * that component's own module doc for the "PUBLIC SLOT"/coordination
   * contract this wiring fulfils — it had no render site until this pass.
   */
  readonly voice: VoiceControlProps;
  readonly voiceInput: ChatBoxInputSlotsVoiceInput;
  /**
   * The baseline's `fromTheChat` — true on the chat surface, false when the
   * ChatBox is embedded in the agents page. It selects WHICH left-hand
   * control the footer gets: the "+" menu, or a bare paperclip.
   */
  readonly isAgentsPage: boolean;
  /** Real agent/pipeline/toolkit/MCP lists for the "+" menu's submenus, from `processes/chat`. */
  readonly entitySubmenus: PlusChatButtonEntitySubmenus | undefined;
  /** Participants list the "+" menu's Agents submenu picks from. */
  readonly participants: readonly unknown[] | undefined;
  /** "Create new" in the "+" menu's Agents/Pipelines/Toolkits submenus (issue #867) — `undefined` on the agents-page surface, which renders no "+" menu at all. */
  readonly onCreateAgent?: (() => void) | undefined;
  readonly onCreatePipeline?: (() => void) | undefined;
  readonly onCreateToolkit?: ((isMcp?: boolean) => void) | undefined;
  /** The "+" menu's Skills submenu (ADR-0050 amendment 3, decision 9): a pick pins the skill to the conversation. Absent: no row. */
  readonly skills?: PlusChatButtonSkills | undefined;
  /** The desktop composer row; defaults to the build (`NATIVE`), a test sets it. */
  readonly native?: boolean;
  /** "Run to completion" (ADR-0045), on by default; it sits after the voice controls, before Send. None when it is not offered. */
  readonly runToCompletion?: { readonly unattended: ChatBoxUnattended; readonly disabled: boolean } | undefined;
  /** Option A Orchestrator indicator & toggle beside the model selector on unpinned chat turns. */
  readonly orchestrator?: { readonly enabled: boolean; readonly onToggle: () => void; readonly disabled?: boolean } | undefined;
}

export interface ChatBoxInputSlotsResult {
  readonly sendControl: (props: SendControlSlotProps) => ReactNode;
  readonly highlightOverlay: (props: HighlightOverlaySlotProps) => ReactNode;
  /** The staged-file chips above the text area — `UserInput` invokes it only when a file is staged. */
  readonly attachmentList: (props: AttachmentListSlotProps) => ReactNode;
  readonly attachmentButton: ReactNode;
  /** `undefined` on the chat surface — the "+" menu owns the modules there. */
  readonly internalToolsConfig: ReactNode;
  /** `undefined` on the agent/pipeline editor surface, which renders its own. */
  readonly clearChat: ReactNode;
  readonly voiceButton: ReactNode;
  readonly modelSelector: ReactNode;
}

/**
 * The composer's `attachments` PROP bundle — the staged files it shows, as
 * opposed to the slot that draws them.
 *
 * Its own function, and in this file rather than at the call site, for the
 * reason the whole file exists: `ChatBox.tsx` sits on the §3.5 400-line
 * ceiling. It is also where the defect was. `ChatBox` held the attachment
 * state, handed it to the "+" menu (whose capacity counter ticked down) and to
 * the send path (which uploaded it), and passed NO `attachments` prop to
 * `NewChatInput` — so `resolveAttachments` defaulted `items` to `[]` and the
 * composer showed a picked file to nobody. `isUploading`/`uploadProgress` were
 * missing the same way, which is what left `UploadProgressIndicator`'s
 * determinate variant unreachable.
 */
export function buildChatBoxAttachmentProps(attachments: {
  readonly state: { readonly attachments: readonly File[]; readonly onAttachFiles: (files: readonly File[]) => void; readonly onDeleteAttachment: (index: number) => void };
  readonly upload: { readonly isUploading: boolean; readonly uploadProgress: number };
}, disabled = false): NonNullable<ComponentProps<typeof NewChatInput>['attachments']> {
  return {
    items: attachments.state.attachments,
    onAttachFiles: attachments.state.onAttachFiles,
    onDeleteAttachment: attachments.state.onDeleteAttachment,
    isUploading: attachments.upload.isUploading,
    uploadProgress: attachments.upload.uploadProgress,
    // A17: `NewChatInput`'s drop/paste bridge reads THIS flag
    // (`useNewChatInputAttachmentBridge`), so a run in flight blocks both.
    disabled,
  };
}

/** `sendControl`'s props depend on its own per-invocation callback argument, so (unlike the other slot props below) they can't be precomputed eagerly — this stays a plain, non-JSX helper (same reasoning as this file's other prop builders: no JSXElement ancestor, so `optField`'s string-literal keys aren't parsed as JSX-nested literals by the `i18next/no-literal-string` gate). */
function buildSendButtonProps(props: SendControlSlotProps) {
  return {
    isSpeakingMode: props.isSpeakingMode,
    // #932: the mic/wave control's own gate, distinct from `disabledSend`.
    isRecording: props.isRecording,
    question: props.question,
    disabledSend: props.disabledSend,
    onSend: props.onSend,
    ...optField('onEnterSpeakingMode', props.onEnterSpeakingMode),
    ...optField('onExitSpeakingMode', props.onExitSpeakingMode),
    ...optField('tooltipOfSendButton', props.tooltipOfSendButton),
  };
}

/** "Run to completion" (ADR-0045) for the toolbar, or nothing when it does not show. */
function runToCompletionNode(binding: ChatBoxInputSlotsProps['runToCompletion']): ReactNode {
  if (binding === undefined || !binding.unattended.shown) return null;
  const run = binding.unattended;
  return (
    <RunToCompletionControl
      value={run.choice}
      onChange={run.setChoice}
      scope="cloud"
      sensitiveTools={run.sensitiveTools}
      disabled={binding.disabled}
      testId="chat-run-to-completion"
    />
  );
}

/** Option A Orchestrator indicator placed beside the model picker when unpinned on chat pages. */
function renderModelSelectorSlot(
  modelSelectorProps: ComponentProps<typeof LLMModelSelector>,
  isAgentsPage: boolean,
  orchestrator: ChatBoxInputSlotsProps['orchestrator'],
): ReactNode {
  if (isAgentsPage || orchestrator === undefined) {
    return <LLMModelSelector {...modelSelectorProps} />;
  }
  return (
    <Box sx={{ display: 'inline-flex', alignItems: 'center', gap: 0.5, minWidth: 0, maxWidth: '100%' }}>
      <OrchestratorModeBadge enabled={orchestrator.enabled} onToggle={orchestrator.onToggle} disabled={orchestrator.disabled} />
      <LLMModelSelector {...modelSelectorProps} />
    </Box>
  );
}

/** Builds `NewChatInput`'s `slots` prop bundle — a function (not a component) so its return type slots directly into `NewChatInput`'s `slots` prop without an extra wrapper element. Prop objects are built as local consts (not inline `{...optField(...)}` spreads) so their `optField`-derived string keys aren't parsed as JSX-nested literals by the `i18next/no-literal-string` gate. */
export function buildChatBoxInputSlots({
  attachments,
  internalTools,
  model,
  clearChat,
  refs,
  isAgentsPage,
  entitySubmenus,
  participants,
  onCreateAgent,
  onCreatePipeline,
  onCreateToolkit,
  skills,
  voice,
  voiceInput,
  native = NATIVE,
  runToCompletion,
  orchestrator,
}: ChatBoxInputSlotsProps): ChatBoxInputSlotsResult {
  const runControl = runToCompletionNode(runToCompletion);
  const attachmentButtonProps = {
    disableAttachments: attachments.disabled,
    ...optField('attachments', attachments.attachments),
    ...optField('onAttachFiles', attachments.onAttachFiles),
    ...optField('onError', attachments.onError),
  };
  const internalToolsConfigProps = {
    disabled: internalTools.disabled,
    tools: [...internalTools.tools],
    ...optField('onToolChange', internalTools.onToolChange),
  };
  const modelSelectorProps = {
    ...optField('llmSettings', model.llmSettings),
    ...optField('onSetLLMSettings', model.onSetLLMSettings ? (settings: LLMSettingsValues) => model.onSetLLMSettings?.(settings as Readonly<Record<string, unknown>>) : undefined),
    ...optField('onResetToDefaults', model.onResetLLMSettings),
    ...optField('selectedModel', model.selectedModel),
    ...optField('onSelectModel', model.onSelectModel),
    models: [...model.models],
    showStepsLimit: true,
  };
  // `ChatInternalToolsConfigButton` and `PlusChatButton` take the same data in
  // two different shapes — a `{key,label,enabled}` list plus
  // `(key, enabled)`, versus enabled NAMES plus `({key, value})`. `key` here
  // IS the tool's `name` (`useChatBoxInternalTools` builds it from
  // `tool.name`), so the translation is shape-only, not a re-keying.
  const onToolChange = internalTools.onToolChange;
  const clearChatProps = {
    disabled: clearChat.disabled,
    onClear: clearChat.onClear,
    label: t('widgets.chatBox.clearHistoryLabel', 'Clear the chat history'),
    testId: 'chat-clear-history',
  };
  const plusButtonProps = {
    ...attachmentButtonProps,
    // The drop/paste bridge (`useNewChatInputAttachmentBridge`) delivers files
    // through `refs.attachmentButtonRef.current.onDrop(...)` and silently
    // no-ops while `current` is null — so on the chat surface the ref must
    // reach `PlusChatButton`'s hidden always-mounted `AttachmentButton`
    // (baseline `NewChatInput.jsx:240-241`), exactly as the agents-page branch
    // below attaches it to the bare paperclip.
    attachmentButtonRef: refs.attachmentButtonRef,
    ...optField(
      'onInternalToolsConfigChange',
      onToolChange ? ({ key, value }: { key: string; value: boolean }) => { onToolChange(key, value); } : undefined,
    ),
    internal_tools: internalTools.tools.filter((tool) => tool.enabled).map((tool) => tool.key),
    offeredModules: internalTools.tools.map((tool) => tool.key),
    ...optField('projectId', internalTools.projectId), ...optField('entitySubmenus', entitySubmenus),
    ...optField('participants', participants ? [...participants] : undefined),
    ...optField('onCreateAgent', onCreateAgent),
    ...optField('onCreatePipeline', onCreatePipeline), ...optField('onCreateToolkit', onCreateToolkit),
    ...optField('skills', skills),
  };
  const webSlots: ChatBoxInputSlotsResult = {
    sendControl: (props: SendControlSlotProps) => <SendButton {...buildSendButtonProps(props)} />,
    highlightOverlay: (props: HighlightOverlaySlotProps) => <HighlightedText text={props.text} ranges={props.ranges} />,
    // The chips for the files staged on the next message. `UserInput` calls
    // this slot only when there IS at least one staged file, so the empty
    // case needs no branch here (`renderAttachmentList`).
    attachmentList: (props: AttachmentListSlotProps) => (
      <FileList
        attachments={props.attachments}
        onDeleteAttachment={props.onDeleteAttachment}
        disabled={props.disabled}
      />
    ),
    // Baseline `NewChatInput.jsx:239-274`: on the chat surface the "+" menu IS
    // the left-hand control and it SUBSUMES both the paperclip and the
    // internal-tools gear (its own "Attach Files" row and "Modules" submenu).
    // Rendering all three side by side — which is what this file did, because
    // nothing ever mounted `PlusChatButton` — gave the composer two buttons
    // where the product has one, and left the entity submenus (agents,
    // pipelines, toolkits, MCPs) unreachable from the chat entirely.
    attachmentButton: isAgentsPage
      ? <AttachmentButton ref={refs.attachmentButtonRef} {...attachmentButtonProps} />
      : <PlusChatButton {...plusButtonProps} />,
    // `undefined` on the chat surface: `NewChatInputFooterContent` gates this
    // slot on `!isAgentsPage`, so returning the gear here would render it
    // BESIDE the "+" that already contains it. The composition root is what
    // withholds it, exactly as that component's own doc comment specifies.
    internalToolsConfig: isAgentsPage ? <ChatInternalToolsConfigButton {...internalToolsConfigProps} /> : undefined,
    // Withheld for the same kind of reason: the agent/pipeline editor surface already renders a clear
    // control of its own beside the panel (`features/pipelines/ui/
    // ChatPanel.tsx`'s `renderClearChatButton`), so supplying one here would
    // put two on the same screen.
    clearChat: isAgentsPage ? undefined : <ClearChatButton {...clearChatProps} />,
    // Mic (ASR dictation) + gear (TTS `VoiceConfigDialog`) side by side —
    // two independent voice controls sharing one footer slot (A9).
    voiceButton: (
      <>
        {/* `projectId` selects server dictation when the project has a transcription model; it was never passed, so the mic only ever used the browser engine. */}
        <VoiceButton ref={refs.voiceButtonRef} inputRef={refs.voiceInputRef} disabled={false} onRecordingChange={voiceInput.onRecordingChange} onError={voiceInput.onError} projectId={voice.projectId} />
        <VoiceControlButton {...voice} />
        {runControl}
      </>
    ),
    modelSelector: renderModelSelectorSlot(modelSelectorProps, isAgentsPage, orchestrator),
  };
  const composerToolsProps = {
    model: { ...model, shown: model.shown ?? true },
    clearChat,
    voice,
    ...optField('orchestrator', orchestrator),
  };
  // The desktop's chat row: [+] [model ⌄] [⋯] … [mic] [send]. The agents
  // page keeps the web's controls (its own clear and model controls sit
  // beside the panel). The model picker and ⋯ ride in `clearChat`, the
  // leading group's last slot, so the model sits between "+" and "⋯".
  if (!native || isAgentsPage) return webSlots;
  return {
    ...webSlots,
    sendControl: (props: SendControlSlotProps) => <SendButton {...buildSendButtonProps(props)} native />,
    attachmentButton: <PlusChatButton {...plusButtonProps} native />,
    clearChat: <ChatBoxComposerTools {...composerToolsProps} />,
    voiceButton: (
      <>
        <VoiceButton ref={refs.voiceButtonRef} inputRef={refs.voiceInputRef} disabled={false} onRecordingChange={voiceInput.onRecordingChange} onError={voiceInput.onError} projectId={voice.projectId} native />
        {runControl}
      </>
    ),
    modelSelector: undefined,
  };
}

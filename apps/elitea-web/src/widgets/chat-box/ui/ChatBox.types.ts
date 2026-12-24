import type { EditorTestRun } from '@/shared/api/generated/model';
import type { Dispatch, ReactNode, Ref, SetStateAction } from 'react';
import type { PlusChatButtonEntitySubmenus } from '@/widgets/chat';
import type { ChatBoxEditorCallbacks } from './ChatBox.helpers';
import type { ChatBoxAgentEventSink, ChatBoxConversationProp } from './ChatBox.props';
import type { ConversationStarter } from './hooks/useChatBoxState';
import type { ProjectId } from '@elitea/client-core/ids';

/**
 * `ChatBox`'s imperative handle type — its own file purely to stay under the
 * §3.5 400-line file budget on both `ChatBox.tsx` and `ChatBox.helpers.ts`
 * (both already near the limit once `editorCallbacks`/`participant`
 * bundling landed).
 */

/**
 * @public Imperative handle proxied from `ChatBox` to whatever host mounts it
 * (baseline: `ChatPanel.jsx`'s `ref.stopAll`/`ref.onClear` — see
 * `features/pipelines`'s `ChatBoxSlotHandle`).
 *
 * `ChatBox` exposes this on its own `ref` PROP. It must never be attached to
 * the internal `chatInputRef`: that is the same ref `<NewChatInput
 * ref={chatInputRef}>` writes its `NewChatInputHandle` into, so attaching
 * here overwrites that handle on commit and every consumer of the input's
 * imperative surface (`getCursorPosition`/`replaceRange`/`reset`/`setValue`
 * — the "/" and "~" mention hooks, the voice button) throws "is not a
 * function" on each keystroke.
 */
export interface ChatBoxHandle {
  readonly onClear: () => void;
  readonly mentionUser: (content: string) => void;
  readonly stopAll: () => void;
}

/** @public Props for the ChatBox composition root. */
export interface ChatBoxProps {
  /** Host ref for the `ChatBoxHandle` (React 19 passes `ref` as a prop) — see `ChatBox.types.ts`. */
  readonly ref?: Ref<ChatBoxHandle> | undefined;
  /** Bundled to stay under the §3.5 component-props budget (one slot instead of two), which the `ref` prop above pushed this component over — see `ChatBox.props.ts`. */
  readonly conversation?: ChatBoxConversationProp;
  readonly hidden?: boolean;
  readonly fromTheChat?: boolean;
  readonly projectId?: ProjectId;
  /** Bundled to stay under the §3.5 component-props budget (one slot instead of three). */
  readonly user?: { readonly id?: string; readonly name?: string; readonly avatar?: string };
  /** Bundled to stay under the §3.5 component-props budget (one slot instead of two). */
  readonly participant?: { readonly active?: unknown; readonly onChange?: (participant: unknown) => void };
  readonly setChatHistory?: Dispatch<SetStateAction<readonly unknown[]>>;
  readonly conversationStarters?: readonly ConversationStarter[];
  readonly isAgentsPage?: boolean;
  /** Bundled to stay under the §3.5 component-props budget (one slot instead of two). */
  readonly llm?: { readonly settings?: Readonly<Record<string, unknown>>; readonly onSetSettings?: (settings: Readonly<Record<string, unknown>>) => void };
  /** Bundled to stay under the §3.5 component-props budget (one slot instead of two). */
  readonly onDelete?: { readonly answer?: (messageId: string) => void; readonly all?: () => void };
  /** Host-supplied composer extension points, bundled to stay under the §3.5 component-props budget (one slot instead of two, as `onDelete` above); both pass straight through. */
  readonly extensions?: {
    readonly editorTest?: {
      readonly restoredRun?: { readonly conversationUuid: string; readonly projectId: ProjectId; readonly run: EditorTestRun } | undefined;
      /** The SAVED version's Attachments switch is off (issue 3506): the attach button, drop and paste are closed. The editor surface computes this itself, so ChatBox's own participant gate stands down there. */
      readonly attachmentsDisabled?: boolean | undefined;
      /** Enter pressed while the test conversation is still being set up is held and sent once it exists, instead of being dropped without a word (issue 3568). */
      readonly holdSendWhileStarting?: boolean | undefined;
    } | undefined;
    readonly contextIndicator?: ReactNode;
    /**
     * Makes the conversation READ-ONLY: this node replaces the composer, and
     * the transcript drops regenerate and edit-and-resend (copy and delete
     * stay). A desktop Local work thread uses it — the server refuses to
     * continue one (`pages/chat/LocalWorkNotice.tsx`).
     */
    readonly readOnlyNotice?: ReactNode;
    /**
     * Drops regenerate from the transcript while the composer stays (a thread
     * whose newest answer ran on a desktop: the server refuses to regenerate
     * it, `local_work_turn`).
     */
    readonly noRegenerate?: boolean;
    /** "Fork from here" on a settled message (client contract 1.11): the host forks and opens the new conversation. Absent hides it. */
    readonly onForkFromMessage?: ((messageId: string) => void) | undefined;
    /** The people invited to a new chat, on every change (issue 4094): the host lists them until the first message adds them. */
    readonly onInvitedPeople?: ((people: readonly Readonly<Record<string, unknown>>[]) => void) | undefined;
    /** Agent/pipeline editor open/close callbacks — see `ChatBox.helpers.ts`'s `buildAgentEditorProps`. Optional; falls back to the pre-existing no-ops. */
    readonly editorCallbacks?: ChatBoxEditorCallbacks;
    /** Real lists for the composer's "+" menu — see `processes/chat/model/usePlusMenuEntities.ts`, which is the only layer allowed to fetch them. */
    readonly entitySubmenus?: PlusChatButtonEntitySubmenus;
    readonly onAgentEvent?: ChatBoxAgentEventSink | undefined; // The run of the turn, not only its answer — see `ChatBoxAgentEventSink`.
  };
}

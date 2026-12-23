/**
 * `/chat` page — real composition root wiring, replacing the Phase-3/4
 * scaffold. Mirrors the old app's `ChatWrapper` (`apps/elitea-ui/src/pages/
 * ChatWrapper.jsx`): the SAME component renders both `/chat` and
 * `/chat/:conversationId` (a new, unsaved conversation vs. an existing
 * one), reading the optional `conversationId` param itself rather than
 * being two exclusive screens — see `src/routes/_shell/chat.tsx`'s own
 * header comment for the TanStack-side reasoning.
 *
 * Real data (`useChatPageData`) + real active-participant selection
 * (persisted via `chat-participants`' `useLocalActiveParticipant`, same
 * mechanism the old app used) feed the C6 `ChatBox` composition root,
 * which already owns everything downstream (streaming, HITL, message
 * list, input). See `useChatPageData.ts`'s own doc comment for the one
 * disclosed data gap (`projectId` has no fully-wired source until unit
 * S1/AppShell or R2/router-context lands).
 *
 * A successful first send promotes the created conversation into the route.
 * This preserves one conversation UUID for later turns and durable history.
 *
 * `editorCallbacks` (unit A2/A4/C6-editor-composition follow-up): an
 * OPTIONAL prop bundle — same "group related props into one slot" §3.5
 * convention `widgets/chat-box/ui/ChatBox.tsx`'s own `user`/`llm`/`onDelete`
 * props already use — forwarded straight through to `ChatBox`'s matching
 * optional prop. Backward-compatible additive change: `ChatPage` took zero
 * props before this, so every existing `<ChatPage />` call site (just
 * `src/routes/_shell/chat.tsx`, until `processes/chat/ui/ChatWithEditors.tsx`
 * landed) keeps compiling unchanged. See `ChatWithEditors.tsx`'s own module
 * doc comment for who actually supplies real (non-no-op) callbacks here.
 */
import { memo, useCallback, useEffect, useState } from 'react';
import { useNavigate, useParams, useSearch } from '@tanstack/react-router';
import { useQueryClient } from '@tanstack/react-query';

import Box from '@mui/material/Box';

import { conversationNavigation, useChatSessionStore } from '@/entities/conversation';
import { useDeleteParticipantMutation, type Participant } from '@/entities/participant';
import { useConversationActivity, useMarkConversationReadOnView } from '@/features/chat-conversation-list';
import type { AnswerCanvasSelection, BuilderEntityOpener, CanvasEditPayload, CodeBlockInfo } from '@/features/chat-messages';
import {
  AddNewUserModal,
  useIsMcpVisible,
  useLocalActiveParticipant,
} from '@/features/chat-participants';
import type { ChatBoxProps } from '@/widgets/chat-box';
import { ChatBox, toParticipant } from '@/widgets/chat-box';
import type { CreatedParticipantChannel } from '@/shared/lib/createdParticipantChannel';
import { ErrorToast } from '@/shared/ui/ErrorToast';

import { ForkErrorSnackbar, ForkedFromLink, useChatFork } from './ChatFork';
import { ParticipantRemoveErrorSnackbar, useParticipantRemoveError } from './ParticipantRemoveError';
import { ChatCloudBrowserTab, useCloudBrowserSession } from './ChatCloudBrowserTab';
import { ChatParticipantsPanel } from './ChatParticipantsPanel';
import { asWireParticipant, restoredActiveParticipant } from './activeParticipantRestore';
import { handoffExtensions } from './handoffExtensions';
import { NOBODY_INVITED } from './invitedPeople';
import { useAutoConversationName } from './useAutoConversationName';
import { useChatPageData } from './useChatPageData';
import { MonitoringChatNotice } from '@/features/agent-monitoring';
import { useChatModelSettings } from './useChatModelSettings';
import { useAddParticipants } from './useAddParticipants';

/** The two deep-link search params a notification href carries — `src/features/notifications/lib/routes.ts`'s `chatHref`. */
interface ChatDeepLinkSearch {
  readonly conversation?: string;
  readonly message_id?: string;
}

/**
 * Resolves the conversation from the path param OR from the
 * `?conversation=` search param, then canonicalises the URL.
 *
 * A notification link (`chatHref`) points at
 * `/{projectId}/chat?conversation=<id>&message_id=<id>`. The project splat
 * strips the project segment and lands on `/chat?conversation=<id>`, which
 * has NO path param. Reading only the path param therefore opened an empty
 * new chat. `resolveConversationIdFromUrl` is the ported baseline rule:
 * the path param wins, the search param is the fallback.
 *
 * After the fallback resolves, this replaces the URL with the canonical
 * `/chat/<id>` form. It also drops the consumed `conversation` param. A later
 * in-page navigation therefore cannot restore a stale conversation. TanStack drops
 * every search param unless the caller returns them, so `message_id` is
 * carried over explicitly here.
 */
function useDeepLinkedConversationId(routeConversationId: string | undefined): { readonly conversationId: string | undefined; readonly messageId: string | undefined } {
  const navigate = useNavigate();
  const search = useSearch({ strict: false }) as ChatDeepLinkSearch;
  const conversationId = conversationNavigation.resolveConversationIdFromUrl(routeConversationId, search.conversation);
  const messageId = search.message_id || undefined;

  useEffect(() => {
    if (routeConversationId || !conversationId) return;
    void navigate({ to: '/chat/$conversationId', params: { conversationId }, search: (prev: ChatDeepLinkSearch) => ({ ...prev, conversation: undefined }), replace: true });
  }, [navigate, routeConversationId, conversationId]);

  return { conversationId, messageId };
}

/**
 * Publishes the deep link's `?message_id=` into `chatSessionStore`, which is
 * what `ChatMessageList`/`useHighlightUserMessage` scroll to and highlight.
 * Both of those consumers existed already. Nothing ever wrote a real id into
 * the store. The "jump to the message you were mentioned in" half of a
 * notification link therefore did nothing. Mirrors the baseline `NewChat.jsx`.
 */
function useMessageIdToView(messageId: string | undefined, loadedConversationId: string | undefined): void {
  useEffect(() => {
    if (!messageId || !loadedConversationId) return;
    useChatSessionStore.getState().setMessageIdToView(messageId);
  }, [messageId, loadedConversationId]);
}

/**
 * The conversation's participant rows, for the add-participant picker's
 * already-added exclusion.
 *
 * `ChatBoxActiveConversation` types them as `unknown[]` while the picker reads
 * each row's `entity_name`/`entity_meta` — the same rows, described at two
 * precisions by two slices. Module scope, not inline: `ChatPage` is on its
 * §3.5 complexity ceiling and this is two more branches there.
 */
function participantRows(activeConversation: { readonly participants?: readonly unknown[] } | undefined): readonly Record<string, unknown>[] {
  return (activeConversation?.participants ?? []) as readonly Record<string, unknown>[];
}

/** The open conversation's message count: a new message reads the conversation again. */
function messageCountOf(activeConversation: unknown): number | undefined {
  // The page builds the conversation with `message_groups` (issue 3471): `chat_history` is never set here.
  const conversation = activeConversation as { readonly chat_history?: readonly unknown[]; readonly message_groups?: readonly unknown[] } | undefined;
  return (conversation?.chat_history ?? conversation?.message_groups)?.length;
}

function conversationIdOf(activeConversation: unknown): string | undefined {
  return (activeConversation as { readonly id?: string } | undefined)?.id;
}

export { findActiveParticipantById } from './activeParticipantRestore';

/** @public The agent/pipeline editor open/close callbacks `ChatPage` forwards to `ChatBox` — see this module's own doc comment. */
export interface ChatEditorCallbacks {
  readonly onShowAgentEditor?: (participant: Participant) => void;
  readonly onShowPipelineEditor?: (participant: Participant) => void;
  readonly onShowToolkitEditor?: (participant: Participant) => void;
  readonly onCloseAgentEditor?: () => void;
  readonly onClosePipelineEditor?: () => void;
  /** "Create new" in the composer's "+" menu (issue #867) — forwarded to `ChatBox` untouched, like every other member of this bag. */
  readonly onCreateAgent?: () => void;
  readonly onCreatePipeline?: () => void;
  readonly onCreateToolkit?: (isMcp?: boolean) => void;
  /** Opens the canvas editor for a stored `canvas_message` block in the transcript (issue 853), and the block already open in it. Forwarded to `ChatBox` untouched, like every other member of this bag. */
  readonly onShowCanvasEditor?: (payload: CanvasEditPayload) => void;
  readonly selectedCanvasBlock?: CodeBlockInfo | undefined;
  /** Carves a canvas out of a range the reader highlighted in an answer. */
  readonly onCreateCanvasFromSelection?: (payload: AnswerCanvasSelection) => void;
  /** Opens a text-like message attachment in the canvas editor (issue #878). Forwarded to `ChatBox` untouched, like every other member of this bag. */
  readonly onOpenFileInCanvas?: (source: { readonly bucket: string; readonly name: string }) => void;
  /** Opens an agent or pipeline the builder made in an answer in the editor beside the chat (#4106). Forwarded to `ChatBox` untouched. */
  readonly onOpenBuilderEntity?: BuilderEntityOpener;
  /** Where an agent or pipeline created from this chat is delivered, to be attached and made active (issues 3361, 3395). */
  readonly createdParticipants?: CreatedParticipantChannel;
}

/** @public */
export interface ChatPageProps {
  readonly editorCallbacks?: ChatEditorCallbacks;
  /**
   * Real entity lists for the composer's "+" menu, forwarded straight to
   * `ChatBox`. Supplied by `processes/chat/ui/ChatWithEditors.tsx`, which is
   * the only layer allowed to call `useChatEntityBrowser` — see `ChatBox`'s
   * own prop doc for why the data cannot be fetched further down.
   */
  readonly entitySubmenus?: NonNullable<ChatBoxProps['extensions']>['entitySubmenus'];
}

const ChatPage = memo(({ editorCallbacks, entitySubmenus }: ChatPageProps) => {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { conversationId: routeConversationId } = useParams({ strict: false }) as { conversationId?: string };
  const { conversationId, messageId } = useDeepLinkedConversationId(routeConversationId);
  const { projectId, user, activeConversation, isLoadingConversation, localWork, handoff, forkedFrom } = useChatPageData({ conversationId });
  const fork = useChatFork(projectId, conversationId); // "Fork from here" (client contract 1.11)
  // Client contract 1.12: the open conversation is read while the person can see it.
  useMarkConversationReadOnView({ projectId, conversationId, revision: messageCountOf(activeConversation) });
  const llm = useChatModelSettings({ activeConversation, projectId, userId: user?.id });
  const { getLocalActiveParticipant, setLocalActiveParticipant, setLocalModelSelected, clearLocalActiveParticipant } = useLocalActiveParticipant();
  const { mutate: deleteParticipant } = useDeleteParticipantMutation();
  const removeError = useParticipantRemoveError();
  /**
   * elitea_issues #5367 (adjacent finding): `<ParticipantsWrapper>` below
   * never received an `isMcpVisible` prop, and `Participants.tsx` defaults
   * it `false` — so an mcp-classified participant (local OR remote) was
   * dropped from every rendered group, not merely placed under the wrong
   * one. This is the platform's actual MCP-visibility setting, the same one
   * `PlusChatButton`/`useSlashMention` already gate their own MCP entry
   * points on.
   */
  const isMcpVisible = useIsMcpVisible();
  useMessageIdToView(messageId, conversationIdOf(activeConversation));

  const [activeParticipant, setActiveParticipant] = useState<unknown>(undefined);
  const [invitedPeople, setInvitedPeople] = useState(NOBODY_INVITED); // issue 4094
  // The panel's add-participant picker — see `useAddParticipants` for what
  // was missing and why `open` can be `undefined`.
  const addParticipants = useAddParticipants({ projectId, conversationId });
  // The run's cloud browser (#1598); a Local work thread running on the desktop has the desktop's own pane.
  const cloudBrowser = useCloudBrowserSession(localWork === undefined || handoff.executor !== 'local');
  // The live transcript names a new chat once its first answer settles (issue 3471); the mirror feeds the Browser tab too.
  const onHistory = useAutoConversationName(projectId, activeConversation, cloudBrowser.onHistory);

  /**
   * A conversation is written by the FIRST SEND, not by a button
   * (`useChatBoxSend.ts`'s `createConversationForSend`), so this callback is
   * the only place the app learns that the rail's listing is now out of date.
   *
   * The rail reads `folderApi.useList`, a cached query nothing else
   * invalidates: every folder mutation invalidates `['folder', 'list']`, but
   * no conversation one did. So a conversation created by a send appeared in
   * the route and in the transcript and was simply missing from the rail
   * beside it until something else happened to refetch. The baseline does the
   * same thing at the same layer (`NewChat.jsx:459`,
   * `invalidateTags([TAG_TYPE_FOLDERS])`).
   *
   * Invalidate, not refetch: the key already holds data, so the listing keeps
   * showing while it revalidates instead of collapsing to skeletons.
   */
  const handleConversationCreated = useCallback(
    (created: { readonly id?: string | number; readonly activeParticipantId?: string }) => {
      if (created.id === undefined) return;
      if (created.activeParticipantId) setLocalActiveParticipant(String(created.id), created.activeParticipantId);
      void queryClient.invalidateQueries({ queryKey: ['folder', 'list'] });
      void navigate({ to: '/chat/$conversationId', params: { conversationId: String(created.id) } });
    },
    [navigate, queryClient, setLocalActiveParticipant],
  );

  // Restore the conversation's last-active participant once its real
  // participant list has loaded (baseline: `ChatWrapper.jsx`'s own
  // mount-time `getLocalActiveParticipant` read).
  useEffect(() => {
    // `useLocalActiveParticipant` is `@ts-nocheck` (see that file) — its
    // exports are untyped (`any`) from this call site's perspective.
    const local = (conversationId ? getLocalActiveParticipant(conversationId) : {}) as { readonly participantId?: string; readonly isExplicitModel?: boolean };
    // The plain model needs no participant row. Set before the rows load, the only agent does not show in between.
    if (local.isExplicitModel) {
      setActiveParticipant(null);
      return;
    }
    if (!conversationId || !activeConversation?.participants?.length) {
      setActiveParticipant(undefined);
      return;
    }
    const participants = activeConversation.participants;
    setActiveParticipant((current: unknown) => restoredActiveParticipant(participants, local.participantId ?? '', current));
    // Only re-run when the conversation identity or its participant list changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [conversationId, activeConversation?.participants]);

  // A turn moves the conversation to the top of Today in the conversation lists (not out of a folder).
  const onConversationActivity = useConversationActivity();

  const handleChangeParticipant = (participant: unknown) => {
    setActiveParticipant(asWireParticipant(activeConversation?.participants, participant));
    if (!conversationId) return;
    if (participant === null) {
      setLocalModelSelected(conversationId);
      return;
    }
    const id = (participant as { readonly id?: string } | null | undefined)?.id;
    if (id) {
      setLocalActiveParticipant(conversationId, String(id));
    } else {
      clearLocalActiveParticipant(conversationId);
    }
  };

  const handleDeleteParticipant = useCallback(
    (participant: Record<string, unknown>) => {
      const participantId = participant.id;
      const hasParticipantId = typeof participantId === 'string' || typeof participantId === 'number';
      if (projectId === undefined || conversationId === undefined || !hasParticipantId) return;

      deleteParticipant(
        { projectId, conversationId, id: String(participantId) },
        {
          onSuccess: () => {
            if ((activeParticipant as { readonly id?: unknown } | undefined)?.id !== participantId) return;
            setActiveParticipant(undefined);
            clearLocalActiveParticipant(conversationId);
          },
          onError: removeError.report,
        },
      );
    },
    [activeParticipant, clearLocalActiveParticipant, conversationId, deleteParticipant, projectId, removeError.report],
  );

  const handleEditParticipant = useCallback(
    (participant: Record<string, unknown>) => {
      const normalized = toParticipant(participant);
      if (!normalized) return;
      const editorType = normalized.entitySettings?.agentType === 'pipeline' ? 'pipeline' : normalized.entityName;
      const handlers = {
        application: editorCallbacks?.onShowAgentEditor,
        pipeline: editorCallbacks?.onShowPipelineEditor,
        toolkit: editorCallbacks?.onShowToolkitEditor,
      };
      handlers[editorType as keyof typeof handlers]?.(normalized);
    },
    [editorCallbacks],
  );

  return (
    <Box sx={{ display: 'flex', height: '100%', minHeight: 0, width: '100%' }}>
      <Box sx={{ flexGrow: 1, minWidth: 0, height: '100%', display: 'flex', flexDirection: 'column' }}>
        <ForkedFromLink forkedFrom={forkedFrom} />
        <Box sx={{ flex: '1 1 0', minHeight: 0 }}>
        <ChatBox
          conversation={{
            ...(activeConversation ? { active: activeConversation } : {}),
            isLoading: isLoadingConversation,
            pendingId: conversationId,
            onCreated: handleConversationCreated,
            onTurn: onConversationActivity,
          }}
          {...(projectId !== undefined ? { projectId } : {})}
          {...(user ? { user } : {})}
          setChatHistory={onHistory}
          llm={{ settings: llm.settings, onSetSettings: llm.onSetSettings }}
          participant={{ active: activeParticipant, onChange: handleChangeParticipant }}
          extensions={{
            ...(editorCallbacks ? { editorCallbacks } : {}),
            ...(entitySubmenus ? { entitySubmenus } : {}),
            onForkFromMessage: fork.onForkFromMessage,
            onInvitedPeople: setInvitedPeople,
            ...handoffExtensions({
              localWork,
              handoff,
              projectId,
              conversationId,
              userId: user?.id,
              // The budget lives in the participants rail only (ContextBudget), not over the composer.
              contextIndicator: null,
            }),
          }}
        />
        </Box>
        <MonitoringChatNotice projectId={projectId} />
        <ForkErrorSnackbar fork={fork} />
        <ParticipantRemoveErrorSnackbar state={removeError} />
        <ErrorToast message={llm.error} onClose={llm.clearError} testId="chat-model-settings-error-toast" />
      </Box>
      {/*
        * The participants rail. `features/chat-participants` was complete and
        * had ZERO call sites, so `/chat` rendered nothing on the right.
        * Mounted HERE rather than in `ChatWithEditors` because the rail needs
        * `activeConversation` and `activeParticipant`, and this is the
        * component that owns both. In the desktop frame it moves to the
        * frame's inspector pane (see `ChatParticipantsPanel`).
        */}
      <ChatParticipantsPanel
        activeConversation={activeConversation}
        invitedPeople={invitedPeople}
        activeParticipant={activeParticipant}
        projectId={projectId}
        isMcpVisible={isMcpVisible}
        localWork={localWork !== undefined}
        handlers={{
          onSelectParticipant: handleChangeParticipant,
          onDeleteParticipant: handleDeleteParticipant,
          onEditParticipant: handleEditParticipant,
          onAddParticipants: addParticipants.open,
        }}
      />
      <ChatCloudBrowserTab sessionId={cloudBrowser.sessionId} conversationName={activeConversation?.name ?? ''} />
      <AddNewUserModal
        open={addParticipants.isOpen}
        onClose={addParticipants.close}
        onAddUsers={addParticipants.addUsers}
        participants={participantRows(activeConversation)}
      />
    </Box>
  );
});

ChatPage.displayName = 'ChatPage';

export default ChatPage;

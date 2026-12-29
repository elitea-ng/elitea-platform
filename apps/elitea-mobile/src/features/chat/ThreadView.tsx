import { router, Stack } from 'expo-router';
import * as Linking from 'expo-linking';
import { useCallback, useEffect, useMemo, useRef, useState, type ComponentRef } from 'react';
import { AccessibilityInfo, ActivityIndicator, Alert, FlatList, Pressable, StyleSheet, View } from 'react-native';

import { isConversationRef, useConversation } from '@/api/queries/conversation';
import { forkStillInScope, runFork } from '@/api/queries/forkConversation';
import { useModels } from '@/api/queries/models';
import { isPeopleOnlyTurn, type TurnModel } from '@/api/queries/sendMessage';
import { OfflineNotice } from '@/components/OfflineNotice';
import { StatusScreen } from '@/components/StatusScreen';
import { usePalette } from '@/constants/use-palette';
import { useDesign } from '@/design/DesignProvider';
import { GlassSurface, headerActionOptions, Icon, IconButton, Text, type HeaderAction } from '@/ui';
import { useAgentMemoryAvailable } from '@/features/agentMemory/useAgentMemoryAvailable';
import { useDelegationAvailable } from '@/features/delegation/useDelegationAvailable';
import { PaneHeader } from '@/features/chat/PaneHeader';
import { ForkedFromLink, forkedFromOf } from '@/features/chat/ForkedFromLink';
import { MonitoringNotice } from '@/features/chat/MonitoringNotice';
import { forkableKeys } from '@/features/chat/forkPoints';
import { log } from '@/lib/log';
import { selectChat } from '@/features/chats/selectedChat';
import { Composer } from '@/features/chat/Composer';
import { MessageBubble } from '@/features/chat/MessageBubble';
import { readRevision, useMarkConversationRead } from '@/features/chat/useMarkConversationRead';
import { useAutoConversationName } from '@/features/chat/useAutoConversationName';
import { speaksContract } from '@/api/discovery';
import { AnswerActions } from '@/features/chat/actions/AnswerActions';
import { PackAvatar, useAgentIconUri } from '@/features/chat/AssistantAvatar';
import { AVATAR_PACK_CONTRACT, avatarPacksById } from '@/features/chat/avatarPackMedia';
import { ChatEmptyState, MODEL_CHAT_SUGGESTIONS } from '@/features/chat/ChatEmptyState';
import { ThreadLayout, Toast, useToast } from '@/features/chat/ThreadLayout';
import { GuardrailNoticeRows, LiveReply, PersistedMessage, QueuedMessage, SideTalkRow, SystemLine } from '@/features/chat/ThreadRows';
import { TURN_TAKING_COPY } from '@/features/chat/turnTakingCopy';
import { SteeringMessage, steeringRows } from '@/features/chat/SteeringRows';
import { SteeringOfferNote } from '@/features/chat/SteeringOfferNote';
import type { SteeringItem } from '@elitea/client-core/stream';
import { displayHost } from '@/features/connect/connectFlow';
import type { ActiveTrigger, MentionCandidate, TriggerChar } from '@/features/chat/mentions/mentions';
import {
  chatTarget,
  agentOptions,
  conversationWebUrl,
  deletedToolkitsNotice,
  participantName,
  participantUserId,
  toChatMessages,
  type ChatMessage,
} from '@/features/chat/messageModel';
import type { SendExtras, StopResult } from '@/features/chat/useTurn';
import { useMessageTraces } from '@/api/queries/messageTraces';
import { ToolDetailSheet } from '@/features/chat/ToolDetailSheet';
import { markPausedSteps, type ToolStep, type TurnPause } from '@/features/chat/toolActivity';
import { subAgentSteps } from '@/features/chat/subAgentLanes';
import { PauseCard } from '@/features/chat/pauses/PauseCard';
import { useQueryClient } from '@tanstack/react-query';
import { useAgents, useAgentVersion } from '@/api/queries/agents';
import { AttachButton, AttachmentTrayView, type PickSource } from '@/features/chat/attachments/AttachmentTrayView';
import { attachmentGate, handoffPick, type GateInput } from '@/features/chat/attachments/gate';
import { PickerPermissionError, pickFiles, pickPhotos, takePhoto } from '@/features/chat/attachments/pickers';
import { attachmentLimits, type PickedFile } from '@/features/chat/attachments/prepare';
import { useDocumentScan } from '@/features/chat/attachments/scan/useDocumentScan';
import { useAttachmentTray } from '@/features/chat/attachments/useAttachmentTray';
import { ImageViewer } from '@/features/chat/attachments/AttachmentStrip';
import { useAttachmentOpener } from '@/features/chat/attachments/useAttachmentOpener';
import { queryKeys } from '@/api/queries/keys';
import { addAgentParticipant, participantErrorText } from '@/api/queries/participants';
import type { PickResult } from '@/features/chat/Composer';
import { ParticipantsSheet } from '@/features/chat/ParticipantsSheet';
import { useToolkitIssues } from '@/api/queries/toolkitIssues';
import type { Suggestion, SuggestionState } from '@/features/chat/SuggestionStrip';
import { TargetChip } from '@/features/chat/TargetChip';
import { addressWithChosen, canAddressAgents } from '@/features/chat/peoplePick';
import { setTarget, targetKey, useTarget } from '@/features/chat/targetStore';
import { draftKey } from '@/features/chat/composerDrafts';
import { useConversationSkills, useProjectSkills } from '@/api/queries/conversationSkills';
import { useAgentSkills, useToolkitTools } from '@/api/queries/skillsTools';
import {
  matches,
  SKILLS_COMMAND,
  SKILLS_ENTRY_KEY,
  skillInsert,
  skillRows,
  skillsEntryMatches,
  skillSubtitle,
  slashPhase,
  toolInsert,
  toolkitInsert,
  type ToolkitOption,
} from '@/features/chat/slashPicker';
import { pauseFromGroup } from '@/features/chat/pauses/continueBodies';
import { useFirstMessage } from '@/features/chat/newChat/useFirstMessage';
import { markThenDone, readHandoff } from '@/features/intents/intentHandoff';
import { MAX_PREFILL } from '@/features/intents/intentRouter';
import { appActivity } from '@/lib/appActivity';
import { network, useOnline } from '@/lib/network';
import { useWorkspaceInfo } from '@/state/workspaceInfo';
import { MessageActionsSheet } from '@/features/chat/actions/MessageActionsSheet';
import { planActions } from '@/features/chat/actions/messageActions';
import { usePolicy } from '@/security/policy';
import { useTurnAnnouncements } from '@/features/a11y/turnAnnouncements';
import { useScreenReader } from '@/features/a11y/screenReader';
import { canDictateOnDevice } from '@/features/speech/dictation';
import { canReadAloud, readAloud, stopReading, useReading } from '@/features/speech/readAloud';
import { exportErrorText } from '@/api/queries/exportConversation';
import { shareTranscript } from '@/features/chat/export/shareTranscript';
import { answerHiddenByRegeneration, newQuestionId, type LiveTurn, type StopOptions } from '@/features/chat/turnController';
import { useAvatarClock } from '@/features/chat/AgentMotion';
import { liveActivityLabel } from '@/features/chat/liveActivity';
import { useDataSaver } from '@/lib/dataSaver';
import {
  MESSAGE_CLASS,
  activeAnimatedParticipant,
  avatarMotion,
  floorOf,
  foldSideTalk,
  type AddressableAgent,
  type AvatarPack,
  type AvatarStates,
} from '@elitea/client-core/conversation';
import { ATTACHMENT_ONLY_TEXT, STEERING_NOT_SUPPORTED_TEXT, useTurn } from '@/features/chat/useTurn';
import { useSteeringWaitText } from '@/features/chat/useSteeringWaitText';
import { CloudExecutorNotice } from '@/features/localWork/CloudExecutorNotice';
import { lastAnswerRanOnDesktop } from '@/features/localWork/model';
import { useLocalWork } from '@/features/localWork/useLocalWork';
import { useGuardrailNotices, type TurnGuardrailNotices } from '@/features/chat/useGuardrailNotices';
import { usePersonalProjectId, useSelfUserId } from '@/state/selfIdentity';
import { useSession } from '@/state/session';
import { useOutboxItems } from '@/sync/appOutbox';
import { isOfflineCopy } from '@/sync/offlineReads';
import type { OutboxItem } from '@/sync/outbox';
import { parseObjectId, type ObjectId } from '@/api/ids';

type Row =
  | { kind: 'persisted'; key: string; message: ChatMessage }
  /** A run of agent-to-agent messages, folded (ADR-0050 decision 7e). */
  | { kind: 'side_talk'; key: string; messages: ChatMessage[] }
  | { kind: 'outbox'; key: string; item: OutboxItem }
  | { kind: 'live_user'; key: string; text: string; files: string[] }
  | { kind: 'live_reply'; key: string; live: LiveTurn }
  /** What the controls did to the turn just watched (issue 2012; ADR-0058 E6.6 blocked notices). */
  | { kind: 'guardrail'; key: string; found: TurnGuardrailNotices }
  /** A message sent while the live answer runs (client contract 1.27). */
  | { kind: 'steer'; key: string; item: SteeringItem; own: boolean };

/**
 * Where the thread is drawn: `stack`, its own screen (`/c/[id]`) whose title and actions go in
 * the navigation bar; `pane`, the detail column of the Chats tab's two panes at regular width
 * (iPad, issue #15), with its own bar on top of the column (the navigation bar is the list's).
 */
export type ThreadChrome = 'stack' | 'pane';

/** A stable empty list while the conversation is not read yet. */
const NO_PARTICIPANTS: never[] = [];

/** The left-out list of the newest settled answer (#4010), found from the end without copying. */
function newestSkippedOf(messages: readonly ChatMessage[]): unknown {
  for (let i = messages.length - 1; i >= 0; i -= 1) {
    const m = messages[i];
    if (m.role === 'assistant' && !m.isStreaming) return m.skippedCapabilities;
  }
  return undefined;
}

/** One conversation: its latest messages, newest at the bottom, and the composer. */
export function ThreadView({
  id,
  intent,
  chrome = 'stack',
  inFront = true,
}: {
  id: string;
  intent?: string;
  chrome?: ThreadChrome;
  /**
   * False while another screen covers it (the detail column under a pushed screen, a screen pushed
   * over the thread's own): no announcements, and it is not marked read.
   */
  inFront?: boolean;
}) {
  const palette = usePalette();
  const design = useDesign();
  // `intent`: the question an intent handed over in memory (intentHandoff.ts); never text from a URL.
  const prefill = readHandoff(intent)?.prefill ?? null;
  // Home's "Dictate a message" / "Ask about a photo/file": what to do once, now that it is open.
  const [then] = useState(() => {
    const action = readHandoff(intent)?.then ?? null;
    if (action !== null) markThenDone(intent);
    return action;
  });
  const ref = typeof id === 'string' ? id : '';
  const projectId = useSession((s) => s.projectId);
  const workspaceId = useSession((s) => s.workspaceId);
  const conversation = useConversation(projectId, ref);
  const detail = conversation.data;
  // "Me" (the "who am I" read, made once per session by the app shell).
  const me = useSelfUserId();
  const messages = toChatMessages(detail, { selfUserId: me });
  const workspace = useWorkspaceInfo();
  const contractAtLeast1_1 = speaksContract(workspace?.discovery, 1, 1);
  // Client contract 1.3: feedback, server stop, export, suggested agents.
  const contract13 = speaksContract(workspace?.discovery, 1, 3);
  // Client contract 1.11: fork a conversation ("Fork from here", the "Forked from" link).
  const forkAvailable = speaksContract(workspace?.discovery, 1, 11);
  // Client contract 1.12: read markers (markConversationRead).
  const contract112 = speaksContract(workspace?.discovery, 1, 12);
  // Client contract 1.27: a message sent while the answer runs steers it.
  const contract127 = speaksContract(workspace?.discovery, 1, 27);
  // Client contract 1.44: what an agent participant remembers (ADR-0050 1b).
  const agentMemoryAvailable = useAgentMemoryAvailable();
  // Client contract 1.59: an agent's delegation grants (ADR-0044 amendment 1).
  const delegationAvailable = useDelegationAvailable();
  // Client contract 1.46: participants carry `persona.avatar_pack` (ADR-0050 decision 6).
  const avatarPacksAvailable = speaksContract(workspace?.discovery, AVATAR_PACK_CONTRACT.major, AVATAR_PACK_CONTRACT.minor);
  const { policy } = usePolicy();
  const [actionsFor, setActionsFor] = useState<{ message: ChatMessage; dislike: boolean } | null>(null);
  // On-device speech: dictation into the composer, and reading an answer aloud.
  const [dictation] = useState(canDictateOnDevice);
  const reading = useReading();
  useEffect(() => () => stopReading(), []);
  // The people "@" offers: every other person in the conversation.
  const people = useMemo<MentionCandidate[]>(() => {
    const out: MentionCandidate[] = [];
    for (const p of detail?.participants ?? []) {
      const userId = participantUserId(p);
      const name = participantName(p);
      if (userId === null || userId === me || !name || out.some((c) => c.userId === userId)) continue;
      out.push({ userId, name });
    }
    return out;
  }, [detail?.participants, me]);
  const queryClient = useQueryClient();
  const chosenKey = projectId !== null ? targetKey(projectId, ref) : null;
  const chosen = useTarget(chosenKey);
  const latestAnswer = [...messages].reverse().find((m) => m.role === 'assistant') ?? null;
  const lastAnsweredBy = latestAnswer?.authorParticipantId ?? null;
  // The action row: under the latest answer; an older one's actions are its long press (the
  // sheet), and every row stays drawn for a screen reader.
  const latestAnswerKey = latestAnswer?.key ?? null;
  const screenReader = useScreenReader();
  // ADR-0050 7d: with a lead, a message that addresses no one goes to it.
  const floor = floorOf(detail?.meta);
  const target = chatTarget(detail, { targetParticipantId: chosen, lastAnsweredBy, leadParticipantId: floor.leadParticipantId });
  // The conversation's agents a message can address by "@Name" / "#Name" (7c): with several, or with one among other people (a message that mentions people and names no agent is for them alone).
  const addressable: AddressableAgent[] =
    target.ok && target.kind === 'agent' && canAddressAgents(target.choices.length, people.length)
      ? target.choices.filter((a) => a.name !== null && a.name.trim() !== '').map((a) => ({ participantId: a.participantId, name: a.name as string }))
      : [];
  // Issue #1624: the "To:" sheet, opened by the chip or by a Send before an agent is chosen.
  const [chipOpen, setChipOpen] = useState(false);
  // A model conversation with no saved model runs on the project's default.
  const needsDefaultModel = target.ok && target.kind === 'model' && target.model === null;
  const models = useModels(projectId, needsDefaultModel);
  const savedName = target.ok && target.kind === 'model' ? target.model?.name : undefined;
  const savedProject = target.ok && target.kind === 'model' ? target.model?.projectId : undefined;
  const fallback = models.data?.defaultModel ?? null;
  // The React Compiler memoises this; a manual useMemo can no longer be preserved here.
  const model: TurnModel | null =
    savedName !== undefined
      ? { name: savedName, projectId: savedProject ?? null }
      : needsDefaultModel && fallback
        ? { name: fallback.name, projectId: fallback.projectId }
        : null;
  const conversationUuid = detail?.id ? detail.id : null;
  const canAddress = target.ok && (target.kind === 'agent' || model !== null);
  const turn = useTurn({
    projectId,
    conversationRef: ref,
    conversationUuid,
    participantId: target.ok && canAddress ? target.participantId : null,
    model: target.ok && target.kind === 'model' ? model : null,
    steering: contract127,
  });
  const { live, dismiss } = turn;
  const guardrail = useGuardrailNotices(projectId, live);
  const steeringWait = useSteeringWaitText(live?.steeringRetryAt);
  // VoiceOver hears when the answer is done, stopped, failed or waits for the user.
  useTurnAnnouncements(live, target.ok ? target.name : null, inFront);
  const highlight = {
    people: [...people.map((p) => p.name), ...(detail?.participants ?? []).filter((p) => p?.entity_name === 'user').map((p) => participantName(p) ?? '').filter(Boolean)],
    agents: agentOptions(detail).map((a) => a.name ?? '').filter(Boolean),
  };
  const [openStep, setOpenStep] = useState<ToolStep | null>(null);
  const online = useOnline();
  // What the newest answer waits for: the live turn's pause, else (after a
  // reload) the one its persisted metadata records.
  const newest = messages[messages.length - 1];
  const persistedPause =
    live && !live.settled
      ? null
      : newest?.role === 'assistant'
        ? pauseFromGroup(
            (detail?.message_groups ?? []).find(
              (g) => (g as Record<string, unknown>)?.id === newest.id && newest.id !== null,
            ) as Record<string, unknown> | undefined,
          )
        : null;
  const pause: TurnPause | null = live && !live.settled && live.turn.pause ? live.turn.pause : persistedPause;
  const pauseTarget =
    pause && projectId !== null && conversationUuid && (pause.messageId ?? live?.execution?.responseMessageId)
      ? {
          projectId,
          conversationUuid,
          messageId: (pause.messageId ?? live?.execution?.responseMessageId) as string,
          threadId: pause.threadId,
        }
      : null;
  const webUrl = workspace ? conversationWebUrl(workspace.origin, projectId, detail) : null;
  // Back from the web app (a sign-in done there): read the transcript again.
  useEffect(() => {
    if (!pause) return;
    const sub = appActivity.addEventListener('change', (state) => {
      if (state === 'active' && network.isOnline()) void conversation.refetch();
    });
    return () => sub.remove();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pause?.kind, pause?.messageId]);
  // Tool history of the persisted answers (1.1), fetched for the loaded groups.
  const conversationRef = parseObjectId(detail?.id);
  // A fresh array each render is fine: the query is keyed by the ids, not the array.
  const answerGroups = messages.flatMap((m) => (m.role === 'assistant' && m.id !== null ? [m.id] : []));
  const traces = useMessageTraces(
    projectId,
    conversationRef,
    answerGroups,
    contractAtLeast1_1 && !isOfflineCopy(detail),
  );
  // Client contract 1.12: the open conversation is read (the Chats row loses its bold title and
  // its unread check), again when an answer lands or a turn ends while it is on screen.
  useMarkConversationRead({
    projectId,
    conversationId: conversationRef,
    revision: readRevision(messages, live?.settled === true),
    enabled: contract112 && inFront && !isOfflineCopy(detail),
  });
  // Client contract 1.24: a new chat is named from its first exchange once the answer is in.
  useAutoConversationName({
    projectId,
    conversationId: conversationRef,
    detail,
    messages,
    enabled: speaksContract(workspace?.discovery, 1, 24) && online && !isOfflineCopy(detail) && live?.settled !== false,
  });
  const deletedToolkits = deletedToolkitsNotice(detail);
  // Before client contract 1.1 a model (adhoc) chat dropped mentions silently.
  const mentionHint =
    people.length > 0 && target.ok && target.kind === 'model' && !contractAtLeast1_1 ? 'Mentions notify only in agent chats.' : null;
  const outbox = useOutboxItems(projectId, conversationUuid);

  // A note above the composer (a regeneration that could not start, or did not land).
  /**
   * The note above the composer: an error (a refusal, a failure: danger, read as an alert), or
   * information (a file attached with a caveat: secondary, no alert).
   */
  const [threadNote, setNote] = useState<{ text: string; kind: 'error' | 'info' } | null>(null);
  const setThreadNote = useCallback((text: string | null) => setNote(text === null ? null : { text, kind: 'error' }), []);
  // A Local work thread (a desktop agent's): where it runs decides what the composer may do.
  const { toast, show: showToast, hide: hideToast } = useToast();
  const localWork = useLocalWork({
    projectId,
    conversationRef: ref,
    detail,
    offlineCopy: isOfflineCopy(detail),
    selfUserId: me,
    notify: showToast,
    fail: setThreadNote,
  });
  // Once the persisted copy is back from the server, the live bubbles go.
  useEffect(() => {
    if (live?.settled) dismiss();
  }, [live?.settled, dismiss]);

  // Regenerate: the newest message, a persisted answer, with its question.
  const newestAnswer = newest?.role === 'assistant' && newest.id !== null && !newest.isStreaming ? newest : null;
  const regenerateQuestion = newestAnswer
    ? (messages.find((m) => m.role === 'user' && newestAnswer.replyToGroupId !== null && m.id === newestAnswer.replyToGroupId) ??
      [...messages].reverse().find((m) => m.role === 'user' && (m.createdAt ?? 0) <= (newestAnswer.createdAt ?? Infinity)) ??
      null)
    : null;
  // The server refuses to regenerate an answer a desktop produced (409 local_work_turn).
  const newestRanOnDesktop = localWork.thread !== null && lastAnswerRanOnDesktop(messages);
  const canRegenerate = (message: ChatMessage | null): boolean =>
    message !== null &&
    !newestRanOnDesktop &&
    localWork.blockedReason === null &&
    newestAnswer !== null &&
    message.key === newestAnswer.key &&
    regenerateQuestion?.id != null &&
    contractAtLeast1_1 &&
    online &&
    !isOfflineCopy(detail) &&
    !turn.busy &&
    pause === null &&
    target.ok &&
    conversationUuid !== null;
  const regenerate = async (message: ChatMessage) => {
    if (!canRegenerate(message) || !regenerateQuestion?.id || !message.id) return;
    setThreadNote(null);
    const problem = await turn.regenerate({
      answerUuid: message.id,
      questionUuid: regenerateQuestion.id,
      questionText: regenerateQuestion.text,
      participantId: message.authorParticipantId,
      // Proven once the transcript is read again: the rewritten answer must
      // carry the regeneration's id as its generation.
      // Unknown (the transcript could not be read again): say nothing.
      onSettled: (replaced) => setThreadNote(replaced === false ? "The workspace didn't replace this answer. Try again." : null),
    });
    if (problem !== null) setThreadNote(problem);
  };
  // Fork from here (1.11): a settled message only (src/features/chat/forkPoints.ts). The exchange
  // still being written or waiting for the user is not settled (the server answers 409
  // fork_point_unsettled for a fork point whose copy would hold such a reply). A fork needs a
  // connection: offered offline too, it then says so instead of sending.
  const [forking, setForking] = useState(false);
  // Per message: one before the exchange in flight stays forkable while a turn streams.
  const forkable = forkableKeys(messages, {
    liveActive: !!live && !live.settled,
    liveContinuation: !!live && !live.settled && live.continuation,
    liveUserText: live && !live.settled ? live.userText : null,
    regeneratingUuid: live && !live.settled ? (live.regeneration?.answerUuid ?? null) : null,
    paused: pause !== null,
  });
  const canFork = (message: ChatMessage | null): boolean => {
    if (message === null || !forkAvailable || projectId === null || conversationRef === null) return false;
    // A Local work thread's fork is the desktop's (it copies its local turn history itself).
    if (localWork.thread !== null || message.id === null || message.isStreaming || forking) return false;
    return forkable.has(message.key);
  };
  const openConversation = (id: ObjectId) => {
    if (chrome === 'pane') selectChat({ workspaceId, projectId }, id);
    else router.push({ pathname: '/c/[id]', params: { id: String(id) } });
  };
  const forkFrom = async (message: ChatMessage) => {
    if (!canFork(message) || projectId === null || conversationRef === null || message.id === null) return;
    setForking(true);
    setThreadNote(null);
    try {
      const scope = { workspaceId, projectId };
      const result = await runFork(queryClient, projectId, conversationRef, { messageId: message.id });
      if (!result.ok) {
        setThreadNote(result.message);
        return;
      }
      // The new chat opens at once, but only in the workspace and project the fork started in:
      // after a switch the same id is another project's chat.
      if (forkStillInScope(scope)) openConversation(result.row.id);
      else log.info('fork done after a scope switch; not opened', { conversationId: result.row.id });
    } finally {
      setForking(false);
    }
  };
  const forkedFrom = forkAvailable ? forkedFromOf(detail) : null;
  const actionPlan = planActions(actionsFor?.message ?? { role: 'user', text: '', id: null, isStreaming: false }, {
    shareOut: policy.allow_share_out,
    contract13,
    online: online && !isOfflineCopy(detail),
    canSpeak: canReadAloud(),
    canRegenerate: canRegenerate(actionsFor?.message ?? null),
    canFork: canFork(actionsFor?.message ?? null),
  });

  // Attachments (contract 1.1 limits, else the server defaults): picked and
  // prepared now, uploaded on send. Online only; an agent must take files.
  const limits = attachmentLimits(workspace?.discovery.attachments);
  const { tray, items: trayItems } = useAttachmentTray(projectId, conversationUuid, limits);
  const targetAgent = target.ok && target.kind === 'agent' ? target.agent : null;
  const agentVersion = useAgentVersion(targetAgent ? (targetAgent.agentProjectId ?? projectId) : null, targetAgent?.agentId ?? null);
  const gateInput: GateInput = {
    online,
    conversationUuid: isOfflineCopy(detail) ? null : conversationUuid,
    target: !target.ok
      ? { kind: 'none' }
      : target.kind === 'model'
        ? { kind: 'model' }
        : targetAgent?.agentId == null
          ? { kind: 'agent', versionStatus: 'error', internalTools: [] }
          : {
              kind: 'agent',
              versionStatus: agentVersion.isLoading ? 'loading' : agentVersion.data ? 'ready' : 'error',
              internalTools: agentVersion.data?.internalTools ?? [],
            },
  };
  const gateReason = attachmentGate(gateInput);
  // Files of sent messages: downloaded on demand (1.1 route), never kept.
  const opener = useAttachmentOpener(projectId, conversationUuid);
  const canOpenFiles = contractAtLeast1_1 && online && !isOfflineCopy(detail);

  // "Scan document" (iOS): VisionKit, or the sample pages in a development build on the simulator.
  const documentScan = useDocumentScan(limits);
  const scanInto = async (): Promise<{ files: PickedFile[]; warnings: string[] } | null> => {
    const outcome = await documentScan.scan(() => tray.usage());
    if (outcome.kind === 'refused') {
      setThreadNote(outcome.message);
      return null;
    }
    return outcome.kind === 'files' ? outcome : null;
  };
  // While a scan is up or being made, another attach waits, and a send is held (it would go
  // without the scan).
  const scanBusy = documentScan.phase !== 'idle';
  const attachReason = gateReason ?? (scanBusy ? 'The scan is still being prepared.' : null);
  const pickInto = async (source: PickSource) => {
    try {
      let scanWarnings: string[] = [];
      let picked: PickedFile[];
      if (source === 'scan') {
        const scanned = await scanInto();
        if (scanned === null) return;
        picked = scanned.files;
        scanWarnings = scanned.warnings;
      } else {
        picked =
          source === 'photos' ? await pickPhotos(limits.maxFiles - tray.sendable) : source === 'camera' ? await takePhoto() : await pickFiles();
      }
      if (picked.length === 0) return;
      const added = tray.add(picked);
      const refused = added.refused;
      const warnings = [...added.warnings, ...(refused.length === 0 ? scanWarnings : [])];
      // Success is silent: the file is in the tray (audit X8). A refusal is an error note above
      // the composer, not a modal alert; a warning alone (the file IS attached, with a caveat)
      // is an information note, not an error.
      if (refused.length > 0) setThreadNote([...refused.map((r) => r.message), ...warnings].join('\n'));
      else if (warnings.length > 0) {
        const text = warnings.join('\n');
        setNote({ text, kind: 'info' });
        AccessibilityInfo.announceForAccessibility(text);
      }
    } catch (error) {
      if (error instanceof PickerPermissionError) {
        setThreadNote('Allow camera access in Settings to take a photo here.');
        return;
      }
      setThreadNote(source === 'scan' ? "The scan couldn't be saved. Try again." : "Those files couldn't be opened.");
    }
  };
  const pickedOnOpen = useRef(false);
  useEffect(() => {
    if (pickedOnOpen.current) return;
    const plan = handoffPick(then, gateInput);
    if (plan.kind === 'none' || plan.kind === 'wait') return;
    pickedOnOpen.current = true;
    // The picker opens after this render (its notes are state, never set from inside an effect).
    if (plan.kind === 'pick') queueMicrotask(() => void pickInto(plan.source));
    else Alert.alert(plan.title, plan.message);
  });
  const sendWithFiles = async (text: string, mentions: SendExtras['mentions'], addressedByText: ObjectId[] = []): Promise<string | null> => {
    if (scanBusy) return 'The scan is still being prepared. Send once it is in the tray.';
    // The agent picked on purpose (chip or #) is an address when the message mentions people, so it keeps its turn.
    const addressedTo = addressWithChosen(addressedByText, mentions, chosen, target.ok && target.kind === 'agent' ? target.choices.map((a) => a.participantId) : []);
    // Issue #1624: several agents and nothing chosen: a message that names none asks who it is
    // for (the sheet opens, the text stays); one that names some goes to the first of them.
    // A message for people alone (mentions, no agent) has no agent to choose: it starts no turn.
    const forPeople = isPeopleOnlyTurn({ mentions, addressedTo });
    const needsChoice = target.ok && target.kind === 'agent' && target.needsChoice && !forPeople;
    if (needsChoice && addressedTo.length === 0) {
      setChipOpen(true);
      return TURN_TAKING_COPY.chooseAgentFirst;
    }
    // Main lets the chip's agent answer first only when it is addressed; otherwise the first
    // addressee answers, so the turn starts as that agent (its live reply carries its name).
    const redirected = addressedTo.length > 0 && !(target.ok && target.participantId !== null && addressedTo.includes(target.participantId) && !needsChoice);
    const addressing: Pick<SendExtras, 'addressedTo' | 'participantId'> =
      addressedTo.length > 0 ? { addressedTo, ...(redirected ? { participantId: addressedTo[0] } : {}) } : {};
    // The first addressee becomes the chosen target, so the next message (a steer while it answers) has one.
    if (needsChoice && addressedTo.length > 0 && chosenKey !== null) setTarget(chosenKey, addressedTo[0]);
    if (trayItems.length === 0) return turn.send(text, { mentions, ...addressing });
    if (gateReason) return gateReason;
    // Every file first: a message with files is sent (or queued) only once all are stored.
    const uploaded = await tray.uploadAll();
    if (!uploaded.ok) return uploaded.error;
    // Minted here so the held files can be tied to this question.
    const questionId = newQuestionId();
    const problem = await turn.send(text.trim() === '' ? ATTACHMENT_ONLY_TEXT : text, {
      mentions,
      ...addressing,
      attachments: uploaded.attachments,
      questionId,
    });
    if (problem !== null) return problem;
    // Held, not deleted, while its answer runs: a Stop before any output
    // removes the question, and its files then come back (stopWithFiles).
    // A send queued for the outbox (or already handed to it) cannot be
    // stopped here: the outbox keeps the uploaded filepaths, not these copies.
    if (turn.isRunning(questionId)) tray.holdSent(uploaded.ids, questionId);
    else tray.clear(uploaded.ids);
    return null;
  };
  // Let go of the held files once their question can no longer be stopped
  // here: its answer ended (an answer, a failure the retry re-sends with the
  // stored files, a pause, or a stop made elsewhere), or the live turn is no
  // longer that question (handed off to the outbox, dismissed, another turn).
  const livePhase = turn.live?.turn.phase ?? null;
  const liveQuestion = turn.live?.questionId ?? null;
  // A Stop of ours is running: stopWithFiles decides (the turn ends stopped,
  // and may be dismissed, before it knows whether the question was removed).
  const [stopping, setStopping] = useState(false);
  useEffect(() => {
    const heldFor = tray.heldFor;
    if (heldFor === null || stopping) return;
    const ended = livePhase === 'failed' || livePhase === 'paused' || livePhase === 'done';
    if (ended || liveQuestion !== heldFor) tray.releaseSent();
  }, [tray, livePhase, liveQuestion, stopping]);
  const stopWithFiles = async (options?: StopOptions): Promise<StopResult> => {
    setStopping(true);
    try {
      return await stopAndRestore(options);
    } finally {
      setStopping(false);
    }
  };
  const stopAndRestore = async (options?: StopOptions): Promise<StopResult> => {
    const result = await turn.stop(options);
    if (result.restoreText !== null && result.lostAttachments.length > 0) {
      // Only what the tray actually put back is off the list: a file it no
      // longer held (the thread was left and reopened while the answer ran,
      // or a retried send) is still named, never dropped silently.
      const { restored } = tray.restoreSent();
      const lost = [...result.lostAttachments];
      for (const name of restored) {
        const at = lost.indexOf(name);
        if (at !== -1) lost.splice(at, 1);
      }
      return { ...result, lostAttachments: lost, restoredAttachments: restored };
    }
    if (result.problem === null) tray.releaseSent();
    return result;
  };

  // "#": find an agent, add it (pinned to its version) and address it (1.1, online).
  const conversationNumericId = conversationRef === null ? null : String(conversationRef);
  const canManage = contractAtLeast1_1 && online && conversationNumericId !== null && projectId !== null && !isOfflineCopy(detail);
  const [trigger, setTrigger] = useState<ActiveTrigger | null>(null);
  const canAddAgent = canManage && detail !== undefined;
  const agentSearch = useAgents(trigger?.trigger === '#' && canAddAgent ? projectId : null, trigger?.query ?? '');
  const attached = target.ok && target.kind === 'agent' ? target.choices : [];
  // "~": the addressed agent's skills; "/": a model chat's toolkits, then their tools (text only).
  const toolkits: ToolkitOption[] = (detail?.participants ?? [])
    .filter((p) => p?.entity_name === 'toolkit')
    .flatMap((p) => {
      const toolkitId = parseObjectId(p.entity_meta?.id);
      const name = participantName(p) ?? '';
      return toolkitId === null || name === '' ? [] : [{ toolkitId, name }];
    });
  const skillVersion = target.ok && target.kind === 'agent' ? target.agent.versionId : null;
  const offerSkills = contractAtLeast1_1 && skillVersion !== null;
  const offerTools = contractAtLeast1_1 && target.ok && target.kind === 'model' && toolkits.length > 0;
  // "/skill": the project's skills, the conversation's pinned ones first (any chat that can take a skill, online).
  const offerSkillPicker = canManage && target.ok;
  const skills = useAgentSkills(projectId, skillVersion, trigger?.trigger === '~' && offerSkills);
  const slash = trigger?.trigger === '/' ? slashPhase(trigger.query, toolkits) : null;
  const skillPhase = trigger?.trigger === '/' && slash?.phase === 'skill';
  const projectSkills = useProjectSkills(projectId, offerSkillPicker && skillPhase);
  const pinnedSkills = useConversationSkills(projectId, conversationNumericId, offerSkillPicker && skillPhase);
  const tools = useToolkitTools(projectId, slash?.phase === 'tool' ? slash.toolkit.toolkitId : null, offerTools && slash?.phase === 'tool');
  const externalTriggers: TriggerChar[] = [
    ...(canAddAgent ? (['#'] as TriggerChar[]) : []),
    ...(offerSkills ? (['~'] as TriggerChar[]) : []),
    ...(offerTools || offerSkillPicker ? (['/'] as TriggerChar[]) : []),
  ];
  const suggestionState = ((): SuggestionState | null => {
    switch (trigger?.trigger) {
      case '#':
        return {
          loading: agentSearch.isLoading,
          message: agentSearch.error ? "Couldn't load agents." : null,
          items: (agentSearch.data ?? []).slice(0, 20).map(
            (a): Suggestion => ({
              key: `agent-${a.id}`,
              title: a.name,
              subtitle: a.description || 'Agent',
              badge: attached.some((c) => c.agentId === a.id) ? 'Attached' : 'Add',
            }),
          ),
        };
      case '~':
        return {
          loading: skills.isLoading,
          message: skills.data === null || skills.error ? 'No skills to offer here.' : skills.data?.length === 0 ? 'This agent has no skills.' : null,
          items: (skills.data ?? [])
            .filter((sk) => matches(sk.name, trigger.query))
            .map((sk) => ({ key: `skill-${sk.name}`, title: sk.name, subtitle: skillSubtitle(sk), initial: '~' })),
        };
      case '/':
        // Only what can be shown opens the strip: a path like "/etc/hosts" in a chat with no toolkits must not.
        if (slash?.phase === 'skill' && !offerSkillPicker) return null;
        if (slash?.phase === 'unknown_toolkit' && !offerTools) return null;
        if (slash?.phase === 'skill') {
          return {
            loading: projectSkills.isLoading,
            message: projectSkills.error ? "Couldn't load skills." : projectSkills.data?.length === 0 ? 'This project has no skills.' : null,
            items: skillRows(
              projectSkills.data ?? [],
              (pinnedSkills.data ?? []).flatMap((pin) => (pin.skill_id === undefined ? [] : [{ skillId: pin.skill_id, untrusted: pin.trust.state === 'untrusted' }])),
              slash.filter,
            ).map((row) => ({ key: row.key, title: row.title, subtitle: row.subtitle, badge: row.badge, initial: '~' })),
          };
        }
        if (slash?.phase === 'toolkit') {
          const skillsEntry = offerSkillPicker && skillsEntryMatches(slash.filter) ? [{ key: SKILLS_ENTRY_KEY, title: 'Skills', subtitle: 'Pick a skill for this chat', initial: '~' }] : [];
          return {
            items: [
              ...skillsEntry,
              ...(offerTools ? toolkits : [])
                .filter((t) => matches(t.name, slash.filter))
                .map((t) => ({ key: `toolkit-${t.toolkitId}`, title: t.name, subtitle: 'Toolkit', initial: '/' })),
            ],
          };
        }
        if (slash?.phase === 'tool') {
          return {
            loading: tools.isLoading,
            message: tools.data === null || tools.error ? "This toolkit's tools could not be listed." : null,
            items: (tools.data ?? [])
              .filter((t) => matches(t.name, slash.filter))
              .slice(0, 30)
              .map((t) => ({ key: `tool-${t.name}`, title: t.name, subtitle: t.description || slash.toolkit.name, initial: '/' })),
          };
        }
        return { items: [], message: 'No toolkit by that name in this conversation.' };
      default:
        return null;
    }
  })();
  const pickExternal = async (picked: ActiveTrigger, item: Suggestion): Promise<PickResult> => {
    if (picked.trigger === '~') return { insert: skillInsert(item.title) };
    if (picked.trigger === '/') {
      const phase = slashPhase(picked.query, toolkits);
      if (phase.phase === 'skill') return { insert: skillInsert(item.title) };
      if (phase.phase === 'toolkit' && item.key === SKILLS_ENTRY_KEY) return { insert: SKILLS_COMMAND };
      if (phase.phase === 'toolkit') {
        const toolkit = toolkits.find((t) => `toolkit-${t.toolkitId}` === item.key);
        return toolkit ? { insert: toolkitInsert(toolkit) } : { error: 'That toolkit is no longer here.' };
      }
      if (phase.phase === 'tool') return { insert: toolInsert(phase.toolkit, item.title) };
      return { error: 'No toolkit by that name in this conversation.' };
    }
    if (picked.trigger !== '#' || !canAddAgent || projectId === null || conversationNumericId === null || chosenKey === null) {
      return { error: 'That cannot be added here.' };
    }
    const agent = (agentSearch.data ?? []).find((a) => `agent-${a.id}` === item.key);
    if (!agent) return { error: 'That agent is no longer listed.' };
    const already = attached.find((c) => c.agentId === agent.id);
    if (already) {
      setTarget(chosenKey, already.participantId);
      // An agent already here is addressed by name (ADR-0050 7c) when there are several.
      return already.name && attached.length > 1
        ? { insert: `#${already.name} `, address: { participantId: already.participantId, name: already.name } }
        : { insert: '' };
    }
    try {
      const row = await addAgentParticipant(projectId, conversationNumericId, agent);
      setTarget(chosenKey, row.id);
      await queryClient.invalidateQueries({ queryKey: queryKeys.conversation(projectId, ref) });
      return { insert: '' };
    } catch (error) {
      return { error: participantErrorText(error) };
    }
  };
  const [peopleOpen, setPeopleOpen] = useState(false);
  const personalProjectId = usePersonalProjectId();
  // #4010: why an attached toolkit cannot run, read while the participants sheet is open.
  const newestSkipped = newestSkippedOf(messages);
  const toolkitIssues = useToolkitIssues(projectId, detail?.participants ?? NO_PARTICIPANTS, newestSkipped, personalProjectId, peopleOpen && online && !isOfflineCopy(detail));
  // Export (1.3, allow_share_out): the whole transcript to the share sheet.
  const canExport = contract13 && policy.allow_share_out && online && !isOfflineCopy(detail) && conversationNumericId !== null && projectId !== null;
  const [exporting, setExporting] = useState(false);
  const exportTranscript = async () => {
    if (!canExport || exporting || projectId === null || conversationNumericId === null) return;
    setExporting(true);
    setThreadNote(null);
    try {
      await shareTranscript(projectId, conversationNumericId);
    } catch (error) {
      setThreadNote(exportErrorText(error));
    } finally {
      setExporting(false);
    }
  };

  // Who answers, drawn left of every answer (§4.6, §5): the addressed agent's own icon; else, for
  // it (or a model chat), the Elitea mark; another agent of the conversation gets a monogram.
  const primaryParticipant = target.ok ? target.participantId : null;
  // Client contract 1.46 (issue 1835): every agent participant's avatar pack, read live and validated
  // once per conversation read (issue 1883), not per avatar per render.
  const avatarPacks = useMemo(
    () => (avatarPacksAvailable ? avatarPacksById(detail?.participants) : NO_PACKS),
    [avatarPacksAvailable, detail?.participants],
  );
  // The primary agent's icon (`icon_meta`) is its pack's still whenever Save wrote both: the pack
  // downloads that file already, so the icon is not downloaded a second time (issue 1882).
  const iconPath = agentVersion.data?.iconPath ?? null;
  const primaryStill = primaryParticipant !== null ? avatarPacks.get(primaryParticipant)?.slots.still?.url : undefined;
  const agentIcon = useAgentIconUri(
    targetAgent ? (targetAgent.agentProjectId ?? projectId) : null,
    iconPath !== null && iconPath === primaryStill ? null : iconPath,
  );
  // ADR-0050 decision 6: one avatar per list moves. The states are the live turn's, so only the
  // live reply can move; persisted answers show their still.
  const avatarStates = live && !live.settled ? (live.avatars ?? NO_AVATARS) : NO_AVATARS;
  const avatarNow = useAvatarClock(avatarStates);
  // ADR-0050 decision 6: the system's low-data state shows the still only (#1650).
  const dataSaver = useDataSaver();
  // The live reply is the participant its frames name (another agent of the conversation can answer),
  // else the conversation's own target.
  const liveParticipant = activeAnimatedParticipant(avatarStates, avatarNow) ?? primaryParticipant;
  const avatarFor = (participantId: ObjectId | null, name: string | null, newest = false) => {
    const primary = participantId === null || participantId === primaryParticipant;
    const label = name ?? (target.ok ? target.name : null) ?? 'Assistant';
    const motion = avatarMotion({ participantId: participantId ?? undefined, newest }, avatarStates, avatarNow, { reducedMotion: design.reduceMotion, dataSaver });
    // The answering participant's pack. The media url names its own project; the cache is the open
    // project's, so a switch drops it.
    const answerId = participantId ?? primaryParticipant;
    return (
      <PackAvatar
        projectId={projectId}
        pack={answerId !== null ? avatarPacks.get(answerId) : undefined}
        motion={motion}
        name={label}
        imageUri={primary ? agentIcon : null}
        mark={primary}
      />
    );
  };
  const [draft, setDraft] = useState<{ text: string; key: number } | null>(null);
  // New chat's first message: sent once, when the conversation can answer; a refusal returns the text to the composer.
  useFirstMessage({
    intent,
    ready: target.ok && canAddress && conversationUuid !== null && !turn.busy && inFront,
    send: (text) => sendWithFiles(text, null),
    onRefused: (text, problem) => {
      setDraft((current) => ({ text, key: (current?.key ?? 0) + 1 }));
      setThreadNote(problem);
    },
  });
  const list = useRef<ComponentRef<typeof FlatList<Row>>>(null);
  const [scrolledAway, setScrolledAway] = useState(false);

  if (!isConversationRef(ref)) return <StatusScreen title="Conversation not found" />;
  if (conversation.isLoading) {
    return (
      <View style={[styles.center, { backgroundColor: palette.background }]}>
        <ActivityIndicator color={palette.accent} />
      </View>
    );
  }
  if (conversation.error && !detail) {
    return (
      <StatusScreen title="Couldn't open this conversation" body="Check your connection and try again.">
        <Pressable accessibilityRole="button" onPress={() => void conversation.refetch()}>
          <Text variant="headline" tone="accent">
            Retry
          </Text>
        </Pressable>
      </StatusScreen>
    );
  }

  const rows: Row[] = [];
  // Inverted list: the first rows are the newest, at the bottom.
  for (const item of [...outbox].reverse()) rows.push({ kind: 'outbox', key: `outbox-${item.questionId}`, item });
  // Under the answer it is about (the list is inverted: pushed before the live rows is drawn below them).
  if (guardrail !== null) rows.push({ kind: 'guardrail', key: `guardrail-${guardrail.runId}`, found: guardrail });
  if (live && !live.settled) {
    // Steering messages go under the live answer (the list is inverted: pushed first is drawn lowest).
    const transcriptIds = new Set(messages.map((m) => m.id).filter((id): id is string => id !== null));
    const own = new Set(live.ownSteering ?? []);
    for (const item of steeringRows(live.turn.steering, transcriptIds).reverse()) {
      rows.push({ kind: 'steer', key: `steer-${item.id}`, item, own: own.has(item.id) });
    }
    rows.push({ kind: 'live_reply', key: `live-reply-${live.questionId}`, live });
    const lastUser = [...messages].reverse().find((m) => m.role === 'user');
    if (!live.continuation && lastUser?.text !== live.userText) {
      rows.push({ kind: 'live_user', key: `live-user-${live.questionId}`, text: live.userText, files: live.attachmentNames });
    }
  }
  // A regenerated answer is rewritten in place: its old text hides while the new one streams.
  const replacing = answerHiddenByRegeneration(live);
  // Consecutive agent-to-agent messages fold into one "Side conversation (n)" row (7e).
  const shownMessages = messages.filter((message) => !(replacing !== null && message.id === replacing));
  const folded = foldSideTalk(
    shownMessages.map((message) => ({ messageClass: message.messageClass ?? MESSAGE_CLASS.Human, message })),
    (row) => row.message.key,
  );
  for (const entry of folded.reverse()) {
    if (entry.kind === 'side_talk') rows.push({ kind: 'side_talk', key: entry.key, messages: entry.rows.map((r) => r.message) });
    else rows.push({ kind: 'persisted', key: entry.row.message.key, message: entry.row.message });
  }

  const pauseBlocks = pause !== null && pause.kind !== 'output_limit' && !(pause.kind === 'hitl' && pause.shape === 'fanout');
  const disabledReason = localWork.blockedReason
    ? localWork.blockedReason
    : pauseBlocks
    ? pause?.kind === 'auth'
      ? 'Skip the toolkit sign-in above, or continue in the web app.'
      : 'Waiting for your approval above.'
    : !conversationUuid
    ? 'This conversation cannot be messaged from mobile.'
    : !target.ok
      ? target.reason === 'several'
        ? 'This conversation has several models. Continue it in the web app.'
        : 'This conversation has no agent or model you can message from mobile.'
      : canAddress
        ? null
        : models.isLoading
          ? 'Loading the workspace model…'
          : 'This project has no model to chat with.';

  const targetName = target.ok ? target.name : null;
  const liveAuthor =
    liveParticipant === primaryParticipant
      ? targetName
      : (participantName((detail?.participants ?? []).find((p) => p.id === liveParticipant)) ?? targetName);
  // ADR-0061 decision 4c: "Running jira_get_issue", "Waiting for you" next to the live reply's avatar.
  const liveActivity = liveActivityLabel(avatarStates, liveParticipant, avatarNow, (id) =>
    participantName((detail?.participants ?? []).find((p) => p.id === id)) ?? undefined,
  );
  const pauseCard =
    pause && !(live && (live.turn.phase === 'sending' || live.turn.phase === 'streaming')) ? (
      <PauseCard
        key={`${pause.kind}:${pause.messageId ?? ''}`}
        pause={pause}
        target={pauseTarget}
        offline={!online}
        host={workspace ? displayHost(workspace.origin) : null}
        onContinue={turn.continueWith}
        onOpenWeb={webUrl ? () => void Linking.openURL(webUrl) : null}
      />
    ) : null;
  const empty = rows.length === 0 && pauseCard === null;
  const suggestions = targetAgent ? (agentVersion.data?.starters ?? []) : target.ok ? MODEL_CHAT_SUGGESTIONS : [];

  const title = detail?.name || 'Conversation';
  const headerActions: HeaderAction[] = [
    ...(canExport
      ? [{ id: 'export', icon: 'share' as const, label: 'Export conversation', disabled: exporting, busy: exporting, onPress: () => void exportTranscript() }]
      : []),
    ...(contractAtLeast1_1 && conversationNumericId !== null
      ? [{ id: 'people', icon: 'people' as const, label: 'Participants', onPress: () => setPeopleOpen(true) }]
      : []),
  ];

  return (
    <>
      {chrome === 'stack' ? (
        <Stack.Screen options={{ title, ...headerActionOptions(headerActions, design) }} />
      ) : (
        <PaneHeader title={title} actions={headerActions} />
      )}
      {projectId !== null && conversationNumericId !== null ? (
        <ParticipantsSheet
          visible={peopleOpen}
          onClose={() => setPeopleOpen(false)}
          projectId={projectId}
          conversationId={conversationNumericId}
          participants={detail?.participants ?? []}
          toolkitIssues={toolkitIssues}
          selfUserId={me}
          offline={!online}
          onChanged={() => void queryClient.invalidateQueries({ queryKey: queryKeys.conversation(projectId, ref) })}
          onAgentAdded={(participantId) => chosenKey !== null && setTarget(chosenKey, participantId)}
          // The update replaces the whole meta: no lead control without the meta that was read.
          conversationMeta={isOfflineCopy(detail) || detail?.meta == null ? undefined : detail.meta}
          // ADR-0061 Parity: a Local work thread's team, read-only, with where each agent runs.
          teamView={localWork.thread !== null}
          onAgentDelegations={
            delegationAvailable
              ? (agentId, name) => {
                  setPeopleOpen(false);
                  router.push({ pathname: '/agent-delegations/[id]', params: { id: agentId, name } });
                }
              : undefined
          }
          onAgentMemory={
            agentMemoryAvailable
              ? (agentId, name) => {
                  setPeopleOpen(false);
                  router.push({ pathname: '/agent-memory/[id]', params: { id: agentId, name } });
                }
              : undefined
          }
        />
      ) : null}
      <ThreadLayout
        jumpToLatest={scrolledAway && !empty ? () => list.current?.scrollToOffset({ offset: 0, animated: !design.reduceMotion }) : null}
        renderTranscript={(composerHeight) => (
          <>
            <OfflineNotice visible={isOfflineCopy(detail)} />
            <MonitoringNotice projectId={projectId} />
            <ForkedFromLink forkedFrom={forkedFrom} onOpen={openConversation} />
            {empty ? (
              <ChatEmptyState
                agentName={(target.ok && target.kind === 'agent' && target.needsChoice ? null : targetName) ?? 'your agent'}
                iconUri={agentIcon}
                welcome={agentVersion.data?.welcomeMessage ?? null}
                suggestions={disabledReason ? [] : suggestions}
                onSuggestion={(text) => setDraft((current) => ({ text, key: (current?.key ?? 0) + 1 }))}
                bottomInset={composerHeight}
              />
            ) : (
              <FlatList
                ref={list}
                inverted
                data={rows}
                keyExtractor={(row) => row.key}
                // Inverted: the "top" padding is the bottom edge, under the floating composer.
                contentContainerStyle={[styles.list, { paddingTop: composerHeight + design.space[2] }]}
                keyboardShouldPersistTaps="handled"
                keyboardDismissMode="interactive"
                onScroll={(event) => setScrolledAway(event.nativeEvent.contentOffset.y > 480)}
                scrollEventThrottle={100}
                // The pause card closes the transcript, inline after the newest answer (§4.7).
                ListHeaderComponent={pauseCard ?? undefined}
                renderItem={({ item }) => {
                  switch (item.kind) {
                    case 'side_talk':
                      return (
                        <SideTalkRow
                          messages={item.messages}
                          nameOf={(id) => participantName((detail?.participants ?? []).find((p) => p.id === id))}
                        />
                      );
                    case 'persisted': {
                      const message = item.message;
                      if (message.messageClass === MESSAGE_CLASS.System) return <SystemLine message={message} />;
                      const plan = planActions(message, {
                        shareOut: policy.allow_share_out,
                        contract13,
                        online: online && !isOfflineCopy(detail),
                        canSpeak: canReadAloud(),
                        canRegenerate: canRegenerate(message),
                        canFork: canFork(message),
                      });
                      return (
                        <PersistedMessage
                          message={message}
                          highlight={highlight}
                          opening={opener.opening}
                          onOpenFile={canOpenFiles ? (a) => void opener.open(a) : null}
                          tools={
                            message.id !== null
                              ? [
                                  ...markPausedSteps(traces.data?.get(message.id) ?? [], message.key === newest?.key ? persistedPause : null),
                                  ...subAgentSteps(message.subAgents ?? [], !message.isStreaming),
                                ]
                              : subAgentSteps(message.subAgents ?? [], !message.isStreaming)
                          }
                          onOpenTool={setOpenStep}
                          projectId={projectId}
                          online={online && !isOfflineCopy(detail)}
                          showNotices={message.failure !== undefined && (message.runId === undefined || message.runId !== live?.execution?.executionId)}
                          onActions={() => setActionsFor({ message, dislike: false })}
                          avatar={message.role === 'assistant' ? avatarFor(message.authorParticipantId, message.author) : undefined}
                          actions={
                            message.role === 'assistant' && (message.key === latestAnswerKey || screenReader) ? (
                              <AnswerActions
                                message={message}
                                plan={plan}
                                projectId={projectId}
                                reading={reading === message.key}
                                onReadAloud={() => readAloud(message.key, message.text)}
                                onStopReading={stopReading}
                                onRegenerate={() => void regenerate(message)}
                                onMore={() => setActionsFor({ message, dislike: false })}
                                onDislike={() => setActionsFor({ message, dislike: true })}
                                onNote={showToast}
                                loadRating={message.key === newestAnswer?.key}
                              />
                            ) : undefined
                          }
                        />
                      );
                    }
                    case 'live_user':
                      return (
                        <MessageBubble role="user" highlight={highlight} status={item.files.length > 0 ? `Attached: ${item.files.join(', ')}` : null}>
                          {item.text}
                        </MessageBubble>
                      );
                    case 'outbox':
                      return <QueuedMessage item={item.item} onSendAgain={turn.send} />;
                    case 'steer':
                      return (
                        <SteeringMessage
                          item={item.item}
                          own={item.own}
                          onEdit={turn.editSteering}
                          onRemove={turn.removeSteering}
                          onStopAndSend={contract13 && online && turn.canStop ? () => void stopWithFiles({ sendSteering: true }) : null}
                        />
                      );
                    case 'live_reply':
                      return (
                        <LiveReply
                          live={item.live}
                          author={liveAuthor}
                          avatar={avatarFor(liveParticipant, liveAuthor, true)}
                          onRetry={localWork.blockedReason === null ? turn.retry : null}
                          onReconnect={turn.reconnect}
                          onDismiss={turn.dismiss}
                          onOpenTool={setOpenStep}
                          usageAvailable={contract13}
                          noticeExplains={guardrail?.explainsFailure ?? false}
                          activity={liveActivity}
                        />
                      );
                    case 'guardrail':
                      return <GuardrailNoticeRows notices={item.found.notices} blocked={item.found.blocked} cap={item.found.cap ?? null} />;
                  }
                }}
              />
            )}
          </>
        )}
        floating={
          <>
            <Toast toast={toast} onHide={hideToast} />
            {reading !== null ? (
              <GlassSurface radius={design.radius.pill} floating style={styles.reading}>
                <Icon name="readAloud" size={18} tone="accent" />
                <Text variant="subheadline" accessibilityLiveRegion="polite">
                  Reading aloud…
                </Text>
                <IconButton icon="stop" variant="tonal" size={32} iconSize={14} accessibilityLabel="Stop reading aloud" onPress={stopReading} />
              </GlassSurface>
            ) : null}
            {localWork.thread !== null && localWork.thread.executor !== 'local' && (localWork.thread.executor === 'cloud' || localWork.canErase) ? (
              <CloudExecutorNotice
                executor={localWork.thread.executor}
                canTakeBack={localWork.canTakeBack}
                canErase={localWork.canErase}
                takeBackRequested={localWork.takeBackRequested}
                requesting={localWork.requesting}
                erasing={localWork.erasing}
                onTakeBack={localWork.takeBack}
                onErase={localWork.erase}
                credentialTitle={localWork.credentialTitle}
                onChooseCredential={() => {
                  if (localWork.conversationId !== null) router.push({ pathname: '/pr-credential', params: { id: localWork.conversationId } });
                }}
              />
            ) : null}
            {turn.steeringOffer !== null ? (
              <SteeringOfferNote
                text={turn.steeringOffer}
                onSend={async () => {
                  const problem = await turn.sendSteeringOffer();
                  if (problem !== null) setThreadNote(problem);
                  return problem;
                }}
                onDismiss={turn.dismissSteeringOffer}
              />
            ) : null}
            {threadNote ? (
              <Pressable accessibilityRole="button" accessibilityHint="Dismisses the note" onPress={() => setThreadNote(null)} style={styles.noteWrap}>
                <GlassSurface radius={design.radius.md} floating style={styles.note} testID={`thread-note-${threadNote.kind}`}>
                  <Icon name={threadNote.kind === 'error' ? 'error' : 'info'} size={18} tone={threadNote.kind === 'error' ? 'danger' : 'secondary'} />
                  <Text
                    variant="footnote"
                    tone={threadNote.kind === 'error' ? 'danger' : 'secondary'}
                    accessibilityRole={threadNote.kind === 'error' ? 'alert' : undefined}
                    style={styles.flex}>
                    {threadNote.text}
                  </Text>
                  <Icon name="close" size={14} tone="secondary" />
                </GlassSurface>
              </Pressable>
            ) : null}
          </>
        }
        composer={
          <Composer
            // Siri "Ask <agent>": the question waits in the input for the user to send it.
            initialText={typeof prefill === 'string' ? prefill.slice(0, MAX_PREFILL) : null}
            placeholder={targetName && !(target.ok && target.kind === 'agent' && target.needsChoice) ? `Message ${targetName}…` : 'Message'}
            draft={draft}
            unsentKey={projectId !== null && ref !== '' ? draftKey(projectId, ref) : null}
            disabledReason={disabledReason}
            busy={turn.busy}
            people={people}
            agents={addressable}
            hint={
              steeringWait ??
              (turn.canSteer
                ? 'The agent reads your message at its next step.'
                : turn.busy && live?.steeringUnsupported === true
                  ? STEERING_NOT_SUPPORTED_TEXT
                  : (deletedToolkits ?? mentionHint))
            }
            externalTriggers={externalTriggers}
            onTriggerChange={setTrigger}
            externalSuggestions={suggestionState}
            onPickExternal={pickExternal}
            accessory={
              (target.ok && target.kind === 'agent' && target.choices.length > 1 && chosenKey !== null) || trayItems.length > 0 || documentScan.phase === 'preparing' ? (
                <>
                  {target.ok && target.kind === 'agent' && target.choices.length > 1 && chosenKey !== null ? (
                    <TargetChip
                      current={target.agent}
                      choices={target.choices}
                      onChoose={(id) => setTarget(chosenKey, id)}
                      unchosen={target.needsChoice}
                      viaLead={target.viaLead}
                      leadParticipantId={floor.leadParticipantId}
                      open={chipOpen}
                      onOpenChange={setChipOpen}
                    />
                  ) : null}
                  <AttachmentTrayView
                    items={trayItems}
                    pending={documentScan.phase === 'preparing' ? { name: 'Scan', meta: 'Preparing…' } : null}
                    onRemove={(id) => tray.remove(id)}
                    onRetry={(id) => tray.retry(id)}
                  />
                </>
              ) : null
            }
            allowEmptyText={trayItems.length > 0}
            leading={<AttachButton disabledReason={attachReason} scan={documentScan.source} onPick={(source) => void pickInto(source)} onBlocked={showToast} />}
            onSend={({ text, mentions, addressedTo }) => sendWithFiles(text, mentions, addressedTo)}
            onStop={contract13 && online && turn.canStop ? stopWithFiles : null}
            steer={turn.canSteer}
            dictation={dictation}
            autoDictate={then === 'dictate' && dictation}
          />
        }
      />
      <ImageViewer uri={opener.viewer?.uri ?? null} name={opener.viewer?.name ?? ''} onClose={opener.closeViewer} />
      <ToolDetailSheet step={openStep} projectId={projectId} onClose={() => setOpenStep(null)} />
      <MessageActionsSheet
        message={actionsFor?.message ?? null}
        startWithDislike={actionsFor?.dislike ?? false}
        plan={actionPlan}
        projectId={projectId}
        onClose={() => setActionsFor(null)}
        onRegenerate={(message) => void regenerate(message)}
        onFork={(message) => void forkFrom(message)}
        onReadAloud={(message) => readAloud(message.key, message.text)}
      />
    </>
  );
}

const NO_AVATARS: AvatarStates = {};
const NO_PACKS: ReadonlyMap<ObjectId, AvatarPack> = new Map();

const styles = StyleSheet.create({
  flex: { flex: 1 },
  center: { flex: 1, alignItems: 'center', justifyContent: 'center' },
  list: { paddingBottom: 8 },
  reading: { flexDirection: 'row', alignItems: 'center', gap: 10, paddingStart: 14, paddingEnd: 6, paddingVertical: 6 },
  noteWrap: { alignSelf: 'stretch' },
  note: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingHorizontal: 12, paddingVertical: 10 },
});

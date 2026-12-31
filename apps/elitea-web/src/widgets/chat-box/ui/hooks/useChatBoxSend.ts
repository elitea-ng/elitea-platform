import { useEditorTestTransport } from './useEditorTestTransport';
import type { ChatBoxProps } from '../ChatBox.types';
/** Binds ChatBox send, continuation, and regeneration to the REST/SSE transport. */
import { useCallback, useMemo, useState } from "react";

import { useBuilderResultRefresh, useChatStreamTransport, type ChatMessage, type ReattachableTurn } from "@/features/chat-messages";
import { conversationApi, contextManagementApi } from "@/entities/conversation";
import { getExecutionTokens } from "@/features/mcps";
import { getConfig } from "@/shared/config";
import { settleCanvasSaves } from "@/shared/lib/canvasSaveGate";
import type { ExecutionEventData } from "@/shared/api/sse";
import { t } from "@/shared/i18n";

import { pickId } from "../ChatBox.helpers";
import { useOneConversationCreate } from "./useOneConversationCreate";
import { NO_STREAM_TRANSPORT, type StreamStartOutcome } from "./useChatBoxHandlers.helpers";
import {
  adhocParticipants,
  buildChatStreamContext,
  buildRegenerateBody,
  buildPeopleMessageBody,
  buildStartBody,
  creationMeta,
  internalToolsSaveFailure,
  resolveSendLlmSettings,
  resolveSendModelName,
  resolveStartContract,
  sendAgainWithoutGrant,
  type SendDeps,
  type UploadAttachmentsOutcome,
} from "./useChatBoxSend.helpers";
import { addressedIdsOf, isPeopleOnlyPayload, NO_TARGET, startParticipantId, targetForAddressed, type ResolvedTarget } from "./useChatBoxSend.floor";
import { useResolveSendUnattendedGrant } from "./useChatBoxSend.unattended";
import { useChatStreamNotice, type ChatStreamNotice } from "./useChatStreamNotice";
import type { ChatId, ProjectId } from '@elitea/client-core/ids';

/** @public Params for `useChatBoxSend`. */
export interface UseChatBoxSendParams {
  readonly editorTest?: NonNullable<ChatBoxProps['extensions']>['editorTest'];
  readonly deps: SendDeps;
  readonly getInternalToolsForSend?: () => Promise<readonly string[]>;
  /** Model settings the composer resolved; forwarded as the turn's `llm_settings`. */
  readonly llmSettings?: Readonly<Record<string, unknown>> | undefined;
  /**
   * The selected model. Passed as the object rather than a pre-read name so the
   * optional chain lives here — reading it at the ChatBox call site pushed that
   * component over its complexity budget.
   */
  readonly model?: { readonly name?: string | undefined; readonly projectId?: string | undefined } | null | undefined;
  /** The picker's project for a configured model saved with no project id. */
  readonly configuredModelProjectId?: ProjectId | undefined;
  readonly setChatHistory: (
    updater: (prev: readonly ChatMessage[]) => readonly ChatMessage[],
  ) => void;
  /**
   * The conversation on screen. The transport closes a stream whose owning
   * conversation is no longer this one and drops its frames — without it, a
   * run started in conversation A keeps writing into whichever conversation
   * the (never-unmounted) ChatBox switches to (#328).
   */
  readonly conversationUuid?: string | undefined;
  /** The transcript on screen for the ownership guard (`useScreenConversationKey`); the uuid when absent. */
  readonly screenKey?: string | undefined;
  readonly projectId: ProjectId | undefined;
  readonly projectIdString: string | undefined;
  /**
   * The agents/test-panel host, which seeds no ad-hoc participants.
   *
   * It does NOT pick the execution contract any more: the sole `<ChatBox>`
   * call site never sets it, so the contract has to come from the participant
   * the turn addresses (`resolveStartContract`).
   */
  readonly isAgentsPage?: boolean | undefined;
  /** The signed-in user, for the ad-hoc turn's `user` participant. */
  readonly userId?: string | undefined;
  /** The participant an unaddressed message goes to, resolved once by `useResolvedTarget` (ADR-0050 D7c, issue 1859). */
  readonly target?: ResolvedTarget | undefined;
  readonly participants?: readonly unknown[] | undefined;
  readonly userName?: string | undefined;
  readonly userAvatar?: string | undefined;
  /** Graph frames, for a host that also renders a run timeline (the pipeline editor's canvas). Passed straight to `useChatStreamTransport`, which owns the WHICH-frames filter (`shouldForwardAgentEvent`); no second gate here, which would only be a copy that could drift. */
  readonly onAgentEvent?: ((frame: ExecutionEventData) => void) | undefined;
  /** The `unattended` field of the next start (ADR-0045), read at each send; undefined while "Run to completion" is off. */
  readonly unattended?: (() => Readonly<Record<string, unknown>> | undefined) | undefined;
  /** Steering frames of the owned run (contract 1.27), passed to the transport. */
  readonly onSteerEvent?: ((event: string, frame: ExecutionEventData) => void) | undefined;
  /** When defined and not on an agent editor surface, sends unpinned turns with `orchestrator: { enabled }`. */
  readonly orchestratorEnabled?: boolean | undefined;
}

/** @public */
export interface UseChatBoxSendResult {
  /**
   * Start the run over REST and subscribe to its stream. `started` ⇒ this
   * transport owns the run and `chat_predict` must NOT also be emitted.
   */
  readonly startStreamedExecution: (params: {
    readonly conversationUuid: string;
    readonly payload: Record<string, unknown>;
  }) => Promise<StreamStartOutcome>;
  /**
   * Resume a PAUSED run over REST and re-subscribe to its stream.
   *
   * `started` ⇒ the route accepted the resume and `chat_continue_predict`
   * must NOT also be emitted; a second resume runs the agent twice.
   */
  readonly continueStreamedExecution: (params: {
    readonly conversationUuid: string;
    readonly contract: string;
    readonly body: Record<string, unknown>;
  }) => Promise<StreamStartOutcome>;
  readonly regenerateStreamedExecution: (params: {
    readonly messageId: string;
    readonly questionId: string;
    readonly question: string;
    readonly updatedItems?: readonly unknown[] | undefined;
    /** The participant the question went to (its `participantId`): Main lets only that agent regenerate the answer. */
    readonly participantId?: string | undefined;
  }) => Promise<StreamStartOutcome>;
  readonly isStreaming: boolean;
  readonly isStopping: boolean;
  readonly streamNotice: ChatStreamNotice; readonly retryStream: () => void; // the lost-connection state and its Retry (#4861)
  /**
   * Observe a turn that was in flight when the page loaded (#6654). `false`
   * ⇒ nothing was opened: no project or conversation, or a run is owned.
   */
  readonly reattachStreamedExecution: (turn: ReattachableTurn) => boolean;
  /**
   * The user pressed Stop: cancel the run server-side and close its stream.
   * A no-op when this transport does not own the current run, so it is safe to
   * call alongside the socket-era `stopStreaming`.
   */
  readonly stopStreamedExecution: () => void;
  /** The answer that the owned run writes (project + `response_message_id`), or `null`. */
  readonly streamTarget: () => { readonly projectId: ProjectId; readonly messageGroupUuid: string } | null;
  readonly createConversationForSend: (
    question: string,
  ) => Promise<
    { readonly id?: string } | undefined
  >;
  readonly uploadAttachmentsForSend: (
    conversationId: ChatId,
    files: readonly File[],
  ) => Promise<{
    readonly success: boolean;
    readonly uploaded: UploadAttachmentsOutcome["uploaded"];
  }>;
}

export function useChatBoxSend(
  params: UseChatBoxSendParams,
): UseChatBoxSendResult {
  const { setChatHistory, projectId, projectIdString, isAgentsPage, getInternalToolsForSend, unattended } = params;
  const modelRequest = useMemo(
    () => ({
      modelName: resolveSendModelName(params.llmSettings, params.model?.name),
      llmSettings: resolveSendLlmSettings(params.llmSettings, params.model, params.configuredModelProjectId),
    }),
    [params.llmSettings, params.model, params.configuredModelProjectId],
  );
  // The composer's target and the roster an address picks from (one dependency for the start callback's budget).
  const { target = NO_TARGET } = params;
  const routing = useMemo(
    () => ({
      target,
      participants: params.participants,
      orchestratorEnabled: !isAgentsPage ? params.orchestratorEnabled : undefined,
    }),
    [target, params.participants, isAgentsPage, params.orchestratorEnabled],
  );
  // The participant the last turn went to: its answer keeps that identity, even when the message addressed another agent or the history moves the target mid-turn.
  const [turn, setTurn] = useState<{ readonly conversationUuid: string; readonly target: ResolvedTarget }>();
  const answerer = turn !== undefined && turn.conversationUuid === params.conversationUuid ? turn.target : target;
  const onContextChanged = contextManagementApi.useRefreshStatus();
  const screenKey = 'screenKey' in params ? params.screenKey : params.conversationUuid;
  const streamNotice = useChatStreamNotice();
  const transport = useChatStreamTransport({
    onContextChanged, onStreamError: streamNotice.onStreamError, onConnectionChange: streamNotice.onConnectionChange,
    onToolSettled: useBuilderResultRefresh(),
    setChatHistory,
    ...(screenKey !== undefined ? { conversationUuid: screenKey } : {}),
    context: buildChatStreamContext({ ...params, target: answerer }),
    onAgentEvent: params.onAgentEvent, onSteerEvent: params.onSteerEvent,
  });
  const { startDetailed, resumeDetailed, regenerateDetailed } = transport;
  const requireTestTransport = useEditorTestTransport(params.editorTest, transport);
  const resolveUnattendedGrant = useResolveSendUnattendedGrant(projectIdString, unattended);

  const startStreamedExecution = useCallback(
    async ({
      conversationUuid,
      payload,
    }: {
      readonly conversationUuid: string;
      readonly payload: Record<string, unknown>;
    }): Promise<StreamStartOutcome> => {
      if (projectId === undefined) return requireTestTransport(NO_STREAM_TRANSPORT);
      // A message for people alone starts no turn: no model, agent or stream, and nothing to fall back to.
      if (isPeopleOnlyPayload(payload)) return requireTestTransport(await startDetailed({ projectId, conversationUuid, contract: conversationApi.contracts.application, body: buildPeopleMessageBody({ payload }) }));
      // A canvas save still in flight lands first: the turn reads the
      // canvas's newest version into its history (shared/lib/canvasSaveGate).
      await settleCanvasSaves();
      const toolsFailure = await internalToolsSaveFailure(getInternalToolsForSend);
      if (toolsFailure) return toolsFailure;
      // The contract comes from the PARTICIPANT this turn addresses, never
      // from a page flag. The sole `<ChatBox>` call site passes no
      // `isAgentsPage`. Deriving it from that flag therefore sent every turn
      // — including one addressed to an agent — as `agent.execute.adhoc.v1`.
      // That resolver joins on `entity_name='dummy'` and answers 422 for an
      // agent participant.
      const sendTarget = targetForAddressed(routing.target, routing.participants, addressedIdsOf(payload["addressedTo"])); // ADR-0050 7c
      const orchestratorFlag = routing.orchestratorEnabled;
      const contract = resolveStartContract(sendTarget.participant, orchestratorFlag);
      const isApplicationTurn = contract === conversationApi.contracts.application;
      if (
        (sendTarget.participant as { readonly entity_name?: unknown } | null | undefined)
          ?.entity_name === "user"
      )
        return requireTestTransport(NO_STREAM_TRANSPORT);
      const targetParticipantId = sendTarget.participantId;
      const grant = await resolveUnattendedGrant(sendTarget.participant);
      const bodyParams = {
        mcpTokens: await getExecutionTokens(projectIdString),
        payload,
        ...modelRequest,
        isApplicationTurn,
        ...(orchestratorFlag !== undefined ? { orchestratorEnabled: orchestratorFlag } : {}),
        // An address the composer's target is not part of goes to the first addressee.
        participantId: startParticipantId({ isApplicationTurn, redirected: sendTarget !== routing.target, payloadParticipantId: payload["participant_id"], targetParticipantId }),
      };
      const body = buildStartBody({ ...bodyParams, unattended: grant });
      // No body can satisfy this contract (an agent turn with no addressable
      // participant). The socket fallback takes it rather than a POST that is
      // certain to be refused.
      if (body === undefined) return requireTestTransport(NO_STREAM_TRANSPORT);
      setTurn({ conversationUuid, target: sendTarget });
      const start = (startBody: Record<string, unknown>) =>
        startDetailed({ projectId, conversationUuid, contract, body: startBody });
      const outcome = await start(body);
      // ADR-0045: "Run to completion" is on by default, but an administrator
      // can turn grants off. Then the control hides for this page load. A
      // grant with only the continue parts goes once more without the grant
      // (an older Main refuses it); a grant that names sensitive tools shows
      // the refusal, because the person asked for those answers.
      if (!sendAgainWithoutGrant(outcome, grant)) return requireTestTransport(outcome);
      const retry = buildStartBody({ ...bodyParams, unattended: undefined });
      return requireTestTransport(retry === undefined ? outcome : await start(retry));
    },
    [
      requireTestTransport,
      startDetailed,
      projectId,
      projectIdString,
      modelRequest,
      getInternalToolsForSend,
      routing,
      resolveUnattendedGrant,
    ],
  );

  const continueStreamedExecution = useCallback(
    async ({
      conversationUuid,
      contract,
      body,
    }: {
      readonly conversationUuid: string;
      readonly contract: string;
      readonly body: Record<string, unknown>;
    }): Promise<StreamStartOutcome> => {
      if (projectId === undefined) return requireTestTransport(NO_STREAM_TRANSPORT);
      // Every contract keeps the route's own answer. Collapsing it to a boolean
      // turned a 422 for a HITL, authorization or output-limit resume into
      // "no transport", so the handlers never saw `rejected` and reported a
      // missing chat connection instead of the server's reason.
      return requireTestTransport(await resumeDetailed({ projectId, conversationUuid, contract, body }));
    },
    [resumeDetailed, projectId, requireTestTransport],
  );

  const regenerateStreamedExecution = useCallback(
    async (input: {
      readonly messageId: string;
      readonly questionId: string;
      readonly question: string;
      readonly updatedItems?: readonly unknown[] | undefined;
      readonly participantId?: string | undefined;
    }): Promise<StreamStartOutcome> => {
      if (projectId === undefined || params.conversationUuid === undefined)
        return requireTestTransport(NO_STREAM_TRANSPORT);
      await settleCanvasSaves();
      const toolsFailure = await internalToolsSaveFailure(getInternalToolsForSend);
      if (toolsFailure) return toolsFailure;
      // The agent the question went to answers again, not the composer's target now (Main refuses another).
      const answeredBy = targetForAddressed(routing.target, routing.participants, addressedIdsOf([input.participantId]));
      const isApplicationTurn =
        resolveStartContract(answeredBy.participant) === conversationApi.contracts.application;
      const body = buildRegenerateBody({
        mcpTokens: await getExecutionTokens(projectIdString),
        conversationUuid: params.conversationUuid,
        projectId: projectIdString,
        responseMessageId: input.messageId,
        questionId: input.questionId,
        question: input.question,
        ...modelRequest,
        isApplicationTurn,
        participantId: answeredBy.participantId,
        ...(input.updatedItems !== undefined
          ? { updatedItems: input.updatedItems }
          : {}),
      });
      if (body === undefined) return requireTestTransport(NO_STREAM_TRANSPORT);
      setTurn({ conversationUuid: params.conversationUuid, target: answeredBy });
      // Verbatim, not collapsed to a boolean — see `regenerateStreamedWithRetry`
      // (`useChatBoxHandlers.regenerate.ts`) for the one refusal it carries.
      return requireTestTransport(await regenerateDetailed({
        projectId,
        conversationUuid: params.conversationUuid,
        responseMessageId: input.messageId,
        body,
      }));
    },
    [
      regenerateDetailed,
      requireTestTransport,
      projectId,
      projectIdString,
      params.conversationUuid,
      routing,
      modelRequest,
      getInternalToolsForSend,
    ],
  );

  const { deps } = params;
  const createConversationOnce = useCallback(
    async (question: string) => {
      if (params.editorTest) throw new Error('A validated Test context is required.');
      const internalTools = await getInternalToolsForSend?.();
      const created = await deps.createConversation({
        name:
          question.slice(0, 50) ||
          t("widgets.chatBox.defaultConversationName", "New Chat"),
        isPrivate: true,
        meta: creationMeta(modelRequest.llmSettings, internalTools),
        ...(!isAgentsPage && modelRequest.modelName ? {
          participants: adhocParticipants({ userId: params.userId, modelName: modelRequest.modelName, llmSettings: modelRequest.llmSettings }),
        } : {}),
      });
      if (!created) return undefined;

      if (!isAgentsPage && !modelRequest.modelName) {
        // The conversation still exists when no model is available. Its blank
        // responder cannot supply model settings for a REST turn.
        console.warn(
          "[useChatBoxSend] no model is selected: created an ad-hoc conversation with no model settings, so its REST turns cannot resolve",
        );
      }
      return pickId(created);
    },
    [
      deps,
      params.editorTest,
      isAgentsPage,
      modelRequest,
      params.userId,
      getInternalToolsForSend,
    ],
  );
  const createConversationForSend = useOneConversationCreate(createConversationOnce, params.conversationUuid); // #3077

  const uploadAttachmentsForSend = useCallback(
    async (conversationId: ChatId, files: readonly File[]) => {
      const cfg = getConfig();
      if (cfg.status !== "ok" || projectId === undefined) return { success: true, uploaded: [] };
      const outcome = await deps.uploadAttachments({ baseUrl: cfg.config.vite_server_url, projectId: String(projectId), conversationId: String(conversationId), attachments: files });
      return { success: outcome.success, uploaded: outcome.uploaded };
    },
    [deps, projectId],
  );

  const { reattach } = transport;
  const conversationUuid = params.conversationUuid;
  const reattachStreamedExecution = useCallback(
    (turn: ReattachableTurn): boolean => {
      if (projectId === undefined || conversationUuid === undefined) return false;
      return reattach({
        projectId, conversationUuid, executionId: turn.executionId, responseMessageId: turn.messageId, questionId: turn.questionId,
        ...(turn.replay ? { replay: turn.replay } : {}),
      });
    },
    [projectId, conversationUuid, reattach],
  );

  return {
    startStreamedExecution, continueStreamedExecution, regenerateStreamedExecution, reattachStreamedExecution,
    isStreaming: transport.isStreaming, isStopping: transport.isStopping, streamNotice, retryStream: transport.retryStream, stopStreamedExecution: transport.stop, streamTarget: transport.runTarget,
    createConversationForSend, uploadAttachmentsForSend,
  };
}

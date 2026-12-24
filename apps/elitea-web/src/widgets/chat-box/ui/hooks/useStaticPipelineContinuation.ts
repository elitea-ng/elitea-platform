/** Explicit static actions use durable REST only; observer attachment remains read-only. */
import { useCallback, useRef, useState } from "react";
import type { Dispatch, SetStateAction } from "react";
import type { BlockedNotice } from "@elitea/client-core/stream";
import {
  currentStaticPause,
  staticPauseKey,
  staticContinuationBody,
  consumeStaticPause,
  STATIC_CONTINUATION_CONTRACT,
  type ChatMessage,
} from "@/features/chat-messages";
import type { EditorTestRun } from "@/shared/api/generated/model";
import { blockedNoticeHeadline } from "@/shared/ui/BlockedNotice";
import type { UseChatBoxSendResult } from "./useChatBoxSend";
import { wireIdOrNone, type ProjectId } from '@elitea/client-core/ids';
export interface StaticContinuationParams {
  readonly messages: readonly ChatMessage[];
  readonly setChatHistory: Dispatch<SetStateAction<readonly ChatMessage[]>>;
  readonly projectId: ProjectId | undefined;
  readonly conversationUuid: string | undefined;
  readonly continueExecution: UseChatBoxSendResult["continueStreamedExecution"];
  readonly restoredRun?:
    | {
        readonly run: EditorTestRun;
        readonly projectId: ProjectId;
        readonly conversationUuid: string;
      }
    | undefined;
  readonly isStreaming: boolean;
}
function submissionIdentity(
  params: StaticContinuationParams,
  key: string | undefined,
) {
  const pause = params.isStreaming
    ? undefined
    : currentStaticPause(params.messages, params.restoredRun?.run);
  if (
    !pause ||
    !params.conversationUuid ||
    JSON.stringify([
      params.projectId,
      params.conversationUuid,
      staticPauseKey(pause),
    ]) !== key
  )
    return;
  const projectId = wireIdOrNone(params.projectId);
  if (projectId === undefined) return;
  return { pause, projectId, conversationUuid: params.conversationUuid };
}
/**
 * The text of a refused static continuation: the refusal body's blocked
 * notice in its words when it carried one (an active suspension, issue
 * 3510), else the server's message. The controls show one line of text.
 */
function refusalText(message: string, blockedNotice: BlockedNotice | undefined): string {
  return blockedNotice === undefined ? message : blockedNoticeHeadline(blockedNotice);
}

export function useStaticPipelineContinuation(
  params: StaticContinuationParams,
) {
  const latest = useRef(params);
  latest.current = params;
  const inFlight = useRef(false);
  const [busy, setBusy] = useState(false),
    [error, setError] = useState<string>();
  const restoredMatches =
    !params.restoredRun ||
    (String(params.restoredRun.projectId) === String(params.projectId) &&
      params.restoredRun.conversationUuid === params.conversationUuid);
  const pause =
    params.isStreaming || !restoredMatches
      ? undefined
      : currentStaticPause(params.messages, params.restoredRun?.run);
  const key = pause
    ? JSON.stringify([
        params.projectId,
        params.conversationUuid,
        staticPauseKey(pause),
      ])
    : undefined;
  /** Resolves `true` only once the durable continuation has started. */
  const submit = useCallback(
    async (text: string, selected: readonly string[]): Promise<boolean> => {
      const active = latest.current;
      const identity = submissionIdentity(active, key);
      if (inFlight.current || !identity) return false;
      const { pause: current, projectId } = identity;
      let body;
      try {
        body = staticContinuationBody(
          current,
          projectId,
          identity.conversationUuid,
          text,
          selected,
        );
      } catch (e) {
        setError(e instanceof Error ? e.message : "Invalid continuation.");
        return false;
      }
      inFlight.current = true;
      setBusy(true);
      setError(undefined);
      try {
        const result = await active.continueExecution({
          conversationUuid: identity.conversationUuid,
          contract: STATIC_CONTINUATION_CONTRACT,
          body,
        });
        if (result.started) {
          active.setChatHistory((history) =>
            consumeStaticPause(history, current, selected),
          );
          return true;
        } else {
          setError(
            result.reason === "rejected"
              ? refusalText(result.message, result.blockedNotice)
              : "Durable static continuation is unavailable.",
          );
          if (result.reason === "rejected")
            active.setChatHistory((history) =>
              history.map((message) =>
                message.staticPause &&
                staticPauseKey(message.staticPause) === staticPauseKey(current)
                  ? { ...message, staticPause: undefined }
                  : message,
              ),
            );
        }
      } catch {
        setError("Continuation failed. Retry when the service is available.");
      } finally {
        inFlight.current = false;
        setBusy(false);
      }
      return false;
    },
    [key],
  );
  return { pause, key, busy, error, submit };
}

/**
 * lib/chatStreamTurnFrames.ts — the turn-lifecycle family.
 *
 * Owns everything that moves the assistant bubble itself through a turn:
 * `start_task`/`agent_start`, `agent_llm_start`, the three chunk flavours,
 * `agent_llm_end` (including its end-of-turn `thinking_steps` fan-out),
 * `agent_response`, `references`, `pipeline_finish` and the three failure
 * frames. It is a separate file because `chatStreamReducer.ts` was 1,181 lines
 * and §3.5 caps a file at 400 with no warning tier — that is the whole reason;
 * the cases and their comments are the originals, moved unchanged.
 */
import { appendToolOutputChunk } from './toolOutputChunks';
import { convertJsonToString } from '@/shared/lib/json';
import { TOOL_ACTION_TYPES, ToolActionStatus } from '@/shared/lib/chat';

import { applyThinkingStep, isEmptyTransition, settlePrimaryLlmAction } from './chatStreamThinkingFrames';
import { normalizeExecutionHierarchy } from './executionHierarchy';
import { applyReasoningDelta, reasoningActionId, settleReasoning, splitWholeResponse } from './chatStreamReasoning';
import {
  createAssistantMessage,
  replaceAt,
  threadIdOf,
  type ChatStreamContext,
  type ToolAction,
} from './chatStreamShared';

import type { ChatMessage } from './convertMessagesToChatHistory';
import { SocketMessageType, type ChatStreamFrame } from './chatStreamFrame';
import { blockedNoticeOf } from '@elitea/client-core/stream';

/** The frame's text, in the baseline's two flavours: fenced for whole responses, raw for chunks. */
function frameText(frame: ChatStreamFrame, inBlock: boolean): string {
  if (frame.content === undefined || frame.content === null) return '';
  return convertJsonToString(frame.content, inBlock);
}

/** A thinking step of a pipeline's LLM node. */
function isPipelineLlmNodeStep(step: NonNullable<NonNullable<ChatStreamFrame['response_metadata']>['thinking_steps']>[number]): boolean {
  const nodeType = step.message?.response_metadata?.metadata?.['node_type'] ?? step.metadata?.['node_type'];
  return nodeType === 'llm' || nodeType === 'llm_node';
}

/**
 * A turn is finished when the model reports why it stopped. The baseline gates
 * on `response_metadata.finish_reason` for exactly this
 * (hooks.js AgentResponse), rather than on the frame type, because a response
 * frame also arrives mid-turn for intermediate agent output.
 */
function isFinalResponse(frame: ChatStreamFrame): boolean {
  return Boolean(frame.response_metadata?.finish_reason);
}

const ANSWER_LIFECYCLE_FRAMES = new Set<string>([
  SocketMessageType.StartTask,
  SocketMessageType.AgentStart,
  SocketMessageType.AgentLlmStart,
  SocketMessageType.AgentLlmChunk,
  SocketMessageType.Chunk,
  SocketMessageType.AIMessageChunk,
  SocketMessageType.AgentResultChunk,
  SocketMessageType.AgentResponse,
  SocketMessageType.PipelineFinish,
]);

/**
 * Reduce one turn-lifecycle frame, or return `undefined` for a frame this
 * family does not own so the dispatcher can offer it to the next one.
 */
export function reduceTurnFrame(
  history: readonly ChatMessage[],
  frame: ChatStreamFrame,
  type: string,
  context: ChatStreamContext,
  index: number,
): readonly ChatMessage[] | undefined {
  const hierarchy = normalizeExecutionHierarchy(
    frame.response_metadata,
    frame.response_metadata?.metadata,
    frame.response_metadata?.tool_meta?.metadata,
  );
  const childOutput = hierarchy.parent_agent_path.length > 0 || Boolean(hierarchy.parent_agent_name) || Boolean(hierarchy.parent_agent_call_id);
  // Child model output belongs to its execution steps, not the parent answer.
  // A child's finish reason must not settle a parent that still waits for siblings.
  if (childOutput && ANSWER_LIFECYCLE_FRAMES.has(type)) return history;
  switch (type) {
    case SocketMessageType.AgentResultChunk: {
      const current = history[index] ?? createAssistantMessage(frame, context);
      const result = appendToolOutputChunk(current.assembledResult, frame.content,
        frame.response_metadata?.['result_chunk_v1'], current.resultChunk, 4194304);
      if (!result) return history;
      const split = splitWholeResponse(current.id, (current.continuedResultPrefix ?? '') + result.output, (current.toolActions ?? []) as readonly ToolAction[], frame.created_at);
      const update = { content: split.answer, assembledResult: result.output, resultChunk: result.chunk,
        toolActions: split.actions, isLoading: false, isStreaming: true };
      return index === -1 ? [...history, { ...current, ...update }] : replaceAt(history, index, update);
    }

    // The turn begins. The baseline resets content here unless it is resuming a
    // continuation, so a regenerate does not append to the previous answer.
    case SocketMessageType.StartTask:
    case SocketMessageType.AgentStart: {
      if (index === -1) return [...history, createAssistantMessage(frame, context)];
      const current = history[index];
      if (!current) return history;
      const continuingOutput = frame.response_metadata?.should_continue === true;
      const sameGeneration = Boolean(
        frame.execution_generation &&
        current.executionGeneration &&
        frame.execution_generation === current.executionGeneration,
      );
      return replaceAt(history, index, {
        content: continuingOutput ? current.content : '',
        continuedResultPrefix: continuingOutput ? current.content : undefined,
        resultChunk: undefined, assembledResult: undefined,
        // An interrupted reasoning scanner belongs to the replaced answer.
        // Keep tool history, but do not route recovered text into its open sink.
        ...(!continuingOutput && current.toolActions ? {
          toolActions: (current.toolActions as readonly ToolAction[]).filter((action) => action.id !== reasoningActionId(current.id)),
        } : {}),
        isStreaming: true,
        isLoading: true,
        llmEndedAt: undefined,
        references: continuingOutput ? current.references : [],
        exception: undefined,
        ...(!continuingOutput ? { failureCode: undefined, failureCap: undefined, blockedNotice: undefined } : {}),
        ...(!continuingOutput && !sameGeneration ? { delegationNotices: undefined } : {}),
        requiresConfirmation: undefined,
        ...(frame.execution_generation ? { executionGeneration: frame.execution_generation } : {}),
        ...(frame.question_id !== undefined ? { questionId: frame.question_id } : {}),
      });
    }

    // The model started producing. No content yet; this only flips the spinner
    // for a message that may not exist until the first chunk arrives.
    case SocketMessageType.AgentLlmStart: {
      if (index === -1) return [...history, { ...createAssistantMessage(frame, context), ...(frame.created_at ? { lastLlmStartAt: frame.created_at } : {}) }];
      return replaceAt(history, index, { isStreaming: true, isLoading: true, llmEndedAt: undefined, ...(frame.created_at ? { lastLlmStartAt: frame.created_at } : {}) });
    }

    // The three chunk flavours are one behaviour: append the delta.
    case SocketMessageType.AgentLlmChunk:
    case SocketMessageType.Chunk:
    case SocketMessageType.AIMessageChunk: {
      const delta = frameText(frame, false);
      // A chunk can carry reasoning and NO content: the Rust worker builds
      // `agent_llm_chunk` with `content` possibly null and the reasoning delta
      // in the top-level `thinking` field
      // (`services/elitea-worker-rust/src/agents/events.rs:1828-1850`), which
      // is a declared member of the frame. Guarding on `delta` alone made such
      // a chunk a complete no-op — the spinner span and nothing ever appeared.
      const thinkingDelta = typeof frame.thinking === 'string' ? frame.thinking : '';
      if (!delta && !thinkingDelta) return history;
      const chunkRunId = thinkingDelta ? frame.response_metadata?.tool_run_id : undefined;
      if (index === -1) {
        const created = createAssistantMessage(frame, context);
        const opened = applyReasoningDelta({
          messageId: created.id, content: '', actions: [], delta, thinkingDelta,
          createdAt: frame.created_at, actionId: chunkRunId,
        });
        return [...history, { ...created, content: opened.content, ...(opened.actions.length > 0 ? { toolActions: opened.actions } : {}) }];
      }
      const current = history[index];
      if (!current) return history;
      const chunkActions = (current.toolActions ?? []) as readonly ToolAction[];
      const applied = applyReasoningDelta({
        messageId: current.id, content: current.content, actions: chunkActions, delta, thinkingDelta,
        createdAt: frame.created_at, actionId: chunkRunId, startedAt: current.lastLlmStartAt ?? frame.created_at,
      });
      return replaceAt(history, index, {
        content: applied.content,
        ...(applied.actions === chunkActions ? {} : { toolActions: applied.actions }),
        isStreaming: true,
        // FALSE once a token exists, and this is what makes streaming visible:
        // `ApplicationAnswer` gates the answer body on
        // `canRenderContent = !exception && !isLoadingOrRegenerating`, so while
        // `isLoading` is true the accumulated text is held back and the whole
        // reply appears in one step when the turn settles — measured, with the
        // mock slowed to 400ms per chunk (#294).
        //
        // `isLoading` means "waiting for output"; a delta IS output. The
        // processing affordances do not disappear, because `isProcessing` also
        // reads `isStreaming`, which stays true until the turn ends.
        //
        // DEVIATION, stated: the baseline's chunk case does not write
        // `msg.content` at all — it appends each delta to the LLM tool action
        // and lets `agent_response` fill the bubble at the end, so its bubble
        // never streams either and the live feedback is the thinking view.
        // This port streams the answer itself, which is why it also has to
        // suppress the duplicate `agent_response` append below.
        isLoading: false,
      });
    }

    // The model finished emitting tokens. Streaming stops; the turn is not
    // necessarily over (agent_response and pipeline_finish still follow).
    //
    // This frame also carries the `thinking_steps` fan-out: one batch closing
    // out every step reported live. A pipeline with several LLM nodes reports
    // them all here, which is why this loops rather than handling a single id.
    case SocketMessageType.AgentLlmEnd: {
      if (index === -1) return history;
      const current = history[index];
      if (!current) return history;

      const steps = frame.response_metadata?.thinking_steps ?? [];
      const actions = (current.toolActions ?? []) as readonly ToolAction[];
      const removed = new Set<string>();
      let next = actions;

      for (const step of steps) {
        // The normalised id, with the baseline's backward-compatible fallback
        // for providers that only echoed it inside the message id.
        const stepRunId = step.tool_run_id ?? step.message?.id?.replace('lc_run--', '');
        if (!stepRunId) continue;
        let target = next.find((action) => action.id === stepRunId);
        const hasStepThinking = typeof step.thinking === 'string' && step.thinking.trim() !== '';
        const isPipelineLlmStep = isPipelineLlmNodeStep(step);
        if (!target && (childOutput || hasStepThinking || isPipelineLlmStep)) {
          target = {
            id: stepRunId,
            type: childOutput || isPipelineLlmStep ? TOOL_ACTION_TYPES.Llm : 'thinking_step',
            status: ToolActionStatus.processing,
            ...(childOutput
              ? hierarchy
              : {
                  ...(isPipelineLlmStep ? {} : { hasThinking: true }),
                  created_at: step.timestamp_start ?? current.lastLlmStartAt ?? frame.created_at,
                }),
          } as ToolAction;
          next = [...next, target];
        }
        if (!target) continue;
        const updated = applyThinkingStep(target, step);
        if (!isPipelineLlmStep && isEmptyTransition(updated) && !step['text_chunk_v1'] && !step['thinking_chunk_v1']) {
          removed.add(stepRunId);
          continue;
        }
        next = next.map((action) =>
          action.id === stepRunId ? ({ ...updated, status: (step['text_chunk_v1'] || step['thinking_chunk_v1']) && !step.timestamp_finish ? ToolActionStatus.processing : ToolActionStatus.complete } as ToolAction) : action,
        );
      }

      // The frame's own tool_run_id closes too, unless something already
      // settled it or it is waiting on the user.
      const pendingChunk = steps.some((step) => (step["text_chunk_v1"] || step["thinking_chunk_v1"]) && !step.timestamp_finish);
      const primaryId = pendingChunk ? undefined : frame.response_metadata?.tool_run_id;
      if (primaryId) {
        next = next.map((action) =>
          action.id === primaryId &&
          action.status !== ToolActionStatus.complete &&
          action.status !== ToolActionStatus.actionRequired
            ? settlePrimaryLlmAction(action, frame.created_at)
            : action,
        );
      }

      if (removed.size > 0) next = next.filter((action) => !removed.has(action.id));

      if (childOutput) {
        return next === actions ? history : replaceAt(history, index, { toolActions: next });
      }

      // The token stream is over, so a reasoning block still open here is never
      // going to close. `settleReasoning` hands its text back to an empty
      // bubble rather than leaving the answer hidden in a collapsed row.
      const settled = settleReasoning(current.id, current.content, next, frame.created_at, frame.response_metadata?.tool_run_id);
      const unchanged = settled.actions === actions;
      return replaceAt(history, index, {
        isLoading: false,
        // The model is done and the answer is on screen: "Worked for" stops
        // here, not at `pipeline_finish` (issue 3914). Not for a fragmented
        // step before its last fragment (`primaryId` is unset then), and not
        // for a pipeline's LLM node, which other nodes may follow. Only a
        // server time: the steps' times are the server's, not this clock's.
        ...(primaryId && frame.created_at !== undefined && !steps.some(isPipelineLlmNodeStep) ? { llmEndedAt: frame.created_at } : {}),
        ...(unchanged ? {} : { toolActions: settled.actions }),
        ...(settled.content === current.content ? {} : { content: settled.content }),
      });
    }

    // A whole response, fenced when it is not plain text. It carries the
    // terminal signal for a chat turn.
    //
    // `freeform` is NOT handled here despite the similar name. Reading the
    // baseline's graph slice turned up that its `freeform` case is a bare
    // `break` (hooks.js:1393-1394) — it appends nothing and forwards nothing —
    // and an earlier slice of this port had paired the two. Neither the Go
    // services nor the Python worker's event map emits `freeform` at all, so
    // the pairing was inert in practice, but appending on a frame the baseline
    // ignores is a content duplication waiting for whoever revives the type.
    case SocketMessageType.AgentResponse: {
      const raw = frameText(frame, true);
      if (index === -1) {
        if (!raw) return history;
        const created = createAssistantMessage(frame, context);
        const split = splitWholeResponse(created.id, raw, [], frame.created_at);
        return [
          ...history,
          {
            ...created,
            content: split.answer,
            ...(split.actions.length > 0 ? { toolActions: split.actions } : {}),
          },
        ];
      }
      const current = history[index];
      if (!current) return history;
      const finished = isFinalResponse(frame);
      // The whole reply arrives here with the monologue still in it, so it is
      // split the same way the chunks were — otherwise the `alreadyRendered`
      // check below compares raw text against an answer the chunk arm has
      // already cleaned, misses, and appends the monologue back onto the end.
      const responseActions = (current.toolActions ?? []) as readonly ToolAction[];
      const { answer: text, actions: responseNext } = splitWholeResponse(
        current.id,
        raw,
        responseActions,
        frame.created_at,
      );
      const threadId = threadIdOf(frame);
      // `agent_response` carries the WHOLE reply, and on this backend it
      // arrives AFTER the `agent_llm_chunk` frames that already assembled the
      // same text — measured against a live stack:
      //
      //   agent_llm_chunk "MOCK: " → "dbg " → "1786… "
      //   agent_llm_end → partial_message → pipeline_finish
      //   agent_response "MOCK: dbg 1786… "     ← the whole thing again
      //
      // Appending unconditionally (as the baseline does, `msg.content +=`)
      // therefore renders every answer TWICE. The baseline gets away with it
      // because the legacy runtime sent one or the other, never both.
      //
      // Gated on what is ALREADY THERE rather than on the frame type: a
      // pipeline emitting several distinct intermediate responses still
      // appends each of them, because none of those is a repeat of the tail.
      const alreadyRendered = text !== '' && current.content.endsWith(text);
      return replaceAt(history, index, {
        content: alreadyRendered ? current.content : current.content + text,
        ...(responseNext === responseActions ? {} : { toolActions: responseNext }),
        ...(finished ? { isStreaming: false, isLoading: false, hitlInterrupt: undefined, hitlInterrupts: undefined } : {}),
        ...(finished && threadId !== undefined ? { threadId } : {}),
      });
    }

    case SocketMessageType.References: {
      if (index === -1 || !frame.references) return history;
      return replaceAt(history, index, { references: frame.references });
    }

    // Terminal for the whole execution, including pipelines whose last frame is
    // not an agent_response.
    case SocketMessageType.PipelineFinish: {
      if (index === -1 && (frame.content === undefined || frame.content === null)) return history;
      const current = history[index] ?? createAssistantMessage(frame, context);
      // Also a last chance to settle an unclosed reasoning block: a run that
      // ends without `agent_llm_end` (a pipeline whose last node is not an LLM)
      // would otherwise leave the row spinning with the answer inside it.
      const finishActions = (current.toolActions ?? []) as readonly ToolAction[];
      // Rust sends the persisted final snapshot on this terminal event.
      // A null body refers to previously assembled result chunks.
      // A direct HITL decision starts a new response. Approve/reject can reach
      // END without any model chunks, so the terminal snapshot is its only text.
      const snapshot = (frame.response_metadata?.should_continue === false || current.content === '')
        && typeof frame.content === 'string';
      const final = snapshot
        ? splitWholeResponse(current.id, frameText(frame, true), finishActions, frame.created_at)
        : { answer: current.content, actions: finishActions };
      const settled = settleReasoning(current.id, final.answer, final.actions, frame.created_at);
      const threadId = threadIdOf(frame);
      const update = {
        isStreaming: false,
        isLoading: false,
        isRegenerating: false,
        ...(threadId ? { threadId } : {}),
        ...(settled.actions === finishActions ? {} : { toolActions: settled.actions }),
        ...(settled.content === current.content ? {} : { content: settled.content }),
      };
      return index === -1 ? [...history, { ...current, ...update }] : replaceAt(history, index, update);
    }

    // Failures stop the turn and surface on the message. `content` is left
    // alone: whatever streamed before the error is what the user saw, and
    // discarding it would hide how far the run got.
    case SocketMessageType.Error:
    case SocketMessageType.LlmError:
    case SocketMessageType.AgentException: {
      const exception = frame.content ?? frame['exception'] ?? type;
      // The typed notice of a control's refusal (ADR-0058 E6.3), when the frame carries one.
      const blockedNotice = blockedNoticeOf(frame.response_metadata);
      const failure = { isStreaming: false, isLoading: false, exception, ...(blockedNotice === undefined ? {} : { blockedNotice }) };
      if (index === -1) {
        const created = createAssistantMessage(frame, context);
        return [...history, { ...created, ...failure }];
      }
      return replaceAt(history, index, failure);
    }

    default:
      return undefined;
  }
}

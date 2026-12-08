/**
 * lib/chatStreamToolFrames.ts — the tool-lifecycle family.
 *
 * Owns `agent_tool_start`/`agent_tool_end`/`agent_tool_error`/`agent_tool_paused` and the
 * `mcp_authorization_required` card, together with the toolkit-identity and
 * MCP-token-key helpers only these frames need, and `mcpSessionFromFrame` —
 * the one piece of this family a CALLER consumes (it is re-exported from
 * `chatStreamReducer.ts`, so no importer moved). Separate file purely for the
 * §3.5 file-length budget; the switch arms and every comment on them are the
 * originals, moved unchanged.
 */
import { appendToolOutputChunk } from './toolOutputChunks';

import { codeDebugToolMeta, parseCodeDebugProof, type CodeDebugProof } from '@/shared/lib/codeDebugArtifact';
import { convertJsonToString } from '@/shared/lib/json';
import { TOOL_ACTION_TYPES, ToolActionStatus } from '@/shared/lib/chat';
import { buildAuthorizationActions } from '@/entities/message';

import { normalizeExecutionHierarchy } from './executionHierarchy';
import { absorbPreToolCommentary } from './chatStreamReasoning';
import {
  TOOL_OUTPUT_CHUNKS_KEY,
  chunkedCompletionOf,
  finishChunkedToolOutput,
} from './chatStreamToolOutputChunks';
import {
  findToolAction,
  replaceAt,
  replaceToolAction,
  threadIdOf,
  toolMetadata,
  type ToolAction,
} from './chatStreamShared';

import type { ChatMessage } from './convertMessagesToChatHistory';
import { SocketMessageType, type ChatStreamFrame } from './chatStreamFrame';
import { toolBlockedNotice } from './answerBlockedNotices';

/**
 * Recover a toolkit name the metadata omitted from the tool's description.
 * Two shapes are in the wild — `[Toolkit: name]` (vectorstore, inventory) and a
 * `Toolkit: name` line (most others) — and the baseline tries both before
 * giving up, which is why a single regex here would silently unlabel toolkits.
 */
function toolkitNameFromDescription(description: unknown): string {
  if (typeof description !== 'string') return '';
  const bracketed = /\[Toolkit:\s*([^\]]+)]/.exec(description);
  if (bracketed?.[1]) return bracketed[1].trim();
  const line = /(?:^|\n)Toolkit:\s*([^\n]+)/.exec(description);
  return line?.[1]?.trim() ?? '';
}

/** Toolkit identity, in the baseline's precedence order. */
function toolkitIdentity(frame: ChatStreamFrame, metadata: Record<string, unknown>): {
  readonly name: string;
  readonly type: string;
} {
  const responseMetadata = frame.response_metadata;
  const rawToolName = responseMetadata?.tool_name ?? '';
  // The pre-rename wire format encoded the toolkit in the tool name itself.
  const legacyToolkit = rawToolName.includes('___') ? (rawToolName.split('___')[0] ?? '') : '';
  const fromMetadata = typeof metadata['toolkit_name'] === 'string' ? (metadata['toolkit_name'] as string) : '';
  const fromDescription = toolkitNameFromDescription(responseMetadata?.tool_meta?.description);
  const typeFromMetadata = typeof metadata['toolkit_type'] === 'string' ? (metadata['toolkit_type'] as string) : '';
  return {
    name: fromMetadata || fromDescription || responseMetadata?.toolkit_name || legacyToolkit,
    type: typeFromMetadata || responseMetadata?.toolkit_type || '',
  };
}

/**
 * The tool's display name. A lazy-loading wrapper puts its own class name in
 * `tool_name` and signals the swap with `metadata.original_name`; the real name
 * is then on `tool_meta.name`, and preferring it is what stops the UI showing
 * "LazyLoading" instead of the tool the user invoked.
 */
function toolDisplayName(frame: ChatStreamFrame, metadata: Record<string, unknown>): string | undefined {
  const responseMetadata = frame.response_metadata;
  const wrapped = metadata['original_name'] && responseMetadata?.tool_meta?.name;
  return wrapped ? (responseMetadata.tool_meta?.name as string) : responseMetadata?.tool_name;
}

/**
 * The MCP session a tool frame reports, for a CALLER to persist.
 *
 * The baseline calls `McpAuthHelpers.setSessionId` from inside the reducer.
 * That is I/O, so it cannot live here — but dropping it would silently break
 * MCP re-authorization, so the pair is surfaced instead of discarded.
 */
export function mcpSessionFromFrame(
  frame: ChatStreamFrame,
): { readonly serverUrl: string; readonly sessionId: string } | undefined {
  const metadata = toolMetadata(frame);
  const sessionId = metadata['mcp_session_id'];
  const serverUrl = metadata['mcp_server_url'];
  if (typeof sessionId !== 'string' || typeof serverUrl !== 'string' || !sessionId || !serverUrl) return undefined;
  return { serverUrl, sessionId };
}

function completedDebugShape(frame: ChatStreamFrame, proof: CodeDebugProof): boolean {
  const attrs = frame.response_metadata;
  const name = `${proof.node_id} / debug export`;
  const inputs = attrs?.tool_inputs;
  const start = attrs?.timestamp_start;
  return attrs?.tool_name === name && attrs.tool_meta?.name === name && attrs.finish_reason === 'stop'
    && attrs.tool_output === null && attrs['error'] === null && frame.content === null
    && typeof inputs === 'object' && inputs !== null && !Array.isArray(inputs) && Object.keys(inputs).length === 0
    && typeof start === 'string' && Number.isFinite(Date.parse(start)) && attrs.timestamp_finish === start;
}
function sameDebugVisit(previous: CodeDebugProof, next: CodeDebugProof): boolean {
  const identity = (proof: CodeDebugProof) => JSON.stringify([proof.execution_id, proof.generation, proof.original_visit,
    proof.attempt, proof.node_id, proof.activation_id, proof.request_sha256]);
  return identity(previous) === identity(next);
}
/** Accept a completion-only Code receipt through its strict proof and generation checks. */
function reduceCodeDebugCompletion(
  history: readonly ChatMessage[], frame: ChatStreamFrame, index: number, current: ChatMessage,
): readonly ChatMessage[] {
  const proof = parseCodeDebugProof(codeDebugToolMeta(frame.response_metadata)['code_debug_v1']);
  const runId = frame.response_metadata?.tool_run_id;
  if (!proof || !runId || runId.length !== 75 || !/^code-debug-[0-9a-f]{64}$/u.test(runId)
    || frame.response_metadata?.['run_id'] !== runId || !completedDebugShape(frame, proof)) return history;
  if (current.role !== 'assistant' || current.id !== frame.message_id || !current.isStreaming || current.exception || current.failureCode
    // Browser generation fences the active response; Main validates the proof's separate runtime generation.
    || !frame.execution_generation || current.executionGeneration !== frame.execution_generation
    || (frame['execution_id'] !== undefined && frame['execution_id'] !== proof.execution_id)) return history;
  const existing = findToolAction(current, runId);
  if (existing) {
    const previous = parseCodeDebugProof(existing.toolMeta?.['code_debug_v1']);
    if (!previous || !sameDebugVisit(previous, proof) || previous.artifact || JSON.stringify(previous) === JSON.stringify(proof)) return history;
  }
  const metadata = toolMetadata(frame);
  const hierarchy = normalizeExecutionHierarchy(metadata, frame.response_metadata);
  const completed: ToolAction = {
    ...hierarchy, id: runId, type: TOOL_ACTION_TYPES.Tool, status: ToolActionStatus.complete,
    name: `${proof.node_id} / debug export`, original_name: proof.node_id,
    toolInputs: {}, toolOutputs: null, content: '',
    created_at: frame.response_metadata?.timestamp_start, ended_at: frame.response_metadata?.timestamp_finish,
    timestamp: frame.response_metadata?.timestamp_finish,
    toolMeta: { ...metadata, ...hierarchy, code_debug_v1: proof },
  };
  return replaceAt(history, index, { toolActions: existing
    ? replaceToolAction(current, runId, action => ({ ...action, ...completed }))
    : [...((current.toolActions ?? []) as readonly ToolAction[]), completed] });
}

/** The processing timeline entry an `agent_tool_start` frame creates. */
function newToolAction(frame: ChatStreamFrame, runId: string): ToolAction {
  const metadata = toolMetadata(frame);
  const hierarchy = normalizeExecutionHierarchy(metadata, frame.response_metadata);
  const toolkit = toolkitIdentity(frame, metadata);
  // Built imperatively, not with conditional spreads: spreading a
  // `{name: X} | {}` union infers `name?: X | undefined`, which
  // `exactOptionalPropertyTypes` rejects against `SubAgentGroupable`'s
  // "absent or string". Same convention as
  // `useToolkitChatSocket.hooks.ts:79-90`.
  const draft: Record<string, unknown> = {
    id: runId,
    type: TOOL_ACTION_TYPES.Tool,
    status: ToolActionStatus.processing,
    message: '',
    ...hierarchy,
    toolInputs: frame.response_metadata?.tool_inputs,
    toolOutputs: frame.response_metadata?.tool_outputs,
    toolMeta: { ...metadata, toolkit_type: toolkit.type, toolkit_name: toolkit.name, ...hierarchy },
    created_at: frame.response_metadata?.timestamp_start ?? frame.created_at,
  };
  const displayName = toolDisplayName(frame, metadata);
  if (displayName !== undefined) draft['name'] = displayName;
  if (typeof metadata['original_name'] === 'string') draft['original_name'] = metadata['original_name'];
  return draft as unknown as ToolAction;
}

/**
 * The message with a timeline entry for `runId`, synthesized from an END frame
 * when its start never arrived (#6832).
 *
 * A dropped connection or a replay that began past the start used to leave an
 * end with nothing to update, so the tool vanished from the live trace and
 * the thinking section drew empty separators until a reload. The end frame
 * carries the same identity fields as the start, so the entry is built from
 * it, and the end then settles it like any other.
 */
function withToolAction(message: ChatMessage, frame: ChatStreamFrame, runId: string): ChatMessage {
  if (findToolAction(message, runId)) return message;
  return { ...message, toolActions: [...((message.toolActions ?? []) as readonly ToolAction[]), newToolAction(frame, runId)] };
}

/**
 * Reduce one tool-lifecycle frame, or return `undefined` for a frame this
 * family does not own so the dispatcher can offer it to the next one.
 */
export function reduceToolFrame(
  history: readonly ChatMessage[],
  frame: ChatStreamFrame,
  type: string,
  index: number,
): readonly ChatMessage[] | undefined {
  switch (type) {
    // A tool started. Creates the timeline entry the UI renders as a chip; a
    // repeat for the same run id updates ancestry rather than duplicating it.
    case SocketMessageType.AgentToolStart: {
      if (index === -1) return history;
      const current = history[index];
      const runId = frame.response_metadata?.tool_run_id;
      if (!current || !runId) return history;
      const metadata = toolMetadata(frame);
      const hierarchy = normalizeExecutionHierarchy(metadata, frame.response_metadata);
      const threadId = threadIdOf(frame);
      const existing = findToolAction(current, runId);

      if (existing) {
        return replaceAt(history, index, {
          toolActions: replaceToolAction(current, runId, (action) => ({
            ...action,
            ...hierarchy,
            toolMeta: { ...action.toolMeta, ...metadata, ...hierarchy },
          })),
          ...(threadId !== undefined ? { threadId } : {}),
        });
      }

      const created = newToolAction(frame, runId);
      const childOutput = hierarchy.parent_agent_path.length > 0 || Boolean(hierarchy.parent_agent_name) || Boolean(hierarchy.parent_agent_call_id);
      const absorbed = !childOutput && current.content.trim() !== ''
        ? absorbPreToolCommentary(current.content, (current.toolActions ?? []) as readonly ToolAction[], runId, current.lastLlmStartAt, frame.created_at)
        : undefined;
      return replaceAt(history, index, {
        ...(absorbed ? { content: absorbed.content } : {}),
        lastLlmStartAt: undefined,
        toolActions: [...(absorbed ? absorbed.actions : ((current.toolActions ?? []) as readonly ToolAction[])), created],
        ...(threadId !== undefined ? { threadId } : {}),
      });
    }

    // The tool returned. Outputs ACCUMULATE — a string appends, an object
    // merges — because a tool may report progressively, and replacing would
    // discard everything but the last frame.
    case SocketMessageType.AgentToolEnd:
    case SocketMessageType.AgentToolError: {
      if (index === -1) return history;
      const original = history[index];
      const runId = frame.response_metadata?.tool_run_id;
      if (!original || !runId) return history;
      const debug = codeDebugToolMeta(frame.response_metadata);
      if (runId.startsWith('code-debug-') || Object.hasOwn(debug, 'code_debug_v1') || findToolAction(original, runId)?.toolMeta?.['code_debug_v1'] !== undefined) {
        return type === SocketMessageType.AgentToolEnd ? reduceCodeDebugCompletion(history, frame, index, original) : history;
      }
      // This frame created the action: its start (and maybe earlier chunks)
      // never arrived (#6832).
      const synthesized = findToolAction(original, runId) === undefined;
      const current = withToolAction(original, frame, runId);
      const metadata = toolMetadata(frame);
      const isError =
        type === SocketMessageType.AgentToolError ||
        frame.response_metadata?.finish_reason === 'error' ||
        frame.response_metadata?.['is_error'] === true;
      if (type === SocketMessageType.AgentToolError && frame.response_metadata?.tool_output_chunk_v1 === undefined) {
        const blockedNotice = toolBlockedNotice(frame.response_metadata);
        return replaceAt(history, index, {
          toolActions: replaceToolAction(current, runId, (action) => {
            const hierarchy = normalizeExecutionHierarchy(metadata, action, action.toolMeta);
            return {
              ...action, ...hierarchy,
              content: convertJsonToString(frame.content ?? ''),
              status: ToolActionStatus.error, ended_at: frame.created_at, isError: true,
              toolMeta: { ...action.toolMeta, ...metadata, ...hierarchy },
              ...(blockedNotice === undefined ? {} : { blockedNotice }),
            };
          }),
        });
      }

      return replaceAt(history, index, {
        toolActions: replaceToolAction(current, runId, (action) => {
          const hierarchy = normalizeExecutionHierarchy(metadata, action, action.toolMeta);
          const output = frame.response_metadata?.tool_output;
          const previous = action['toolOutputs'];
          let toolOutputs = previous;
          const chunk = frame.response_metadata?.tool_output_chunk_v1;
          const assembled = chunk === undefined ? undefined : appendToolOutputChunk(previous, output, chunk, action['toolOutputChunk']);
          if (chunk !== undefined && assembled === undefined) {
            // A chunk that cannot be assembled onto an action THIS frame
            // created (the start and the earlier chunks were lost) can never
            // complete. Settle it as a partial result rather than leave it
            // spinning; later chunks of the run then change nothing.
            return synthesized
              ? {
                ...action,
                ...normalizeExecutionHierarchy(metadata, action, action.toolMeta),
                toolOutputPartial: true,
                status: isError ? ToolActionStatus.error : ToolActionStatus.complete,
                ...(isError ? { isError: true } : {}),
                ended_at: frame.response_metadata?.timestamp_finish ?? frame.created_at,
                toolMeta: { ...action.toolMeta, ...metadata },
              }
              : action;
          }
          if (assembled && assembled.output === previous && assembled.chunk === action['toolOutputChunk']) return action;
          // A CHUNKED result (#956) is finished from the chunks that preceded
          // this frame, never from its `tool_output` — which is the empty
          // string by construction, and would otherwise append nothing onto a
          // pin that never received the text at all.
          const chunked = chunkedCompletionOf(frame);
          let chunkState: unknown;
          let partial = false;
          if (assembled) {
            toolOutputs = assembled.output;
          } else if (chunked) {
            const finished = finishChunkedToolOutput(action, chunked);
            toolOutputs = finished.toolOutputs;
            chunkState = finished.state;
            partial = finished.state.partial === true;
          } else if (typeof output === 'string') {
            toolOutputs = (typeof previous === 'string' ? previous : '') + convertJsonToString(output, true);
          } else if (typeof output === 'object' && output !== null) {
            toolOutputs = { ...((typeof previous === 'object' && previous !== null ? previous : {}) as object), ...output };
          }
          return {
            ...action,
            ...hierarchy,
            toolOutputs,
            ...(assembled ? { toolOutputChunk: assembled.chunk } : {}),
            ...(chunked ? { [TOOL_OUTPUT_CHUNKS_KEY]: chunkState, toolOutputPartial: partial } : {}),
            message: undefined,
            content: convertJsonToString(frame.content ?? ''),
            // An action awaiting approval stays awaiting it: the wrapper ending
            // is not the user answering.
            status: action.status === ToolActionStatus.actionRequired || (assembled && !assembled.chunk.final) ? action.status : isError ? ToolActionStatus.error : ToolActionStatus.complete,
            ...(isError ? { isError: true } : {}),
            ended_at: assembled && !assembled.chunk.final ? action['ended_at'] : frame.response_metadata?.timestamp_finish ?? frame.created_at,
            created_at: frame.response_metadata?.timestamp_start ?? action['created_at'],
            toolMeta: { ...action.toolMeta, ...metadata, ...hierarchy },
          };
        }),
      });
    }

    // The call paused for the user (contract 1.2, #1066). It did not fail, so
    // it settles like a reloaded trace step with no error: not an error badge,
    // and not a spinner left behind once the turn hands over to the approval
    // card. The continued run starts the call again under a new run id.
    case SocketMessageType.AgentToolPaused: {
      if (index === -1) return history;
      const original = history[index];
      const runId = frame.response_metadata?.tool_run_id;
      if (!original || !runId) return history;
      const current = withToolAction(original, frame, runId);
      const metadata = toolMetadata(frame);
      return replaceAt(history, index, {
        toolActions: replaceToolAction(current, runId, (action) => {
          const hierarchy = normalizeExecutionHierarchy(metadata, action, action.toolMeta);
          return {
            ...action,
            ...hierarchy,
            message: undefined,
            status: action.status === ToolActionStatus.actionRequired ? action.status : ToolActionStatus.complete,
            ended_at: frame.response_metadata?.timestamp_finish ?? frame.created_at,
            // The pause marker tells a paused call (no answer yet) from the
            // re-run that carries the answer — the ask_user summary needs it.
            toolMeta: { ...action.toolMeta, ...metadata, ...hierarchy, pause: frame.response_metadata?.['pause'] ?? true },
          };
        }),
      });
    }

    // An MCP toolkit answered 401. This is a tool action, not a message: the
    // authorization card renders as a timeline entry so the rest of the turn's
    // work stays visible behind it.
    case SocketMessageType.McpAuthorizationRequired: {
      if (index === -1) return history;
      const current = history[index];
      if (!current) return history;
      const drafts = buildAuthorizationActions(
        frame.response_metadata ?? {},
        convertJsonToString(frame.content ?? 'Authorization required.', true),
        String(frame.created_at ?? ''),
      );
      let next = [...((current.toolActions ?? []) as readonly ToolAction[])];
      for (const draft of drafts) {
        const hierarchy = normalizeExecutionHierarchy(draft.toolMeta?.['metadata'], draft.toolMeta, draft);
        const enriched = { ...draft, ...hierarchy, toolMeta: { ...draft.toolMeta, ...hierarchy } } as ToolAction;
        const existing = next.findIndex((action) => action.id === draft.id);
        if (existing === -1) next.push(enriched);
        else next[existing] = enriched;
      }

      // The user has to act, so nothing is in flight any more.
      return replaceAt(history, index, {
        toolActions: next,
        isLoading: false,
        isStreaming: false,
        isRegenerating: false,
      });
    }

    default:
      return undefined;
  }
}

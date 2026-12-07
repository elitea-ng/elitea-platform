/**
 * The cloud copy's messages in the local transcript's own terms, so a cloud
 * thread reads exactly like a local one: your prompts, then what the agent
 * did — its text and its tool steps (`TurnView`) — with no avatars, no
 * "to <agent>", no reactions and no timestamps (the local transcript has none).
 */
import type { ChatMessage } from '@/features/chat-messages';
import type { ComponentProps } from 'react';

import type { CloudSubAgentLane } from '@elitea/client-core/stream';

import type { TurnTranscript } from '@/features/workspace';
import { forgeLinkLabel, forgeLinkOf, GIT_PUSH, OPEN_PULL_REQUEST } from '@/shared/lib/forgeLink';

/** What the local transcript renders for one turn, and one entry of it. */
type TurnView = ComponentProps<typeof TurnTranscript>['view'];
type TranscriptItem = TurnView['items'][number];
/** One sub-agent lane of a turn, as the local transcript draws it. */
export type SubAgentLane = NonNullable<TurnView['subAgents']>[number];

const SUMMARY_CHARS = 120;
const RESULT_CHARS = 4000;

/** One tool run's inputs, as a short line ("path: README.md"). */
function argsSummary(inputs: unknown): string {
  if (inputs === undefined || inputs === null || inputs === '') return '';
  const line = typeof inputs === 'string' ? inputs : JSON.stringify(inputs);
  return line.length <= SUMMARY_CHARS ? line : `${line.slice(0, SUMMARY_CHARS - 1)}…`;
}

function resultText(output: unknown): string {
  if (output === undefined || output === null) return '';
  const raw = typeof output === 'string' ? output : JSON.stringify(output, null, 2);
  return raw.length <= RESULT_CHARS ? raw : raw.slice(0, RESULT_CHARS);
}

interface RawAction {
  readonly id?: unknown;
  readonly type?: string;
  readonly name?: string;
  readonly original_name?: string | null;
  readonly status?: unknown;
  readonly isError?: boolean;
  readonly toolInputs?: unknown;
  readonly toolOutputs?: unknown;
  readonly content?: unknown;
}

/** `git_push`'s and `open_pull_request`'s answers read as their sentence ("Pull request #7 opened: <url>"), not their JSON (ADR-0034 decision 10). */
function forgeSentence(tool: string, output: unknown): string | undefined {
  if ((tool !== OPEN_PULL_REQUEST && tool !== GIT_PUSH) || typeof output !== 'string') return undefined;
  try {
    const parsed = JSON.parse(output) as { readonly message?: unknown } | null;
    return typeof parsed?.message === 'string' ? parsed.message : undefined;
  } catch {
    return undefined;
  }
}

/** A finished step's result, and the forge page it produced (opened in the system browser: the desktop's external-link path). */
function finished(action: RawAction, tool: string): Pick<TranscriptItem & { type: 'tool' }, 'result' | 'link'> {
  const failed = action.isError === true;
  const output = failed ? action.content : (action.toolOutputs ?? action.content);
  const summary = forgeSentence(tool, output) ?? resultText(output);
  const link = failed ? undefined : forgeLinkOf(tool, output);
  return {
    result: { ok: !failed, summary, truncated: false },
    ...(link === undefined ? {} : { link: { href: link.url, label: forgeLinkLabel(link) } }),
  };
}

function toolItem(action: RawAction, index: number): TranscriptItem | undefined {
  if (action.type !== undefined && action.type !== 'tool') return undefined;
  const callId = typeof action.id === 'string' ? action.id : `tool-${String(index)}`;
  const done = action.status === 'complete' || action.status === 'error' || action.isError === true;
  const tool = action.name ?? action.original_name ?? 'tool';
  return {
    type: 'tool',
    key: `c${callId}`,
    callId,
    tool,
    argsSummary: argsSummary(action.toolInputs),
    // The cloud runs it: the row says "Remote".
    remote: true,
    ...(done ? finished(action, tool) : {}),
  };
}

/**
 * A cloud answer's temporary sub-agents (client contract 1.48, ADR-0050
 * decision 4) as the local lanes: under the `spawn_agent` row whose call id
 * started them, with their profile name and a "temporary" badge.
 */
function laneOf(lane: CloudSubAgentLane): SubAgentLane {
  const items: TranscriptItem[] = lane.items.map((item, index) =>
    item.type === 'tool'
      ? {
          type: 'tool',
          key: `c${item.callId}`,
          callId: item.callId,
          tool: item.tool === '' ? 'tool' : item.tool,
          argsSummary: item.argsSummary ?? '',
          remote: true,
          ...(item.ok === undefined ? {} : { result: { ok: item.ok, summary: item.summary ?? '', truncated: false } }),
        }
      : { type: 'text', key: `t${lane.agentId}-${String(index)}`, text: item.text },
  );
  return {
    agentId: lane.agentId,
    parentCallId: lane.parentCallId,
    ordinal: lane.ordinal,
    status: lane.status,
    items,
    temporary: true,
    ...(lane.label === undefined ? {} : { label: lane.label }),
    ...(lane.displayName === undefined ? {} : { displayName: lane.displayName }),
    ...(lane.avatar === undefined ? {} : { avatar: lane.avatar }),
    ...(lane.steps === undefined ? {} : { steps: lane.steps }),
    ...(lane.inputTokens === undefined ? {} : { inputTokens: lane.inputTokens }),
    ...(lane.outputTokens === undefined ? {} : { outputTokens: lane.outputTokens }),
    ...(lane.result === undefined ? {} : { result: lane.result }),
    ...(lane.error === undefined ? {} : { error: lane.error }),
  };
}

function lanesOfAnswer(message: ChatMessage): Pick<TurnView, 'subAgents'> {
  const lanes = message.subAgents ?? [];
  return lanes.length === 0 ? {} : { subAgents: lanes.map(laneOf) };
}

/**
 * A `spawn_agent` row for each stored lane whose call has no tool row of its
 * own. A reloaded answer keeps its lanes (`meta.subagents_v1`) but not its
 * tool calls, and the transcript draws a lane only under its call's row.
 */
function spawnRowsOf(message: ChatMessage, tools: readonly TranscriptItem[]): TranscriptItem[] {
  const known = new Set(tools.flatMap((item) => (item.type === 'tool' ? [item.callId] : [])));
  const rows: TranscriptItem[] = [];
  for (const lane of message.subAgents ?? []) {
    if (known.has(lane.parentCallId)) continue;
    known.add(lane.parentCallId);
    rows.push({ type: 'tool', key: `c${lane.parentCallId}`, callId: lane.parentCallId, tool: 'spawn_agent', argsSummary: '', remote: true, result: { ok: true, summary: '', truncated: false } });
  }
  return rows;
}

/** Client contract 1.60: the answer's refused or narrowed delegations, shown under its sub-agent rows. */
function noticesOfAnswer(message: ChatMessage): Pick<TurnView, 'delegationNotices'> {
  const notices = message.delegationNotices ?? [];
  return notices.length === 0 ? {} : { delegationNotices: notices };
}

/** What an assistant message shows: its tool steps, then its text, and its error. */
export function turnViewOf(message: ChatMessage): TurnView {
  const tools = ((message.toolActions ?? []) as readonly RawAction[]).map(toolItem).filter((item): item is TranscriptItem => item !== undefined);
  const items: TranscriptItem[] = [...tools, ...spawnRowsOf(message, tools),...(message.content === '' ? [] : [{ type: 'text' as const, key: `t-${message.id}`, text: message.content }])];
  const running = message.isStreaming === true;
  // A turn paused on an approval is not "done": its card below says what it waits for.
  const paused = ((message.hitlInterrupts ?? []) as readonly { decided?: boolean }[]).some((card) => card.decided !== true) || message.hitlInterrupt !== undefined;
  const exception = message.exception;
  return {
    phase: running ? 'running' : paused ? null : 'done',
    items,
    approvals: [],
    ...lanesOfAnswer(message),
    ...noticesOfAnswer(message),
    ...(exception !== undefined && exception !== null && exception !== '' ? { error: errorOf(message, exception) } : {}),
  };
}

/**
 * A failed answer's error: its code and text, the run the notices route is asked for, the reference the web chat's
 * failure details show for it (its task, else its thread: ADR-0058 E8.13a/b), and the failure frame's blocked notice
 * (ADR-0058 E6.4), which the transcript shows in place of the text.
 */
function errorOf(message: ChatMessage, exception: unknown): NonNullable<TurnView['error']> {
  const runId = message.executionId ?? message.taskId;
  const supportRef = message.taskId ?? message.threadId;
  return {
    code: message.failureCode ?? 'error',
    message: typeof exception === 'string' ? exception : JSON.stringify(exception),
    ...(runId === undefined ? {} : { execution_id: runId }),
    ...(supportRef === undefined ? {} : { support_ref: supportRef }),
    ...(message.blockedNotice === undefined ? {} : { notices: [message.blockedNotice] }),
  };
}

/** A user prompt followed by the answers to it: one exchange, as the local transcript groups them. */
export interface Exchange {
  readonly key: string;
  readonly prompt: ChatMessage | undefined;
  readonly answers: readonly ChatMessage[];
}

export function exchangesOf(history: readonly ChatMessage[]): Exchange[] {
  const out: { key: string; prompt: ChatMessage | undefined; answers: ChatMessage[] }[] = [];
  for (const message of history) {
    if (message.role === 'user') out.push({ key: message.id, prompt: message, answers: [] });
    else if (out.length === 0) out.push({ key: message.id, prompt: undefined, answers: [message] });
    else out[out.length - 1]?.answers.push(message);
  }
  return out;
}

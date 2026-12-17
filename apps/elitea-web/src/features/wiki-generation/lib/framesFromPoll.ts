/**
 * Turn one invocation poll into the frames the reducer consumes.
 *
 * WHY THERE IS AN ADAPTER AT ALL. The reducer speaks a PUSH stream's frames,
 * because that is what the provider used to emit. ADR-0022's P4 replaced the
 * socket with polling: `GET .../invocations/{id}` returns a status plus the
 * events that accumulated since the previous poll. The frame vocabulary is kept
 * — the reducer's 13 branches are the behaviour being ported, and rewriting
 * them for a second transport would have thrown that away.
 *
 * EVENTS ARE READ-ONCE. `custom_events` arrives only on the poll that drained
 * it (conformance fixture `spi/invocations.get.json`: running_with_events is
 * followed by running_after_drain, which carries none). Every event must become
 * a frame HERE or it is gone — there is no second chance to read it, and a
 * dropped one is a progress message the user never sees.
 *
 * SHAPES ARE FROM THE RECORDING, not from reading the provider. The four poll
 * bodies below are the ones in that fixture, produced by executing the legacy
 * plugin.
 */
import {
  drainEventMessages,
  isTerminalPoll,
  terminalOutcome,
  type InvocationPoll,
} from '@/entities/provider-run';
import { t } from '@/shared/i18n';

import { GenerationFrameType, type GenerationFrame } from '../model/types';

// The envelope and the terminal rule are the run entity's (ADR-0023 d4);
// re-exported because this adapter's callers and tests name them here.
export { isTerminalPoll, type InvocationPoll };

/** The identifiers echoed onto every synthesised frame. */
export interface PollContext {
  readonly messageId: string;
  readonly streamId: string;
}

type FrameBase = { message_id: string; stream_id: string };

/** The terminal frame for a finished run, or null while it runs. */
function terminalFrame(poll: InvocationPoll | undefined, base: FrameBase): GenerationFrame | null {
  const outcome = terminalOutcome(poll, 'The generation failed.');
  if (outcome === null) return null;
  if (outcome.kind === 'completed') {
    return {
      ...base,
      type: GenerationFrameType.AgentResponse,
      content: outcome.result,
      response_metadata: { status: outcome.status },
    };
  }
  return {
    ...base,
    type: GenerationFrameType.Error,
    content: outcome.message,
    response_metadata: {
      status: outcome.status,
      error_category: outcome.errorCategory,
      error_type: outcome.errorType,
    },
  };
}

/** The page counts of a `page_progress` event (#3985). */
interface PageProgress {
  readonly total: number;
  readonly done: number;
  readonly failed: number;
  readonly title: string | undefined;
}

function count(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isInteger(value) && value >= 0 ? value : undefined;
}

/**
 * A `page_progress` event, or undefined for any other line.
 *
 * The engine sends page counts on the progress stream as a JSON line,
 * `{"event": "page_progress", "data": {"pages_total", "pages_done",
 * "pages_failed", "page_title"}}` — the shape `todo_update` uses. Read here
 * so the user sees "x of y pages", not the JSON.
 */
function pageProgress(text: string): PageProgress | undefined {
  if (!text.startsWith('{') || !text.includes('"page_progress"')) return undefined;
  const data = progressData(text);
  if (data === undefined) return undefined;
  const total = count(data.pages_total);
  const done = count(data.pages_done);
  const failed = count(data.pages_failed);
  if (total === undefined || done === undefined || failed === undefined) return undefined;
  const title = data.page_title;
  return { total, done, failed, title: typeof title === 'string' && title !== '' ? title : undefined };
}

/** The `data` object of a `page_progress` line, or undefined. */
function progressData(text: string): Record<string, unknown> | undefined {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    return undefined;
  }
  if (typeof parsed !== 'object' || parsed === null) return undefined;
  const event = parsed as { event?: unknown; data?: unknown };
  if (event.event !== 'page_progress' || typeof event.data !== 'object' || event.data === null) return undefined;
  return event.data as Record<string, unknown>;
}

/** The line a page count is shown as. */
function pageProgressMessage(progress: PageProgress): string {
  const counts =
    progress.failed > 0
      ? t('deepwiki.generation.pagesFailed', '{{done}} of {{total}} pages ({{failed}} failed)', {
          done: progress.done,
          total: progress.total,
          failed: progress.failed,
        })
      : t('deepwiki.generation.pages', '{{done}} of {{total}} pages', {
          done: progress.done,
          total: progress.total,
        });
  return progress.title === undefined ? counts : `${counts}: ${progress.title}`;
}

export function framesFromPoll(
  poll: InvocationPoll | undefined,
  context: PollContext,
): GenerationFrame[] {
  const base = { message_id: context.messageId, stream_id: context.streamId };
  const frames: GenerationFrame[] = [];

  for (const message of drainEventMessages(poll)) {
    // Only a string can be rendered as a plain thinking line; the chat
    // adapter is the one that reads structured events.
    if (typeof message !== 'string') continue;
    const text = message;
    const progress = pageProgress(text);
    if (progress !== undefined) {
      // `response_metadata.message` is what the reducer shows; the counts
      // ride along for a view that draws them.
      frames.push({
        ...base,
        type: GenerationFrameType.AgentThinkingStep,
        content: text,
        response_metadata: { message: pageProgressMessage(progress), page_progress: progress },
      });
      continue;
    }
    // The text goes in `content` as a plain string, which is what the legacy
    // adapter does. The reducer reads it — the legacy reducer did NOT, which
    // is why every progress message rendered "Processing..."; see
    // frames/thinkingFrames.ts.
    frames.push({
      ...base,
      type: GenerationFrameType.AgentThinkingStep,
      content: text,
      response_metadata: {},
    });
  }

  const terminal = terminalFrame(poll, base);
  if (terminal) frames.push(terminal);

  return frames;
}

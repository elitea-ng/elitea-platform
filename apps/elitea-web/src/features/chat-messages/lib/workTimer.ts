/**
 * When the "Worked for" timer stops (issue 3914).
 *
 * The turn stays busy (`isStreaming`) until `pipeline_finish`, and the worker
 * sends that only after it has settled the run with Main, so the finished
 * answer sits on screen while the turn is still open. The work itself ended
 * at the model's last `agent_llm_end`: from there the timer holds still,
 * unless a step is still running (a tool the model called, a sub-agent).
 * A new `agent_llm_start` or tool call clears `llmEndedAt`, and the timer
 * runs on.
 */

const RUNNING_STATUSES: ReadonlySet<unknown> = new Set(['processing', 'running']);

function epochMs(value: string | number | undefined): number | undefined {
  if (value === undefined || value === '') return undefined;
  const ms = new Date(value).getTime();
  return Number.isNaN(ms) ? undefined : ms;
}

/** The moment the timer stops at, or `undefined` while work is still going on. */
export function workStoppedAtMs(
  actions: readonly { readonly status?: unknown }[],
  llmEndedAt: string | number | undefined,
): number | undefined {
  const endedAt = epochMs(llmEndedAt);
  if (endedAt === undefined) return undefined;
  return actions.some((action) => RUNNING_STATUSES.has(action.status)) ? undefined : endedAt;
}

/**
 * When the "Worked for" timer stops (issue 3914).
 *
 * The turn stays busy (`isStreaming`) until `pipeline_finish`, and the worker
 * sends that only after it has settled the run with Main, so the finished
 * answer sits on screen while the turn is still open. The work itself ended
 * at the model's last `agent_llm_end`: from there the timer holds still,
 * unless something is still going on: a step running or waiting for an
 * approval, or a sub-agent lane still running (swarm children are among the
 * actions while the turn streams).
 * A new `agent_llm_start` or tool call clears `llmEndedAt`, and the timer
 * runs on.
 */

const RUNNING_STATUSES: ReadonlySet<unknown> = new Set(['processing', 'running', 'action_required']);

interface Lane {
  readonly status?: unknown;
  readonly children?: readonly Lane[] | undefined;
}

function laneRunning(lane: Lane): boolean {
  return lane.status === 'running' || (lane.children ?? []).some(laneRunning);
}

function epochMs(value: string | number | undefined): number | undefined {
  if (value === undefined || value === '') return undefined;
  const ms = new Date(value).getTime();
  return Number.isNaN(ms) ? undefined : ms;
}

/** The moment the timer stops at, or `undefined` while work is still going on. */
export function workStoppedAtMs(
  actions: readonly { readonly status?: unknown }[],
  llmEndedAt: string | number | undefined,
  lanes: readonly Lane[] = [],
): number | undefined {
  const endedAt = epochMs(llmEndedAt);
  if (endedAt === undefined) return undefined;
  const ongoing = actions.some((action) => RUNNING_STATUSES.has(action.status)) || lanes.some(laneRunning);
  return ongoing ? undefined : endedAt;
}

/**
 * The figures of the monitoring list, derived from what the server answers:
 * the counts of the tiles, the change against the previous run of the same
 * mode, and the sentence that says why an agent stands where it does.
 */
import type { MonitoringAgent } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { modeLabel, reasonLabel, type MonitoringStatus } from './monitoring';

export type StatusCounts = Readonly<Record<MonitoringStatus, number>>;

export function countByStatus(agents: readonly MonitoringAgent[]): StatusCounts {
  const counts: Record<MonitoringStatus, number> = { passed: 0, warning: 0, failed: 0, not_evaluated: 0 };
  for (const agent of agents) counts[agent.status] += 1;
  return counts;
}

export interface ScoreChange {
  readonly points: number;
  readonly label: string;
}

/**
 * The change of the last score against the run before it of the SAME mode, as
 * the server compares them (a History and a Live score are not alike). Absent
 * when there is no such run.
 */
export function scoreChange(agent: MonitoringAgent): ScoreChange | undefined {
  const last = agent.trend.at(-1);
  if (last === undefined) return undefined;
  const previous = agent.trend.slice(0, -1).findLast((point) => point.mode === last.mode);
  if (previous === undefined) return undefined;
  const points = Math.round(last.score) - Math.round(previous.score);
  return {
    points,
    label: t('features.agentMonitoring.row.change', '{{change}} vs previous {{mode}} run', {
      change: points > 0 ? `+${points}` : String(points),
      mode: modeLabel(last.mode),
    }),
  };
}

/** Why the agent has its status, or undefined for one that simply passed. */
export function statusReason(agent: MonitoringAgent): string | undefined {
  if (agent.status === 'not_evaluated') return reasonLabel(agent.reason);
  if (agent.status === 'failed') {
    return t('features.agentMonitoring.reason.targetMissed', 'At least one dimension misses its target.');
  }
  if (agent.status === 'warning') {
    return t('features.agentMonitoring.reason.scoreFell', 'Every target is met, but the score fell by 10 points or more.');
  }
  return undefined;
}

/** What the last run read: "History · 3 turns", or "Live". */
export function lastRunLabel(agent: MonitoringAgent): string | undefined {
  if (agent.last_run_mode === undefined) return undefined;
  const mode = modeLabel(agent.last_run_mode);
  if (agent.last_run_mode === 'live' || agent.fallback === 'live') return mode;
  return t('features.agentMonitoring.row.modeTurns', '{{mode}} · {{count}} turns', { mode, count: agent.judged_turns });
}

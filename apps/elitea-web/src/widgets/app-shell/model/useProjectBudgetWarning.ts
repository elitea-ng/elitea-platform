/**
 * The project budget-threshold read behind the warning banner (issue 312).
 *
 * `GET /elitea_core/project_budget/prompt_lib/{projectId}/budget` is the
 * member-reachable half of the budgets family. It has existed since #322 with
 * NOTHING calling it — `internal/api/v2/admin/config_schemas.go` says so in its
 * own words — so a project heading for its ceiling got no warning at all, only
 * a hard refusal at 100% from the gateway. This hook is the caller.
 *
 * ## The server decides whether to warn
 *
 * `warning_active` is answered by the server, not derived here. The threshold a
 * scope resolves is the project's own `soft_alert_pct`, else the platform value
 * an operator set through `PUT /console/gateway/budget-alerts`, else 80 — a
 * three-step COALESCE this client cannot see. Comparing `percent_used` to
 * `warning_pct` here would also have to pick `>` or `>=` at the boundary and
 * would pick differently from the gateway's own soft-alert path.
 *
 * `percent_used` is null for an unlimited or disabled scope, and comparing null
 * to a number in JavaScript answers false by coercion rather than by decision —
 * the right answer for the wrong reason, which stops being right as soon as the
 * field changes shape.
 *
 * ## When it reads (ADR-0076 S7c, #4914)
 *
 * The banner has to appear during a session, not only on a reload: a long chat
 * is exactly how a project crosses its threshold. It used to poll every minute
 * in every open shell, although the project stream already carries
 * `budget.soft_alert`: 5,000 shells made 83 requests a second for nothing.
 *
 *  - It reads once at load, and once after a reconnect of the project stream
 *    that followed a drop, because the alert may have been sent in between.
 *    Reconnects read at most once a minute: a proxy that cuts the stream every
 *    few hundred milliseconds would otherwise turn each cut into a read. A
 *    reconnect inside that minute is not forgotten, its read waits for the end
 *    of the minute.
 *  - While the stream is open, a `budget.soft_alert` frame makes it read again
 *    (the server, not this client, decides `warning_active`: the frame says a
 *    budget crossed, not what the banner shows). A read on window focus and
 *    one every 15 minutes remove a banner after a budget was raised.
 *  - Only while no project stream is open does it poll, every minute as before,
 *    from a jittered start so shells that lost the stream together do not
 *    fetch together.
 *
 * "A project stream is open" is read from this hook's own subscription to the
 * stream, not from the realtime status store: the store answers `connected`
 * when ANY channel is open, and an open notifications stream would have stopped
 * the poll while the project stream (the one that carries the alert) was down.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { useQuery, useQueryClient, type UseQueryResult } from '@tanstack/react-query';

import { eliteaFetch } from '@/shared/api/generated/mutator';
import { jitteredDelayMs, useSharedEventSource } from '@/shared/api/sse';
import { unwrapBody } from '@/shared/api/unwrap';
import { getConfig } from '@/shared/config/get-config';

/** One minute, the fallback poll while no project stream is open. */
const BUDGET_POLL_MS = 60_000;
/**
 * Fifteen minutes, the safety read while the project stream IS open: a frame
 * lost to a proxy, or a budget raised in another place, ends in a banner that
 * goes away within a quarter of an hour even if no event said so. Returning to
 * the tab reads too (the app's query defaults refetch a stale query on window
 * focus; this hook does not turn that off).
 */
const BUDGET_STREAM_REFRESH_MS = 15 * 60_000;

/**
 * The fields this widget reads. The response carries more (the authored limit,
 * the remaining amount, the fail mode); none of them belongs in a banner, and
 * the money fields are REDACTED for a member who may not see them — which is
 * why the banner is built from the percentage and the threshold, the two the
 * server never removes.
 */
export interface ProjectBudgetWarning {
  readonly warning_active?: boolean;
  readonly warning_pct?: number;
  readonly percent_used?: number | null;
  readonly period_end?: string;
}

const projectBudgetKeys = {
  all: ['app-shell', 'project-budget'] as const,
  project: (projectId: string) => ['app-shell', 'project-budget', projectId] as const,
};

/** The soft-alert frame of the project stream (`events.EventBudgetSoftAlert`). */
const SOFT_ALERT_EVENT = 'budget.soft_alert';

/**
 * The read after a reconnect: now when the last answer is a minute old, else
 * once at the end of that minute, however many reconnects ask for it.
 */
function useCatchUpRead(queryKey: readonly unknown[], read: () => void): () => void {
  const queryClient = useQueryClient();
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(
    () => () => {
      clearTimeout(timer.current);
      timer.current = undefined;
    },
    [read],
  );
  return useCallback(() => {
    if (timer.current !== undefined) return;
    const state = queryClient.getQueryState(queryKey);
    const last = state?.fetchStatus === 'fetching' ? Date.now() : Math.max(state?.dataUpdatedAt ?? 0, state?.errorUpdatedAt ?? 0);
    const wait = last + BUDGET_POLL_MS - Date.now();
    if (wait <= 0) {
      read();
      return;
    }
    timer.current = setTimeout(() => {
      timer.current = undefined;
      read();
    }, wait);
  }, [queryClient, queryKey, read]);
}

/** The project stream's URL: the one every follower of it shares. */
function useProjectStreamUrl(projectId: string | undefined): string | null {
  const config = getConfig();
  const serverUrl = config.status === 'ok' ? config.config.vite_server_url : null;
  return useMemo(
    () => (projectId !== undefined && projectId !== '' && serverUrl ? `${serverUrl}/events/prompt_lib/${encodeURIComponent(projectId)}` : null),
    [projectId, serverUrl],
  );
}

export function useProjectBudgetWarning(
  projectId: string | undefined,
): UseQueryResult<ProjectBudgetWarning, Error> {
  const queryClient = useQueryClient();
  const enabled = projectId !== undefined && projectId !== '';
  const queryKey = useMemo(() => projectBudgetKeys.project(projectId ?? ''), [projectId]);
  const query = useQuery({
    queryKey,
    enabled,
    // A budget read that fails must not retry the shell into a request loop:
    // the banner is an extra, and its absence is not worth the traffic.
    retry: false,
    queryFn: async (): Promise<ProjectBudgetWarning> =>
      unwrapBody(
        await eliteaFetch<unknown>(`/elitea_core/project_budget/prompt_lib/${projectId ?? ''}/budget`),
      ) as ProjectBudgetWarning,
  });

  const streamUrl = useProjectStreamUrl(projectId);
  const [streamOpen, setStreamOpen] = useState(false);
  /** The stream was down since it last opened: its next open is a RE-connect and asks for a read. */
  const wasDownRef = useRef(false);
  const read = useCallback(() => void queryClient.invalidateQueries({ queryKey }), [queryClient, queryKey]);
  const catchUp = useCatchUpRead(queryKey, read);
  useSharedEventSource(
    enabled ? streamUrl : null,
    'budget-warning',
    { [SOFT_ALERT_EVENT]: read },
    {
      onOpen: () => {
        setStreamOpen(true);
        if (wasDownRef.current) catchUp();
        wasDownRef.current = false;
      },
      onError: () => {
        setStreamOpen(false);
        wasDownRef.current = true;
      },
    },
  );

  // No stream, no event: the minute poll of before, from a jittered start.
  // With the stream open, only the slow safety read.
  const period = streamOpen ? BUDGET_STREAM_REFRESH_MS : BUDGET_POLL_MS;
  const { refetch } = query;
  useEffect(() => {
    if (!enabled) return undefined;
    let timer: ReturnType<typeof setTimeout>;
    const schedule = (wait: number): void => {
      timer = setTimeout(() => {
        void refetch();
        schedule(period);
      }, wait);
    };
    schedule(jitteredDelayMs(period));
    return () => clearTimeout(timer);
  }, [enabled, period, refetch]);

  return query;
}

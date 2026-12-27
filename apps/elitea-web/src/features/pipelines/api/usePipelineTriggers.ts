/**
 * The pipeline editor's cron schedule, read and written through the GENERATED
 * client (#899). A webhook is read and changed by `entities/inbound-webhook`,
 * never here.
 *
 * A pipeline with no schedule answers 200 with `configured: false`, never 404,
 * so "no schedule yet" is a normal state and not an error the settings panel
 * has to render.
 */
import { useCallback } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import {
  deletePipelineSchedule,
  getGetPipelineScheduleQueryKey,
  savePipelineSchedule,
  useGetPipelineSchedule,
} from '@/shared/api/generated/applications/applications';
import type { ThreadTargetFieldsBody } from '@/entities/thread-target';
import type { PipelineSchedule } from '@/shared/api/generated/model';
import { idOrNone, type ProjectId, type VersionId } from '@elitea/client-core/ids';

export interface UsePipelineTriggersResult {
  /** The cron schedule, or `undefined` while the read has not answered. */
  readonly schedule: PipelineSchedule | undefined;
  readonly isFetching: boolean;
  /**
   * Create or replace the schedule. The caller becomes its author. `target`
   * names the `workspace_thread` target or clears it; absent keeps the stored
   * target (ADR-0045 decision 9).
   */
  readonly saveSchedule: (cron: string, target?: ThreadTargetFieldsBody, timezone?: string) => Promise<void>;
  readonly removeSchedule: () => Promise<void>;
}

/** The scope both facilities are keyed by, resolved once for every call below. */
interface TriggerScope {
  readonly projectId: ProjectId;
  readonly versionId: VersionId;
}

/**
 * Both reads answer a DISCRIMINATED union — the 200 body or the error body of
 * a 403 — even though `eliteaFetch` rejects on every non-2xx, so the error arm
 * is unreachable at runtime. Narrowing on `status` rather than casting the
 * union away keeps that arm from silently becoming a `PipelineSchedule` shaped
 * `{error: '...'}` if the mutator's rejection behaviour ever changes.
 */
function okBody<T>(answer: { readonly status: number; readonly data: unknown } | undefined): T | undefined {
  return answer !== undefined && answer.status === 200 ? (answer.data as T) : undefined;
}

function toScope(projectId: string | undefined, versionId: VersionId | undefined): TriggerScope | undefined {
  if (projectId === undefined || projectId === '' || versionId === undefined) return undefined;
  const project = idOrNone(projectId);
  if (project === undefined) return undefined;
  return { projectId: project, versionId };
}

export function usePipelineTriggers(projectId: string | undefined, versionId: VersionId | undefined): UsePipelineTriggersResult {
  const queryClient = useQueryClient();
  const scope = toScope(projectId, versionId);
  const enabled = scope !== undefined;

  const scheduleQuery = useGetPipelineSchedule(scope?.projectId ?? '', scope?.versionId ?? '', { query: { enabled, retry: false } });

  const requireScope = useCallback((): TriggerScope => {
    if (scope === undefined) throw new Error('usePipelineTriggers: projectId/versionId are required to change a trigger');
    return scope;
  }, [scope]);

  const invalidate = useCallback(
    async (target: TriggerScope): Promise<void> => {
      await queryClient.invalidateQueries({ queryKey: getGetPipelineScheduleQueryKey(target.projectId, target.versionId) });
    },
    [queryClient],
  );

  const saveSchedule = useCallback(
    async (cron: string, threadTarget?: ThreadTargetFieldsBody, timezone?: string): Promise<void> => {
      const target = requireScope();
      await savePipelineSchedule(target.projectId, target.versionId, {
        cron,
        active: true,
        ...(timezone === undefined ? {} : { timezone }),
        ...threadTarget,
      });
      await invalidate(target);
    },
    [requireScope, invalidate],
  );

  const removeSchedule = useCallback(
    async (): Promise<void> => {
      const target = requireScope();
      await deletePipelineSchedule(target.projectId, target.versionId);
      await invalidate(target);
    },
    [requireScope, invalidate],
  );

  return {
    schedule: okBody<PipelineSchedule>(scheduleQuery.data),
    isFetching: scheduleQuery.isFetching,
    saveSchedule,
    removeSchedule,
  };
}

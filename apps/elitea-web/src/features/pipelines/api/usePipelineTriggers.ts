/**
 * The pipeline editor's two unattended entry points, read and written
 * through the GENERATED client (#899).
 *
 * WHAT THIS REPLACES. The ported `usePipelineTrigger.ts` +
 * `entities/pipeline/api/pipelineTriggerApi.ts` pair spoke the legacy
 * runtime's single-resource route
 * `/elitea_core/pipeline_trigger/prompt_lib/{p}/pipeline/{v}/trigger`, one
 * `PipelineTrigger` object carrying a `type` discriminator and a
 * schedule/webhook jsonb blob. That route was deleted with #126 and is
 * served by nothing, so every request it made could only 404. Both modules
 * are gone.
 *
 * THE SHAPE IS DIFFERENT, DELIBERATELY. `internal/api/v2/pipelinetriggers`
 * has no trigger-TYPE concept. It serves two INDEPENDENT facilities, each
 * scoped to one pipeline VERSION, and a pipeline may have both at once:
 *
 *   - a cron schedule  — GET/PUT/DELETE `/pipeline_schedules/prompt_lib/{p}/{v}`
 *   - the old inbound trigger — GET/DELETE `/pipeline_triggers/prompt_lib/{p}/{v}`.
 *     It no longer makes a new trigger (409 `webhook_legacy_create_refused`): a
 *     webhook is made on the routes of `entities/inbound-webhook`. It ends at the switch,
 *     so it is read, and revoked, and nothing else.
 *
 * so this hook exposes them as two kinds rather than one `type` field. The
 * plain read never carries a live credential (that is the backend's rule,
 * not a choice made here).
 *
 * A pipeline with neither facility answers 200 with `configured: false` on
 * both reads, never 404 — so "no trigger yet" is a normal state and not an
 * error the settings panel has to render.
 */
import { useCallback } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import {
  deletePipelineSchedule,
  getGetPipelineInboundTriggerQueryKey,
  getGetPipelineScheduleQueryKey,
  revokePipelineInboundTrigger,
  savePipelineSchedule,
  useGetPipelineInboundTrigger,
  useGetPipelineSchedule,
} from '@/shared/api/generated/applications/applications';
import type { ThreadTargetFieldsBody } from '@/entities/thread-target';
import type { PipelineInboundTrigger, PipelineSchedule } from '@/shared/api/generated/model';
import { wireId, wireIdOrNone, type ProjectId, type VersionId } from '@elitea/client-core/ids';

export interface UsePipelineTriggersResult {
  /** The cron schedule, or `undefined` while the read has not answered. */
  readonly schedule: PipelineSchedule | undefined;
  /** The inbound trigger WITHOUT its secret — the plain read never carries one. */
  readonly webhook: PipelineInboundTrigger | undefined;
  readonly isFetching: boolean;
  /**
   * Create or replace the schedule. The caller becomes its author. `target`
   * names the `workspace_thread` target or clears it; absent keeps the stored
   * target (ADR-0045 decision 9).
   */
  readonly saveSchedule: (cron: string, target?: ThreadTargetFieldsBody, timezone?: string) => Promise<void>;
  readonly removeSchedule: () => Promise<void>;
  /** Revoke the old trigger. A webhook is made and changed in the Webhooks window, never here. */
  readonly removeWebhook: () => Promise<void>;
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
  const project = wireIdOrNone(projectId);
  if (project === undefined) return undefined;
  return { projectId: project, versionId };
}

export function usePipelineTriggers(projectId: string | undefined, versionId: VersionId | undefined): UsePipelineTriggersResult {
  const queryClient = useQueryClient();
  const scope = toScope(projectId, versionId);
  const enabled = scope !== undefined;

  const scheduleQuery = useGetPipelineSchedule(wireId(scope?.projectId ?? 0), wireId(scope?.versionId ?? 0), { query: { enabled, retry: false } });
  const webhookQuery = useGetPipelineInboundTrigger(wireId(scope?.projectId ?? 0), wireId(scope?.versionId ?? 0), { query: { enabled, retry: false } });

  const requireScope = useCallback((): TriggerScope => {
    if (scope === undefined) throw new Error('usePipelineTriggers: projectId/versionId are required to change a trigger');
    return scope;
  }, [scope]);

  const invalidate = useCallback(
    async (target: TriggerScope, kind: 'schedule' | 'webhook'): Promise<void> => {
      const queryKey = kind === 'schedule'
        ? getGetPipelineScheduleQueryKey(wireId(target.projectId), wireId(target.versionId))
        : getGetPipelineInboundTriggerQueryKey(wireId(target.projectId), wireId(target.versionId));
      await queryClient.invalidateQueries({ queryKey });
    },
    [queryClient],
  );

  const saveSchedule = useCallback(
    async (cron: string, threadTarget?: ThreadTargetFieldsBody, timezone?: string): Promise<void> => {
      const target = requireScope();
      await savePipelineSchedule(wireId(target.projectId), wireId(target.versionId), {
        cron,
        active: true,
        ...(timezone === undefined ? {} : { timezone }),
        ...threadTarget,
      });
      await invalidate(target, 'schedule');
    },
    [requireScope, invalidate],
  );

  const removeSchedule = useCallback(
    async (): Promise<void> => {
      const target = requireScope();
      await deletePipelineSchedule(wireId(target.projectId), wireId(target.versionId));
      await invalidate(target, 'schedule');
    },
    [requireScope, invalidate],
  );

  const removeWebhook = useCallback(
    async (): Promise<void> => {
      const target = requireScope();
      await revokePipelineInboundTrigger(wireId(target.projectId), wireId(target.versionId));
      await invalidate(target, 'webhook');
    },
    [requireScope, invalidate],
  );

  return {
    schedule: okBody<PipelineSchedule>(scheduleQuery.data),
    webhook: okBody<PipelineInboundTrigger>(webhookQuery.data),
    isFetching: scheduleQuery.isFetching || webhookQuery.isFetching,
    saveSchedule,
    removeSchedule,
    removeWebhook,
  };
}

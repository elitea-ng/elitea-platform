import { useCallback, useState } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import {
  deletePipelineSchedule,
  getGetPipelineScheduleQueryKey,
  savePipelineSchedule,
  useGetPipelineSchedule,
} from '@/shared/api/generated/applications/applications';
import type { PipelineSchedule, PipelineScheduleUpdate } from '@/shared/api/generated/model';
import { scheduleRefusalMessage } from '@/shared/lib/scheduleRefusal';
import { wireId, type VersionId, parseObjectId } from '@elitea/client-core/ids';

/**
 * The data half of the pipeline's schedule card — the client for issue 193
 * (a cron starts a pipeline). The webhooks of the version have their own
 * component and calls (`entities/inbound-webhook`, ADR-0069).
 *
 * ## Why the reads go through `.data` and never through the hook result
 *
 * `eliteaFetch` resolves the whole RESPONSE ENVELOPE — `{ status, data }` —
 * and the generated `as T` cast types that envelope, not the body. Reading a
 * field straight off a query result therefore compiles and is `undefined` at
 * run time on a perfectly successful 200. That defect has shipped twice in
 * this application on one endpoint (issue 132), so every read below unwraps
 * the envelope in one place and hands the caller the BODY.
 *
 * ## Why the writes are plain calls and not generated mutation hooks
 *
 * orval's `react-query` client generates a QUERY hook for every operation in
 * this document, including the writes. Driving a save or a delete through
 * `useQuery` would re-run it on a refetch, so the write functions are called
 * directly and the affected query key is invalidated — the same shape
 * `pages/settings/DefaultModules.tsx` uses.
 */
export interface PipelineTriggerSettings {
  readonly schedule: PipelineSchedule | undefined;
  readonly isLoading: boolean;
  /** The last write that failed, as a message the section can render. */
  readonly error: string | undefined;
  /** The sentence for a refused schedule save (too frequent, unknown time zone), when that is why the last write failed. */
  readonly refusal: string | undefined;
  readonly isBusy: boolean;
  /** `timezone` is an IANA zone name; UTC when the schedule has none. An absent `approval` keeps the stored rule. */
  readonly saveSchedule: (
    cron: string,
    active: boolean,
    timezone: string,
    approval?: PipelineScheduleUpdate['on_approval_required'],
  ) => Promise<void>;
  readonly removeSchedule: () => Promise<void>;
}

/** `undefined` for either id means "this pipeline is not resolved yet"; every query stays disabled. */
export interface PipelineTriggerSettingsInput {
  readonly projectId: string | undefined;
  readonly versionId: VersionId | undefined;
}

function numericProjectId(projectId: string | undefined): number | undefined {
  if (projectId === undefined || projectId === '') return undefined;
  const parsed = parseObjectId(projectId);
  return parsed === null ? undefined : wireId(parsed);
}

export function usePipelineTriggerSettings(input: PipelineTriggerSettingsInput): PipelineTriggerSettings {
  const projectId = numericProjectId(input.projectId);
  const versionId = input.versionId;
  const enabled = projectId !== undefined && versionId !== undefined;
  const queryClient = useQueryClient();

  const [error, setError] = useState<string | undefined>(undefined);
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const [isBusy, setIsBusy] = useState(false);

  const scheduleQuery = useGetPipelineSchedule(projectId ?? 0, wireId(versionId ?? 0), {
    query: { enabled },
  });

  const refresh = useCallback(async (): Promise<void> => {
    if (projectId === undefined || versionId === undefined) return;
    await queryClient.invalidateQueries({ queryKey: getGetPipelineScheduleQueryKey(projectId, wireId(versionId)) });
  }, [queryClient, projectId, versionId]);

  // One wrapper for every write. It is what keeps "a failed write must leave a
  // message a person can read" from being re-decided per action — and what
  // stops a rejected promise from reaching the console as an unhandled
  // rejection while the panel shows nothing.
  const run = useCallback(
    async (action: () => Promise<void>): Promise<void> => {
      if (!enabled) return;
      setIsBusy(true);
      setError(undefined);
      setRefusal(undefined);
      try {
        await action();
        await refresh();
      } catch (cause) {
        setRefusal(scheduleRefusalMessage(cause));
        setError(cause instanceof Error ? cause.message : String(cause));
      } finally {
        setIsBusy(false);
      }
    },
    [enabled, refresh],
  );

  const saveScheduleAction = useCallback(
    (cron: string, active: boolean, timezone: string, approval?: PipelineScheduleUpdate['on_approval_required']) =>
      run(async () => {
        await savePipelineSchedule(projectId ?? 0, wireId(versionId ?? 0), {
          cron,
          active,
          timezone,
          ...(approval === undefined ? {} : { on_approval_required: approval }),
        });
      }),
    [run, projectId, versionId],
  );

  const removeSchedule = useCallback(
    () =>
      run(async () => {
        await deletePipelineSchedule(projectId ?? 0, wireId(versionId ?? 0));
      }),
    [run, projectId, versionId],
  );

  // The envelope is named before it is unwrapped. `eliteaFetch` resolves
  // `{data, status, headers}` and the generated `as T` types that envelope, so
  // the BODY is one `.data` down — not zero (which types as the envelope and
  // reads every field as undefined) and not two.
  const scheduleEnvelope = scheduleQuery.data;

  return {
    schedule: scheduleEnvelope?.status === 200 ? scheduleEnvelope.data : undefined,
    isLoading: enabled && scheduleQuery.isLoading,
    error,
    refusal,
    isBusy,
    saveSchedule: saveScheduleAction,
    removeSchedule,
  };
}

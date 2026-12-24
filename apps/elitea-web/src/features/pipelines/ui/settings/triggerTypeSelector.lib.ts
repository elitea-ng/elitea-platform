import { useCallback, useEffect, useRef } from 'react';

import { threadTargetRefusal, type StoredThreadTarget, type ThreadTargetFieldsBody } from '@/entities/thread-target';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';
import { buildErrorMessage } from '@/shared/lib/http-error';
import { scheduleRefusalMessage } from '@/shared/lib/scheduleRefusal';
import type { SingleSelectOption } from '@/shared/ui/SingleSelect';

import type { UsePipelineTriggersResult } from '../../api/usePipelineTriggers';
import { pipelineErrorMessage } from '../../lib/hooks/pipelineErrorMessage';

/**
 * Split out of `TriggerTypeSelector.tsx` -- constants, pure functions, and
 * the data-mutating custom hooks it composes -- purely to keep that file
 * under the §3.5 400-line budget. See `TriggerTypeSelector.tsx`'s own doc
 * comment for the full provenance and for #899's redesign of this surface.
 */

export const TRIGGER_TYPES = {
  chat_message: 'chat_message',
  schedule: 'schedule',
  webhook: 'webhook',
} as const;

export const TRIGGER_OPTIONS: SingleSelectOption[] = [
  { label: 'Chat Message', value: TRIGGER_TYPES.chat_message },
  { label: 'Schedule', value: TRIGGER_TYPES.schedule },
  { label: 'Webhook', value: TRIGGER_TYPES.webhook },
];

/** The cron the Schedule modal opens on when this pipeline has none yet (baseline: `PipelineScheduleModal`'s own default). */
export const DEFAULT_PIPELINE_CRON = '0 0 * * 6';

export function buildTriggerTooltip(hasInteractiveElements: boolean): string {
  const base = t(
    'pipelines.triggerTypeSelector.tooltipBase',
    'Choose how this pipeline is triggered.\n• Chat Message (default) requires user input.\n• Schedule runs automatically based on a cron expression.\n• Webhook allows external systems to trigger the pipeline via HTTP POST.',
  );
  if (!hasInteractiveElements) return base;
  return `${base}\n\n${t(
    'pipelines.triggerTypeSelector.tooltipInteractiveNote',
    'Note: This pipeline contains HITL, Printer nodes, or interrupts that require user interaction. Only Chat Message trigger is available.',
  )}`;
}

/**
 * **Confirmed regression fix (cluster A2-settings-panels, findings 3 & 4):**
 * every trigger-mutation `catch` below used to report a fixed generic message
 * with no reference to the caught error, discarding the backend's own error
 * text the old app surfaced (`TriggerTypeSelector.jsx`'s
 * `toastError(error?.data?.error || '...')`).
 *
 * The Go backend's error envelope for these operations is the flat
 * `{"error": "message"}` shape (`internal/api/v2/pipelinetriggers/handler.go`'s
 * `writeError`), and `EliteaApiError.message` alone (`mutator.ts`'s
 * `describeFailure`) does NOT carry that text, only `status`/`url` --
 * `shared/lib/http-error.ts`'s `buildErrorMessage` does the `data.error`
 * dispatch. Adapting `EliteaApiError.failure` into the RTK-Query-shaped input
 * it expects is the same pattern `features/chat-conversation-list/lib/
 * errorMessage.ts` and `features/notifications/lib/errorMessage.ts` use;
 * duplicated rather than imported (`no-sideways-features`/R-L3).
 */
function pipelineTriggerErrorMessage(error: unknown, fallback: string): string {
  const refusal = scheduleRefusalMessage(error);
  if (refusal !== undefined) return refusal;
  if (error instanceof EliteaApiError && error.failure.kind === 'http') {
    const built = buildErrorMessage({ status: error.failure.status, originalStatus: error.failure.status, data: error.failure.body });
    if (typeof built === 'string' && built) return built;
  }
  return error instanceof Error || typeof error === 'string' ? pipelineErrorMessage(error) || fallback : fallback;
}

/** Which unattended entry points this pipeline version currently has. */
export interface ConfiguredTriggerKinds {
  readonly hasSchedule: boolean;
  /** At least one webhook of the version (ADR-0069). It is managed in the Webhooks window, never removed from here. */
  readonly hasWebhook: boolean;
  /** The old trigger, which ends at the switch; it can still be revoked. */
  readonly hasLegacyWebhook: boolean;
}

/**
 * What the selector shows as the CURRENT trigger.
 *
 * The backend has no trigger-type column: a schedule row and a trigger token
 * are independent and a pipeline may hold both. "Chat Message" is therefore
 * not a stored state at all -- it is the absence of both, which is exactly
 * what it means for the user (somebody has to type something to start this).
 * When both exist the schedule is shown, because it is the one that starts
 * runs on its own; the webhook is still listed beside it.
 */
export function currentTriggerKind(kinds: ConfiguredTriggerKinds): string {
  if (kinds.hasSchedule) return TRIGGER_TYPES.schedule;
  if (kinds.hasWebhook || kinds.hasLegacyWebhook) return TRIGGER_TYPES.webhook;
  return TRIGGER_TYPES.chat_message;
}

/** A trigger row the selector lists beneath the dropdown. */
export interface TriggerListEntry {
  readonly kind: 'schedule' | 'webhook';
  readonly label: string;
  readonly detail: string;
  /** The stored schedule: a `workspace_thread` target (ADR-0045 decision 9) shows as "Runs on <thread>". */
  readonly target?: StoredThreadTarget | undefined;
}

function webhookDetail(count: number, hasLegacy: boolean): string {
  const parts: string[] = [];
  if (count > 0) parts.push(t('pipelines.triggerTypeSelector.webhookCount', '{{count}} webhook(s)', { count }));
  if (hasLegacy) parts.push(t('pipelines.triggerTypeSelector.webhookLegacy', 'old trigger, ends at the switch'));
  return parts.join(', ');
}

export function buildTriggerList(args: {
  readonly hasSchedule: boolean;
  readonly cron: string | undefined;
  /** How many webhooks the version has, the old trigger not counted. */
  readonly webhookCount: number;
  readonly hasLegacyWebhook: boolean;
  readonly scheduleTarget?: StoredThreadTarget | undefined;
}): readonly TriggerListEntry[] {
  const entries: TriggerListEntry[] = [];
  if (args.hasSchedule) {
    entries.push({ kind: 'schedule', label: t('pipelines.triggerTypeSelector.scheduleRow', 'Schedule'), detail: args.cron ?? '', target: args.scheduleTarget });
  }
  if (args.webhookCount > 0 || args.hasLegacyWebhook) {
    entries.push({ kind: 'webhook', label: t('pipelines.triggerTypeSelector.webhookRow', 'Webhook'), detail: webhookDetail(args.webhookCount, args.hasLegacyWebhook) });
  }
  return entries;
}

/**
 * The auto-reset-to-Chat-Message effect (baseline:
 * `TriggerTypeSelector.jsx:112-143`). "Reset to Chat Message" now means
 * REMOVING whichever unattended entry points exist, since that is what
 * Chat Message is (see {@link currentTriggerKind}).
 */
export function useAutoResetTriggerOnInteractive(args: {
  readonly hasInteractiveElements: boolean;
  readonly kinds: ConfiguredTriggerKinds;
  readonly removeAll: () => Promise<void>;
  readonly onNotifySuccess: ((message: string) => void) | undefined;
  readonly onNotifyError: ((message: string) => void) | undefined;
}): void {
  const { hasInteractiveElements, kinds, removeAll, onNotifySuccess, onNotifyError } = args;
  const prevHasInteractiveRef = useRef(hasInteractiveElements);

  useEffect(() => {
    const becameInteractive = !prevHasInteractiveRef.current && hasInteractiveElements;
    const hasIncompatibleTrigger = kinds.hasSchedule || kinds.hasLegacyWebhook;

    if (becameInteractive && kinds.hasWebhook) {
      // A webhook is the owner's to revoke, so it is never removed here; the person is told it still starts the pipeline.
      onNotifyError?.(
        t(
          'pipelines.triggerTypeSelector.interactiveWithWebhooks',
          'This pipeline now needs a person mid-run, but it still has webhooks. Revoke them in the Webhooks window.',
        ),
      );
    }

    if (becameInteractive && hasIncompatibleTrigger) {
      removeAll()
        .then(() => onNotifySuccess?.(t('pipelines.triggerTypeSelector.resetToChatMessage', 'Trigger reset to Chat Message (pipeline now contains interactive elements)')))
        .catch(() => onNotifyError?.(t('pipelines.triggerTypeSelector.resetFailed', 'Failed to reset trigger')));
    }

    prevHasInteractiveRef.current = hasInteractiveElements;
    // baseline's own deps array (`TriggerTypeSelector.jsx:135-143`).
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasInteractiveElements, kinds.hasSchedule, kinds.hasLegacyWebhook, kinds.hasWebhook]);
}

/**
 * Each handler resolves to the error it caught (already reported through
 * `onNotifyError`, unless it is a refusal of a thread target, which the
 * dialog shows on its field), or to undefined.
 */
export interface TriggerActions {
  readonly handleTriggerTypeChange: (newType: string) => Promise<void>;
  /** `target`: the `workspace_thread` fields (ADR-0045 decision 9), or `target_kind: pipeline` to clear a stored thread; absent keeps the stored target. */
  readonly handleScheduleSubmit: (cronExpression: string, target?: ThreadTargetFieldsBody, timezone?: string) => Promise<unknown>;
  readonly handleDeleteSchedule: () => Promise<unknown>;
  /** Removes the schedule and the old trigger. Webhooks are managed in their own window and are never removed from here. */
  readonly removeAll: () => Promise<void>;
}

interface TriggerActionsArgs {
  readonly triggers: UsePipelineTriggersResult;
  readonly kinds: ConfiguredTriggerKinds;
  readonly setIsUpdating: (value: boolean) => void;
  readonly setIsScheduleModalOpen: (value: boolean) => void;
  readonly setIsWebhookModalOpen: (value: boolean) => void;
  readonly onNotifySuccess: ((message: string) => void) | undefined;
  readonly onNotifyError: ((message: string) => void) | undefined;
}

/** Every trigger-mutating handler (baseline: `TriggerTypeSelector.jsx:154-271`, re-pointed at the schedule and the webhook window). */
export function useTriggerActions(args: TriggerActionsArgs): TriggerActions {
  const { triggers, kinds, setIsUpdating, setIsScheduleModalOpen, setIsWebhookModalOpen, onNotifySuccess, onNotifyError } = args;

  // `withTarget`: the write carries a thread target, so the dialog shows a
  // refusal of it on its field, and the toast would only repeat it.
  const run = useCallback(
    async (action: () => Promise<void>, fallback: string, withTarget = false): Promise<unknown> => {
      try {
        setIsUpdating(true);
        await action();
        return undefined;
      } catch (error) {
        if (!withTarget || threadTargetRefusal(error) === undefined) onNotifyError?.(pipelineTriggerErrorMessage(error, fallback));
        return error;
      } finally {
        setIsUpdating(false);
      }
    },
    [setIsUpdating, onNotifyError],
  );

  const handleScheduleSubmit = useCallback(
    (cronExpression: string, target?: ThreadTargetFieldsBody, timezone?: string) => run(async () => {
      await triggers.saveSchedule(cronExpression, target, timezone);
      onNotifySuccess?.(t('pipelines.triggerTypeSelector.scheduleConfigured', 'Schedule configured successfully'));
    }, t('pipelines.triggerTypeSelector.scheduleConfigureFailed', 'Failed to configure schedule'), target !== undefined),
    [run, triggers, onNotifySuccess],
  );

  const handleDeleteSchedule = useCallback(
    () => run(async () => {
      await triggers.removeSchedule();
      onNotifySuccess?.(t('pipelines.triggerTypeSelector.scheduleRemoved', 'Schedule removed'));
    }, t('pipelines.triggerTypeSelector.removeFailed', 'Failed to remove the trigger')),
    [run, triggers, onNotifySuccess],
  );

  const removeAll = useCallback(async (): Promise<void> => {
    if (kinds.hasSchedule) await triggers.removeSchedule();
    if (kinds.hasLegacyWebhook) await triggers.removeWebhook();
  }, [kinds.hasSchedule, kinds.hasLegacyWebhook, triggers]);

  const handleTriggerTypeChange = useCallback(
    async (newType: string): Promise<void> => {
      if (newType === TRIGGER_TYPES.schedule) {
        setIsScheduleModalOpen(true);
        return;
      }
      if (newType === TRIGGER_TYPES.webhook) {
        setIsWebhookModalOpen(true);
        return;
      }
      if (kinds.hasWebhook) {
        // A webhook belongs to its owner and is revoked by them, one at a time, never as a side effect of this list.
        setIsWebhookModalOpen(true);
        onNotifyError?.(t('pipelines.triggerTypeSelector.webhooksRemain', 'This version still has webhooks. Revoke them in the Webhooks window first.'));
        return;
      }
      await run(async () => {
        await removeAll();
        onNotifySuccess?.(t('pipelines.triggerTypeSelector.updatedToChatMessage', 'Trigger updated to Chat Message'));
      }, t('pipelines.triggerTypeSelector.updateFailed', 'Failed to update trigger'));
    },
    [kinds.hasWebhook, setIsScheduleModalOpen, setIsWebhookModalOpen, run, removeAll, onNotifySuccess, onNotifyError],
  );

  return { handleTriggerTypeChange, handleScheduleSubmit, handleDeleteSchedule, removeAll };
}

import { useCallback, useState } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import type { VersionId } from '@elitea/client-core/ids';

import {
  createInboundWebhook,
  createInboundWebhookGrant,
  getGetPipelineInboundTriggerQueryKey,
  getListInboundWebhookWaitingRunsQueryKey,
  getListProjectInboundWebhooksQueryKey,
  getListVersionInboundWebhooksQueryKey,
  moveInboundWebhookToVersion,
  pauseInboundWebhook,
  regenerateInboundWebhookSecret,
  resumeInboundWebhook,
  revokeInboundWebhook,
  revokePipelineInboundTrigger,
  rotateInboundWebhookSecret,
  withdrawAllInboundWebhookGrants,
  withdrawInboundWebhookGrant,
  putInboundWebhookGrantSettings,
  renewInboundWebhookGrant,
  getGetInboundWebhookGrantSettingsQueryKey,
} from '@/shared/api/generated/applications/applications';
import type { CreateInboundWebhookGrantRequest, CreateInboundWebhookRequest, InboundWebhook } from '@/shared/api/generated/model';

import type { WebhookScope } from './useVersionWebhooks';

/** What a person may do with a webhook. Every action but the old trigger's revoke is the owner's. */
export interface WebhookActions {
  /** True while a call is in flight: every control is off. */
  readonly busy: boolean;
  /** The last call that was refused, kept as the error so the caller can read its code. */
  readonly error: unknown;
  readonly clearError: () => void;
  /** Each action answers the webhook (with its secret when the server sent one), or undefined when it was refused. */
  readonly create: (body: CreateInboundWebhookRequest) => Promise<InboundWebhook | undefined>;
  readonly pause: (webhook: InboundWebhook) => Promise<InboundWebhook | undefined>;
  readonly resume: (webhook: InboundWebhook, signingToken?: string) => Promise<InboundWebhook | undefined>;
  readonly rotate: (webhook: InboundWebhook, overlapHours: number, signingToken?: string) => Promise<InboundWebhook | undefined>;
  readonly regenerate: (webhook: InboundWebhook, signingToken?: string) => Promise<InboundWebhook | undefined>;
  readonly move: (webhook: InboundWebhook, versionId: VersionId) => Promise<InboundWebhook | undefined>;
  readonly revoke: (webhook: InboundWebhook) => Promise<InboundWebhook | undefined>;
  readonly revokeLegacy: () => Promise<boolean>;
  /** Lets the runs of the webhook use the named tools without asking. The answer is the webhook with its NEW secret: making a grant replaces the secret. */
  readonly grant: (webhook: InboundWebhook, body: CreateInboundWebhookGrantRequest) => Promise<InboundWebhook | undefined>;
  /** Moves the end of the grant to `expiresAt`. It widens nothing and keeps the secret; true when it went through. */
  readonly renewGrant: (webhook: InboundWebhook, expiresAt: string) => Promise<boolean>;
  /** Ends the grant of the webhook; true when it went through. */
  readonly withdrawGrant: (webhook: InboundWebhook) => Promise<boolean>;
  /** Ends every grant of the project; the number ended, or undefined when refused. */
  readonly withdrawAll: () => Promise<number | undefined>;
  /** Turns "run without asking" on or off for the project. */
  readonly setProjectSwitch: (enabled: boolean) => Promise<boolean>;
}

function bodyOf(answer: { readonly status: number; readonly data: unknown }): InboundWebhook | undefined {
  return answer.status >= 200 && answer.status < 300 ? (answer.data as InboundWebhook) : undefined;
}

function secretBody(signingToken: string | undefined): { secret: string } | undefined {
  return signingToken === undefined || signingToken.trim() === '' ? undefined : { secret: signingToken.trim() };
}

/**
 * The writes of the Webhooks section, through the generated client. The
 * secret is in the answer of create, rotate, regenerate and the resume of a
 * suspended webhook and nowhere else; it is handed to the caller and never
 * written into the query cache, so it does not outlive the dialog that shows it.
 */
export function useWebhookActions(scope: WebhookScope | undefined): WebhookActions {
  const queryClient = useQueryClient();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(undefined);

  const refresh = useCallback(async (): Promise<void> => {
    if (scope === undefined) return;
    const version = scope.version;
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: getListProjectInboundWebhooksQueryKey(scope.project) }),
      queryClient.invalidateQueries({ queryKey: getListInboundWebhookWaitingRunsQueryKey(scope.project) }),
      ...(version === undefined
        ? []
        : [
            queryClient.invalidateQueries({ queryKey: getListVersionInboundWebhooksQueryKey(scope.project, version) }),
            queryClient.invalidateQueries({ queryKey: getGetPipelineInboundTriggerQueryKey(scope.project, version) }),
          ]),
    ]);
  }, [queryClient, scope]);

  // One wrapper for every write: the list is read again after a refusal too,
  // because a 409 or 404 means the list the person was looking at is stale.
  const run = useCallback(
    async <T,>(call: () => Promise<T>): Promise<T | undefined> => {
      if (scope === undefined) return undefined;
      setBusy(true);
      setError(undefined);
      try {
        const answer = await call();
        await refresh();
        return answer;
      } catch (cause) {
        setError(cause);
        await refresh();
        return undefined;
      } finally {
        setBusy(false);
      }
    },
    [scope, refresh],
  );

  const webhookCall = useCallback(
    (call: (project: string) => Promise<{ readonly status: number; readonly data: unknown }>) =>
      run(async () => bodyOf(await call(scope?.project ?? ''))),
    [run, scope],
  );

  return {
    busy,
    error,
    clearError: useCallback(() => setError(undefined), []),
    create: useCallback((body) => webhookCall((project) => createInboundWebhook(project, scope?.version ?? '', body)), [webhookCall, scope]),
    pause: useCallback((hook) => webhookCall((project) => pauseInboundWebhook(project, hook.id)), [webhookCall]),
    resume: useCallback((hook, token) => webhookCall((project) => resumeInboundWebhook(project, hook.id, secretBody(token))), [webhookCall]),
    rotate: useCallback(
      (hook, overlapHours, token) =>
        webhookCall((project) => rotateInboundWebhookSecret(project, hook.id, { overlap_hours: overlapHours, ...secretBody(token) })),
      [webhookCall],
    ),
    regenerate: useCallback((hook, token) => webhookCall((project) => regenerateInboundWebhookSecret(project, hook.id, secretBody(token))), [webhookCall]),
    move: useCallback((hook, versionId) => webhookCall((project) => moveInboundWebhookToVersion(project, hook.id, { version_id: versionId })), [webhookCall]),
    revoke: useCallback((hook) => webhookCall((project) => revokeInboundWebhook(project, hook.id)), [webhookCall]),
    grant: useCallback(
      (hook, body) =>
        run(async () => {
          const answer = await createInboundWebhookGrant(scope?.project ?? '', hook.id, body);
          return answer.status === 201 ? answer.data.webhook : undefined;
        }),
      [run, scope],
    ),
    renewGrant: useCallback(
      async (hook, expiresAt) =>
        (await run(async () => {
          await renewInboundWebhookGrant(scope?.project ?? '', hook.id, { expires_at: expiresAt });
          return true;
        })) === true,
      [run, scope],
    ),
    withdrawGrant: useCallback(
      async (hook) =>
        (await run(async () => {
          await withdrawInboundWebhookGrant(scope?.project ?? '', hook.id);
          return true;
        })) === true,
      [run, scope],
    ),
    withdrawAll: useCallback(
      () =>
        run(async () => {
          const answer = await withdrawAllInboundWebhookGrants(scope?.project ?? '');
          return (answer.data as { readonly withdrawn?: number }).withdrawn ?? 0;
        }),
      [run, scope],
    ),
    setProjectSwitch: useCallback(
      async (enabled) =>
        (await run(async () => {
          await putInboundWebhookGrantSettings(scope?.project ?? '', { project_enabled: enabled });
          await queryClient.invalidateQueries({ queryKey: getGetInboundWebhookGrantSettingsQueryKey(scope?.project ?? '') });
          return true;
        })) === true,
      [run, scope, queryClient],
    ),
    revokeLegacy: useCallback(
      async () =>
        (await run(async () => {
          await revokePipelineInboundTrigger(scope?.project ?? '', scope?.version ?? '');
          return true;
        })) === true,
      [run, scope],
    ),
  };
}

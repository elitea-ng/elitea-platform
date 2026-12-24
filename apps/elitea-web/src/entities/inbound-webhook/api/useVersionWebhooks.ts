import { useMemo } from 'react';

import {
  useGetPipelineInboundTrigger,
  useListVersionInboundWebhooks,
} from '@/shared/api/generated/applications/applications';
import type { InboundWebhook, PipelineInboundTrigger } from '@/shared/api/generated/model';
import { wireId, wireIdOrNone, type VersionId } from '@elitea/client-core/ids';

/** The project and the version a webhook list belongs to, as the calls spell them. */
export interface WebhookScope {
  /** The project, as the new routes take it. */
  readonly project: string;
  /** The version, as the new routes take it. */
  readonly version: string;
  /** Both again as numbers, for the old trigger route that the list still reads. */
  readonly projectNumber: number;
  readonly versionNumber: number;
}

/** Undefined until both ids are known: the section offers nothing for a version the page does not have yet. */
export function toWebhookScope(projectId: string | undefined, versionId: VersionId | undefined): WebhookScope | undefined {
  if (projectId === undefined || versionId === undefined) return undefined;
  const projectNumber = wireIdOrNone(projectId);
  const versionNumber = wireIdOrNone(wireId(versionId));
  if (projectNumber === undefined || versionNumber === undefined) return undefined;
  return { project: String(projectNumber), version: String(versionNumber), projectNumber, versionNumber };
}

function okBody<T>(answer: { readonly status: number; readonly data: unknown } | undefined): T | undefined {
  return answer !== undefined && answer.status === 200 ? (answer.data as T) : undefined;
}

export interface VersionWebhooks {
  /** The live webhooks of the version, newest first, never with a secret. */
  readonly webhooks: readonly InboundWebhook[];
  /** The old trigger of the version while it is live; it ends at the switch. Read only, except revoke. */
  readonly legacy: PipelineInboundTrigger | undefined;
  /** The list stopped at its limit: there are more webhooks than are shown. */
  readonly truncated: boolean;
  readonly isLoading: boolean;
  readonly isError: boolean;
}

const NONE: readonly InboundWebhook[] = [];

/**
 * The webhooks of one agent or pipeline version and its old trigger.
 * The old trigger is the one made through the trigger route that no longer
 * makes new ones; a revoked one is not shown.
 */
export function useVersionWebhooks(scope: WebhookScope | undefined): VersionWebhooks {
  const enabled = scope !== undefined;
  const list = useListVersionInboundWebhooks(scope?.project ?? '', scope?.version ?? '', undefined, {
    query: { enabled, retry: false },
  });
  const legacy = useGetPipelineInboundTrigger(scope?.projectNumber ?? 0, scope?.versionNumber ?? 0, {
    query: { enabled, retry: false },
  });
  const body = okBody<{ readonly items: readonly InboundWebhook[]; readonly truncated?: boolean }>(list.data);
  const items = body?.items;
  const truncated = body?.truncated === true;
  const trigger = okBody<PipelineInboundTrigger>(legacy.data);
  return useMemo(
    () => ({
      webhooks: items ?? NONE,
      legacy: trigger?.configured === true && trigger.revoked_at === undefined ? trigger : undefined,
      truncated,
      isLoading: enabled && list.isLoading,
      isError: list.isError,
    }),
    [items, trigger, truncated, enabled, list.isLoading, list.isError],
  );
}

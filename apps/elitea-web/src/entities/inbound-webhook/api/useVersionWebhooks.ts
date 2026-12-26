import { useMemo } from 'react';

import {
  useGetPipelineInboundTrigger,
  useListProjectInboundWebhooks,
  useListVersionInboundWebhooks,
} from '@/shared/api/generated/applications/applications';
import type { InboundWebhook, PipelineInboundTrigger } from '@/shared/api/generated/model';
import { parseObjectId, type VersionId } from '@elitea/client-core/ids';

/** The project and the version a webhook list belongs to, as the calls spell them. */
export interface WebhookScope {
  /** The project GUID. */
  readonly project: string;
  /** The version GUID. Absent for the list of the whole project. */
  readonly version?: string;
}

/**
 * Undefined until the ids are known: the section offers nothing for a version
 * the page does not have yet. With `wholeProject` there is no version and the
 * scope is the project alone.
 */
export function toWebhookScope(
  projectId: string | undefined,
  versionId: VersionId | undefined,
  wholeProject = false,
): WebhookScope | undefined {
  if (projectId === undefined) return undefined;
  const project = parseObjectId(projectId);
  if (project === null) return undefined;
  if (wholeProject) return { project };
  if (versionId === undefined) return undefined;
  const version = parseObjectId(versionId);
  return version === null ? undefined : { project, version };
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

type WebhookItems = { readonly items: readonly InboundWebhook[]; readonly truncated?: boolean };

/** The list of the version or, with no version, of the whole project: one of them is read, the other stays off. */
function useActiveList(scope: WebhookScope | undefined, ownerId: string | undefined) {
  const project = scope?.project ?? '';
  const ofVersion = scope?.version !== undefined;
  const list = useListVersionInboundWebhooks(project, scope?.version ?? '', undefined, { query: { enabled: ofVersion, retry: false } });
  // `owner_id` narrows the list for an administrator and is ignored by the server for anyone else.
  const projectList = useListProjectInboundWebhooks(project, ownerId === undefined ? undefined : { owner_id: ownerId }, {
    query: { enabled: scope !== undefined && !ofVersion, retry: false },
  });
  return ofVersion ? list : projectList;
}

/**
 * The webhooks of one agent or pipeline version and its old trigger, or, with
 * a scope that has no version, the webhooks of the whole project. The old
 * trigger is the one made through the trigger route that no longer makes new
 * ones; a revoked one is not shown.
 */
export function useVersionWebhooks(scope: WebhookScope | undefined, ownerId?: string): VersionWebhooks {
  const active = useActiveList(scope, ownerId);
  const legacy = useGetPipelineInboundTrigger(scope?.project ?? '', scope?.version ?? '', {
    query: { enabled: scope?.version !== undefined, retry: false },
  });
  const body = okBody<WebhookItems>(active.data);
  const items = body?.items;
  const truncated = body?.truncated === true;
  const trigger = okBody<PipelineInboundTrigger>(legacy.data);
  const enabled = scope !== undefined;
  return useMemo(
    () => ({
      webhooks: items ?? NONE,
      legacy: trigger?.configured === true && trigger.revoked_at === undefined ? trigger : undefined,
      truncated,
      isLoading: enabled && active.isLoading,
      isError: active.isError,
    }),
    [items, trigger, truncated, enabled, active.isLoading, active.isError],
  );
}

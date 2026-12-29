import { eliteaFetch } from '@/shared/api/generated/mutator';

import type { AgentToolAssociation } from './types';
import { type AgentId, type ToolkitId, type VersionId } from '@elitea/client-core/ids';

/**
 * The ONE real "attach/detach a toolkit instance to a version" call, shared
 * by `ui/ToolMenu.tsx` (attach) and `lib/hooks/useDisassociateToolkit.hooks.ts`
 * (detach). `PATCH /elitea_core/tool/prompt_lib/{project_id}/{toolkit_id}`
 * with `has_relation` — see `ToolMenu.tsx`'s own module doc comment for why
 * there is no orval-generated wrapper for it and why calling `eliteaFetch`
 * directly is the established pattern here.
 *
 * Go side (`internal/api/v2/toolkits/handler.go`'s `Update` ->
 * `updateToolRelation`, read directly, not inferred):
 *  - `has_relation: true`  -> `INSERT INTO p_{id}.entity_tool_mapping
 *    (entity_version_id, entity_id, entity_type, tool_id[, selected_tools])
 *    ... ON CONFLICT (entity_version_id, tool_id, entity_type)`, `DO NOTHING`
 *    without a `selected_tools` key and `DO UPDATE SET selected_tools` with
 *    one (#248)
 *  - `has_relation: false` -> `DELETE FROM p_{id}.entity_tool_mapping WHERE
 *    entity_version_id = $1 AND tool_id = $2`
 * and `applications/handler.go`'s `fetchVersionDetails` reads that same
 * table back into `version_details.tools[]`, so both directions genuinely
 * round-trip.
 *
 * **ABSENT vs EMPTY `selected_tools`.** The key is put on the wire only when
 * the caller passes one, and the handler keys on its PRESENCE, not its
 * length: an attach says nothing about the selection and must not wipe a
 * saved one, while `[]` ("I unchecked the last tool") is a real edit that
 * has to land. `selectedTools: []` and `selectedTools: undefined` are
 * therefore two DIFFERENT requests — do not collapse them with `?? []`.
 *
 * **The URL's `{toolkit_id}` is `elitea_tools.id`, i.e. the version tool
 * row's `tool_id`.** On a toolkit row `id` is the same GUID; on a sub-agent
 * row of an old tenant `id` names the agent and there is no `tool_id` — see
 * `resolveToolkitId` below.
 */
export interface ToolkitRelationParams {
  readonly projectId: string;
  readonly applicationId: AgentId;
  readonly versionId: VersionId;
  /** `elitea_tools.id` — use {@link resolveToolkitId} when starting from a version's `tools[]` row. */
  readonly toolkitId: ToolkitId;
  readonly hasRelation: boolean;
  /** The FULL resulting `selected_tools` list. Omit it (do not pass `[]`) when the request is not about the selection — see the module doc comment. Ignored when `hasRelation` is false. */
  readonly selectedTools?: readonly string[] | undefined;
  /** "Keep ready" of the link (ADR-0073). Omit it when the request is not about it: a request that does not state it never changes the stored value. */
  readonly keepReady?: boolean | undefined;
}

/** Rejects (does not resolve `false`) on failure — `eliteaFetch` throws `EliteaApiError`; callers that want a boolean wrap it themselves. */
export async function setToolkitRelation({
  projectId,
  applicationId,
  versionId,
  toolkitId,
  hasRelation,
  selectedTools,
  keepReady,
}: ToolkitRelationParams): Promise<void> {
  await eliteaFetch(`/elitea_core/tool/prompt_lib/${projectId}/${toolkitId}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      entity_version_id: versionId,
      entity_id: applicationId,
      // Hardcoded to 'agent' for both agents and pipelines, exactly as the
      // baseline's own `useAssociateToolkit`/`useDisassociateToolkit` did
      // (verified against `apps/elitea-ui/src/hooks/application/
      // useLibraryToolkits.js` and `useDisassociateToolkit.hooks.js`), and as
      // the already-landed attach path in `ToolMenu.tsx` does. The DELETE
      // branch does not filter on `entity_type` at all, and the INSERT's
      // unique key includes it, so the attach and the detach must agree on
      // this literal or a detach silently matches nothing.
      entity_type: 'agent',
      has_relation: hasRelation,
      // Presence is the signal; see the module doc comment. A spread of an
      // empty object is what keeps the key OFF the wire entirely rather than
      // sending `"selected_tools": null`, which the handler would also have
      // to treat as absent.
      ...(selectedTools === undefined ? {} : { selected_tools: selectedTools }),
      ...(keepReady === undefined ? {} : { keep_ready: keepReady }),
    }),
  });
}

/**
 * The `elitea_tools.id` to address a version `tools[]` row by, or nothing for a
 * row without a toolkit (a sub-agent row of an old tenant, which takes the
 * separate `updateApplicationRelation` path instead).
 */
export function resolveToolkitId(tool: AgentToolAssociation): string | undefined {
  return tool.tool_id;
}

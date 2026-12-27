/**
 * The pipeline draft of ADR-0037 amendment 1, as the dialog reads it.
 *
 * The shapes are the contract's own (`PipelineDraft` and the schemas it
 * names). A draft is read whole or not at all: one reach item the app cannot
 * read must not vanish from the review, so a draft with a malformed part is
 * refused instead of shown with a gap.
 */
import { load } from 'js-yaml';

import { PipelineDraft as PipelineDraftSchema, type PipelineDraftOutput } from '@/shared/api/generated/model/pipelineDraft.zod';

export type PipelineDraftResult = PipelineDraftOutput;
export type PipelineReach = PipelineDraftResult['reach'][number];
export type PipelineDraftDiff = PipelineDraftResult['diff'];
export type PipelineDraftScope = PipelineDraftResult['scope'];

/** The draft in a `draft.complete` frame or a one-shot answer, or undefined when it is not one. */
export function readPipelineDraft(data: unknown): PipelineDraftResult | undefined {
  const parsed = PipelineDraftSchema.safeParse(data);
  return parsed.success ? parsed.data : undefined;
}

export type PipelineDraftMode = 'build' | 'edit';

/** The saved version an Edit with AI click works on. */
interface PipelineDraftBase {
  readonly applicationId: string;
  readonly versionId: string;
  /** The SHA-256 (hex) of the saved version's `instructions`: the revision the editor holds. */
  readonly baseRevision: string;
}

export interface PipelineDraftRequest {
  readonly mode: PipelineDraftMode;
  readonly description: string;
  /** Required for `edit`. */
  readonly base?: PipelineDraftBase | undefined;
  /** The nodes selected on the canvas; sent only for `edit`. */
  readonly selectedNodeIds?: readonly string[] | undefined;
}

/** The route of a request: `/elitea_core/<verb>_pipeline_draft[_stream]/prompt_lib/{project_id}`. */
export function pipelineDraftPath(projectId: string, mode: PipelineDraftMode, stream: boolean): string {
  const verb = mode === 'build' ? 'generate' : 'edit';
  return `/elitea_core/${verb}_pipeline_draft${stream ? '_stream' : ''}/prompt_lib/${projectId}`;
}

/** The body of a request. The server reads the saved version itself: the dialog sends ids, a revision and a selection, never the pipeline. */
export function pipelineDraftBody(request: PipelineDraftRequest): Record<string, unknown> {
  const description = request.description.trim();
  if (request.mode === 'build' || request.base === undefined) return { user_description: description };
  const selected = request.selectedNodeIds ?? [];
  return {
    user_description: description,
    application_id: request.base.applicationId,
    version_id: request.base.versionId,
    base_revision: request.base.baseRevision,
    ...(selected.length > 0 ? { selected_node_ids: [...selected] } : {}),
  };
}

/** The hex SHA-256 of a text, as the server computes the revision of a saved version. Undefined where the browser has no `crypto.subtle`. */
export async function sha256Hex(text: string): Promise<string | undefined> {
  const subtle = globalThis.crypto?.subtle;
  if (subtle === undefined) return undefined;
  const digest = await subtle.digest('SHA-256', new TextEncoder().encode(text));
  return [...new Uint8Array(digest)].map((byte) => byte.toString(16).padStart(2, '0')).join('');
}

/** A pipeline of more than this many bytes of YAML goes to the model as a skeleton plus the selected nodes (the server's starting budget, ADR-0037 amendment 1). */
export const WHOLE_PIPELINE_BUDGET_BYTES = 48 * 1024;

export function needsSelection(savedInstructions: string): boolean {
  return new TextEncoder().encode(savedInstructions).length > WHOLE_PIPELINE_BUDGET_BYTES;
}

/** The ids of the nodes in a saved pipeline's text; empty when the text cannot be read. */
export function savedNodeIds(savedInstructions: string): ReadonlySet<string> {
  try {
    const nodes = (load(savedInstructions) as { readonly nodes?: unknown } | null)?.nodes;
    if (!Array.isArray(nodes)) return new Set();
    return new Set(nodes.flatMap((node: unknown) => (typeof (node as { id?: unknown } | null)?.id === 'string' ? [(node as { id: string }).id] : [])));
  } catch {
    return new Set();
  }
}

import {
  parseSkippedCapabilities,
  withoutUncalledTools,
  type CalledTool,
  type SkippedCapabilities,
} from '@elitea/client-core/stream';

import type { NodeEvent } from '@/features/chat/frames';
import type { ToolStep } from '@/features/chat/toolActivity';

/**
 * "Some tools were not available in this reply" (#3592, #4044 item 1): what
 * the turn was configured with but could not serve, as the web app shows it.
 * The worker names it as `skipped_capabilities` in the `response_metadata` of
 * the turn's `agent_start` and final frames; Main keeps the final list on the
 * answer's `meta`, so a reloaded answer shows the same notice. A toolkit whose
 * credential was deleted is one of them (#4028, `toolkit.credential_unavailable`):
 * the turn runs without it and says why here.
 *
 * Parsing and the #4051 rule (a single left-out tool is named only when the
 * reply called it) are client-core's, shared with web.
 */

const record = (value: unknown): Record<string, unknown> | null =>
  value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : null;

/** A frame of the answering agent itself, not of a sub-agent it called (web's `isRootAnswerFrame`). */
function isRootFrame(meta: Record<string, unknown>): boolean {
  for (const holder of [meta, record(meta.metadata), record(record(meta.tool_meta)?.metadata)]) {
    if (holder === null) continue;
    if (typeof holder.parent_agent_name === 'string' && holder.parent_agent_name !== '') return false;
    if (typeof holder.parent_agent_call_id === 'string' && holder.parent_agent_call_id !== '') return false;
    if (Array.isArray(holder.parent_agent_path) && holder.parent_agent_path.length > 0) return false;
  }
  return true;
}

/** The raw `skipped_capabilities` a frame carries for the answer, or undefined. */
export function skippedOfFrame(node: NodeEvent): unknown {
  const meta = record(node.response_metadata);
  const raw = meta?.skipped_capabilities;
  if (meta === null || raw === undefined || !isRootFrame(meta)) return undefined;
  return parseSkippedCapabilities(raw).items.length > 0 ? raw : undefined;
}

/** The calls the reply made, as the #4051 filter reads them. */
export function calledTools(steps: readonly ToolStep[]): CalledTool[] {
  return steps.map((step) => ({ name: step.name, toolkit: step.toolkit ?? undefined }));
}

/** What the notice under an answer names: the stored or live list, with tools the reply never called dropped. */
export function skippedForAnswer(raw: unknown, steps: readonly ToolStep[]): SkippedCapabilities {
  return withoutUncalledTools(parseSkippedCapabilities(raw), calledTools(steps));
}

/**
 * The reason a toolkit participant was left out of the newest answer, by its
 * name (the worker names a toolkit by its display name), for the participants
 * sheet. Empty when the newest answer left nothing out, or said nothing.
 */
export function leftOutToolkitReasons(raw: unknown): ReadonlyMap<string, string> {
  const reasons = new Map<string, string>();
  for (const item of parseSkippedCapabilities(raw).items) {
    if (item.kind === 'toolkit' && !reasons.has(item.name)) reasons.set(item.name, item.reason.replace(/\.$/, ''));
  }
  return reasons;
}

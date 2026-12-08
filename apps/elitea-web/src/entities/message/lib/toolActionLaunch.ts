import type { MessageParticipantToolWire, ToolCallStepWire } from './wire';

function scalarId(value: unknown): string {
  if (typeof value === 'string') return value;
  if (typeof value === 'number') return String(value);
  return '';
}

function inputsRecord(raw: unknown): Readonly<Record<string, unknown>> | undefined {
  return typeof raw === 'object' && raw !== null ? (raw as Readonly<Record<string, unknown>>) : undefined;
}

function toolMatchesTarget(
  tool: MessageParticipantToolWire,
  idStr: string,
  nameStr: string,
): boolean {
  const rec = tool as Readonly<Record<string, unknown>>;
  const toolId = scalarId(rec['id']) || scalarId(rec['entity_id']);
  if (idStr !== '' && toolId === idStr) return true;
  return nameStr !== '' && (tool.name === nameStr || tool.toolkit_name === nameStr);
}

/** Resolves the settled end timestamp for a persisted thinking or tool-call step. */
export function resolveActionEndedAt(timestampFinish?: string, timestampStart?: string): string {
  if (timestampFinish) return timestampFinish;
  return timestampStart ?? '';
}

/**
 * The persisted row a restored step came from, carried onto the draft so
 * `ToolModal` can fetch that one row's heavy columns when the pin is opened (#951).
 */
export function traceStepIdentity(step: { readonly trace_step_id?: number; readonly trace_message_group_id?: number }): {
  traceStepId?: number;
  traceMessageGroupId?: number;
} {
  if (step.trace_step_id === undefined || step.trace_message_group_id === undefined) return {};
  return { traceStepId: step.trace_step_id, traceMessageGroupId: step.trace_message_group_id };
}

function isLaunchCandidate(
  step: ToolCallStepWire,
  tools: readonly MessageParticipantToolWire[] | undefined,
): tools is readonly MessageParticipantToolWire[] {
  const stepName = step.tool_name ?? step.name ?? '';
  return stepName.toLowerCase() === 'launch_capability' && !step.tool_meta?.display_target && Boolean(tools?.length);
}

/**
 * Resolves the target entity display name for `launch_capability` calls from
 * participant tool metadata when the step's `tool_meta.display_target` is unset.
 */
export function resolveLaunchTargetFromTools(
  step: ToolCallStepWire,
  tools: readonly MessageParticipantToolWire[] | undefined,
): string | undefined {
  if (!isLaunchCandidate(step, tools)) return undefined;
  const inputs = inputsRecord(step.tool_inputs);
  if (!inputs) return undefined;
  const idStr = scalarId(inputs['id']);
  const nameStr = typeof inputs['name'] === 'string' ? inputs['name'] : '';
  const matched = tools.find((tool) => toolMatchesTarget(tool, idStr, nameStr));
  return matched?.name ?? matched?.toolkit_name;
}

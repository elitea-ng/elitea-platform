/**
 * A `load_skill` or `read_project_context` call that found nothing (#4103): the
 * tool answers `{"status": "not_found"}` without an `error`. It is an expected
 * answer, so the step reads "not found" and not "Loaded" or "Failed".
 */
const INSTRUCTION_TOOLS = new Set(['load_skill', 'read_project_context']);

interface InstructionStep {
  readonly name?: string | undefined;
  readonly original_name?: string | undefined;
  readonly toolOutputs?: unknown;
}

function outputStatus(outputs: unknown): unknown {
  let value = outputs;
  if (typeof value === 'string') {
    try {
      value = JSON.parse(value) as unknown;
    } catch {
      return undefined;
    }
  }
  return typeof value === 'object' && value !== null && 'status' in value ? value.status : undefined;
}

export function isInstructionNotFound(action: InstructionStep): boolean {
  const name = (action.original_name?.trim() || action.name?.trim() || '').toLowerCase();
  return INSTRUCTION_TOOLS.has(name) && outputStatus(action.toolOutputs) === 'not_found';
}

interface StepLabel {
  readonly labelKey: string;
  readonly labelDefault: string;
}

export function contextLabel(action: InstructionStep, isRunning: boolean): StepLabel {
  if (isRunning) return { labelKey: 'features.chatMessages.stepCategory.contextLoading', labelDefault: 'Loading project context:' };
  if (isInstructionNotFound(action)) return { labelKey: 'features.chatMessages.stepCategory.contextNotFound', labelDefault: 'Not configured:' };
  return { labelKey: 'features.chatMessages.stepCategory.context', labelDefault: 'Loaded project context:' };
}

export function skillLabel(action: InstructionStep, isRunning: boolean, byModel: boolean): StepLabel {
  if (isRunning) return { labelKey: 'features.chatMessages.stepCategory.skillLoading', labelDefault: 'Loading skill:' };
  if (isInstructionNotFound(action)) return { labelKey: 'features.chatMessages.stepCategory.skillNotFound', labelDefault: 'Skill not found:' };
  if (byModel) return { labelKey: 'features.chatMessages.stepCategory.skillUsedByModel', labelDefault: 'Skill used by the model:' };
  return { labelKey: 'features.chatMessages.stepCategory.skill', labelDefault: 'Loaded skill:' };
}

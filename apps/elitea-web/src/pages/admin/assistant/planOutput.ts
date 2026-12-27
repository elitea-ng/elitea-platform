/**
 * The plan a plan tool answered, read from the result of the tool call in the
 * turn's events (ADR-0064 section 4: "plans show in the panel as a card").
 *
 * The card shows what the server wrote in the plan and nothing else, and it
 * links to the plan's own page by its id: the address in the result is never
 * followed, so the id is the only part of the result that decides where the
 * person goes, and it must have the form the server gives.
 */
export interface PlanCardData {
  readonly id: string;
  readonly title: string;
  readonly steps: readonly string[];
  readonly warnings: readonly string[];
  readonly expiresAt: string | null;
}

/** The one tool of the worker through which the assistant calls a console tool by name. */
const CALL_TOOL = 'call_console_tool';

/** The id a plan has (`pl_` and 32 hex digits). */
const PLAN_ID = /^pl_[0-9a-f]{32}$/;

function asRecord(value: unknown): Readonly<Record<string, unknown>> | null {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Readonly<Record<string, unknown>>)
    : null;
}

/** A tool result arrives as an object, as JSON text, or wrapped as a tool answer of the protocol. */
function unwrap(output: unknown, depth = 0): Readonly<Record<string, unknown>> | null {
  if (depth > 6) return null;
  if (typeof output === 'string') {
    try {
      return unwrap(JSON.parse(output) as unknown, depth + 1);
    } catch {
      return null;
    }
  }
  if (Array.isArray(output)) return unwrap(output[0], depth + 1);
  const record = asRecord(output);
  if (record === null) return null;
  if (typeof record['plan_id'] === 'string') return record;
  return (
    unwrap(record['structuredContent'] ?? record['output'] ?? record['result'] ?? record['content'], depth + 1) ??
    asTextPart(record, depth)
  );
}

function asTextPart(
  record: Readonly<Record<string, unknown>>,
  depth: number,
): Readonly<Record<string, unknown>> | null {
  return typeof record['text'] === 'string' ? unwrap(record['text'], depth + 1) : null;
}

function text(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

function stepsOf(plan: Readonly<Record<string, unknown>>): { readonly steps: string[]; readonly warnings: string[] } {
  const steps: string[] = [];
  const warnings: string[] = [];
  for (const raw of Array.isArray(plan['steps']) ? (plan['steps'] as unknown[]) : []) {
    const step = asRecord(raw);
    if (step === null) continue;
    if (text(step['summary']) !== '') steps.push(text(step['summary']));
    if (text(step['danger']) !== '') warnings.push(text(step['danger']));
  }
  if (text(plan['message']) !== '') warnings.push(text(plan['message']));
  return { steps, warnings };
}

/** The plan card of a tool result, or `null` when the result is not a plan. */
export function planCardOf(toolName: unknown, output: unknown): PlanCardData | null {
  if (typeof toolName !== 'string' || !(toolName === CALL_TOOL || toolName.startsWith('plan_'))) return null;
  const plan = unwrap(output);
  const id = text(plan?.['plan_id']);
  if (plan === null || !PLAN_ID.test(id)) return null;
  const { steps, warnings } = stepsOf(plan);
  const expires = text(plan['expires_at']);
  return {
    id,
    title: text(plan['summary']) || toolName,
    steps,
    warnings: [...new Set(warnings)],
    expiresAt: Number.isNaN(Date.parse(expires)) ? null : expires,
  };
}

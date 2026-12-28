import type { ToolkitTypeSchemaMap } from '@/entities/toolkit';

/**
 * "Keep ready" (ADR-0073, story 4812): helpers for the agent page.
 *
 * The number of tokens a tool adds is NOT computed here. The server serves it
 * (`properties.selected_tools.definition_tokens` of each toolkit type in the
 * type catalogue, and `internal_tool_tokens` of the runtime capabilities), and
 * the page only adds up what it is given. There is one formula, on the server.
 */

/** What everything kept ready may take of the input the model can read: a fifth. The worker enforces the same share. */
const KEEP_READY_SHARE_PERCENT = 20;

function asNumberMap(value: unknown): Readonly<Record<string, number>> | undefined {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, number>;
}

/**
 * About how many tokens one toolkit adds when it is kept ready: the server's
 * number for each tool the agent uses, added up. With no tool chosen, every
 * tool of the type counts (an agent that picks none gets them all). `undefined`
 * when the catalogue gives no numbers for the type.
 */
export function toolkitKeepReadyTokens(
  schemas: ToolkitTypeSchemaMap | undefined,
  type: string | undefined,
  selectedTools: readonly string[] | undefined,
): number | undefined {
  if (schemas === undefined || type === undefined) return undefined;
  const schema = schemas[type] as
    | { readonly properties?: { readonly selected_tools?: { readonly definition_tokens?: unknown } } }
    | undefined;
  const tokens = asNumberMap(schema?.properties?.selected_tools?.definition_tokens);
  if (tokens === undefined) return undefined;
  const names = selectedTools !== undefined && selectedTools.length > 0 ? selectedTools : Object.keys(tokens);
  let total = 0;
  for (const name of names) total += tokens[name] ?? 0;
  return total;
}

/** The share of the model's input that may be kept ready, in tokens; `undefined` when the model's size is not known. */
export function keepReadyBudget(windowTokens: number | undefined): number | undefined {
  if (windowTokens === undefined || windowTokens <= 0) return undefined;
  return Math.floor((windowTokens * KEEP_READY_SHARE_PERCENT) / 100);
}

/**
 * The entries of `items` (in page order) that do not fit the budget with the
 * ones before them: the first that does not fit and every one after it, the
 * way the worker keeps them. A budget of `undefined` leaves nothing out.
 */
export function keepReadyOverflow(
  items: readonly { readonly key: string; readonly tokens: number | undefined }[],
  budget: number | undefined,
): ReadonlySet<string> {
  const left = new Set<string>();
  if (budget === undefined) return left;
  let used = 0;
  let full = false;
  for (const item of items) {
    const cost = item.tokens ?? 0;
    if (!full && used + cost > budget) full = true;
    if (full) left.add(item.key);
    else used += cost;
  }
  return left;
}

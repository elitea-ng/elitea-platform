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

/** What the page knows of the size of one toolkit kept ready. */
export interface ToolkitKeepReadySize {
  /** The server's numbers for the tools the agent uses, added up. */
  readonly tokens: number;
  /** True when the server has no number for the type or for one of the tools: remote MCP servers and tools found late. The sum is then not the size. */
  readonly unknown: boolean;
}

/**
 * About how many tokens one toolkit adds when it is kept ready: the server's
 * number for each tool the agent uses, added up. With no tool chosen, every
 * tool of the type counts (an agent that picks none gets them all). A type or a
 * tool without a served number makes the size `unknown`; it is never counted as
 * zero and then shown as if it fitted.
 */
export function toolkitKeepReadySize(
  schemas: ToolkitTypeSchemaMap | undefined,
  type: string | undefined,
  selectedTools: readonly string[] | undefined,
): ToolkitKeepReadySize {
  if (schemas === undefined || type === undefined) return { tokens: 0, unknown: true };
  const schema = schemas[type] as
    | { readonly properties?: { readonly selected_tools?: { readonly definition_tokens?: unknown } } }
    | undefined;
  const tokens = asNumberMap(schema?.properties?.selected_tools?.definition_tokens);
  if (tokens === undefined) return { tokens: 0, unknown: true };
  const names = selectedTools !== undefined && selectedTools.length > 0 ? selectedTools : Object.keys(tokens);
  let total = 0;
  let unknown = false;
  for (const name of names) {
    const served = tokens[name];
    if (typeof served === 'number') total += served;
    else unknown = true;
  }
  return { tokens: total, unknown };
}

/** The share of the model's input that may be kept ready, in tokens; `undefined` when the model's size is not known. */
export function keepReadyBudget(windowTokens: number | undefined): number | undefined {
  if (windowTokens === undefined || windowTokens <= 0) return undefined;
  return Math.floor((windowTokens * KEEP_READY_SHARE_PERCENT) / 100);
}

export interface KeepReadyItem {
  readonly key: string;
  /** The size in tokens; `undefined` when the server has no number for it. */
  readonly tokens: number | undefined;
}

export interface KeepReadyOverflow {
  /** The first entry that does not fit and every one after it: the worker leaves them out. */
  readonly overflow: ReadonlySet<string>;
  /** Entries after one of unknown size that are not left out as far as the page can tell: it cannot say that they fit. */
  readonly uncertain: ReadonlySet<string>;
}

/**
 * The entries of `items` (in page order) that do not fit the budget with the
 * ones before them, the way the worker keeps them. An entry of unknown size
 * counts as nothing, but every entry after it is `uncertain`, so the page does
 * not claim that it fits. A budget of `undefined` leaves nothing out.
 */
export function keepReadyOverflow(items: readonly KeepReadyItem[], budget: number | undefined): KeepReadyOverflow {
  const overflow = new Set<string>();
  const uncertain = new Set<string>();
  if (budget === undefined) return { overflow, uncertain };
  let used = 0;
  let full = false;
  let sawUnknown = false;
  for (const item of items) {
    if (!full && used + (item.tokens ?? 0) > budget) full = true;
    if (full) overflow.add(item.key);
    else {
      used += item.tokens ?? 0;
      if (sawUnknown) uncertain.add(item.key);
    }
    if (item.tokens === undefined) sawUnknown = true;
  }
  return { overflow, uncertain };
}

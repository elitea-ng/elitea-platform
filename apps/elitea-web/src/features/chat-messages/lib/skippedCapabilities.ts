/**
 * What a turn was configured with but could not serve.
 *
 * The Rust worker reports it as `skipped_capabilities` in the
 * `response_metadata` of the turn's `agent_start` and final `full_message`
 * node events; elitea-main persists the final list on the message group's
 * `meta`, so a reload shows what the live stream showed. Before it, an
 * unported toolkit, a refused toolkit setting or an unserved built-in tool was
 * one worker log line and the agent quietly did less.
 *
 * The list is display data. It is parsed into a closed shape, deduplicated and
 * bounded here, and anything malformed is dropped rather than rendered.
 */
import type { ChatMessage } from './convertMessagesToChatHistory.types';

/** `tool` is one tool of a built toolkit, named `<toolkit>.<tool>`. */
type SkippedCapabilityKind = 'toolkit' | 'tool' | 'internal_tool' | 'application';

export interface SkippedCapability {
  readonly kind: SkippedCapabilityKind;
  readonly name: string;
  readonly type?: string;
  readonly reasonCode: string;
  readonly reason: string;
}

const MAX_ENTRIES = 32;
const KINDS: readonly string[] = ['toolkit', 'tool', 'internal_tool', 'application'];

function text(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() !== '' && value.length <= 512 ? value : undefined;
}

export interface SkippedCapabilities {
  readonly items: readonly SkippedCapability[];
  /** How many more were left out of `items` (the list is bounded); 0 when none. */
  readonly more: number;
}

const NONE: SkippedCapabilities = { items: [], more: 0 };

/** The wire value is `{items: [...], more?: N}`. */
export function parseSkippedCapabilities(raw: unknown): SkippedCapabilities {
  if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) return NONE;
  const record = raw as Record<string, unknown>;
  const items = parseItems(record['items']);
  const more = record['more'];
  const count = typeof more === 'number' && Number.isSafeInteger(more) && more > 0 && more <= 1_000_000 ? more : 0;
  return items.length === 0 ? NONE : { items, more: count };
}

function parseItems(raw: unknown): readonly SkippedCapability[] {
  if (!Array.isArray(raw)) return [];
  const seen = new Set<string>();
  const out: SkippedCapability[] = [];
  for (const entry of raw as readonly unknown[]) {
    if (out.length >= MAX_ENTRIES) break;
    if (entry === null || typeof entry !== 'object') continue;
    const record = entry as Record<string, unknown>;
    const kind = record['kind'];
    const name = text(record['name']);
    const reason = text(record['reason']);
    if (typeof kind !== 'string' || !KINDS.includes(kind) || !name || !reason) continue;
    const type = text(record['type']);
    const reasonCode = text(record['reason_code']) ?? '';
    const key = `${kind}\u0000${name}\u0000${type ?? ''}\u0000${reasonCode}`;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push({ kind: kind as SkippedCapabilityKind, name, ...(type ? { type } : {}), reasonCode, reason });
  }
  return out;
}

/** The turn's skipped capabilities: the live final frame first, the persisted copy otherwise. */
export function skippedCapabilitiesOf(message: Pick<ChatMessage, 'responseMetadata' | 'skippedCapabilities'>): SkippedCapabilities {
  const live = parseSkippedCapabilities(message.responseMetadata?.['skipped_capabilities']);
  return live.items.length > 0 ? live : parseSkippedCapabilities(message.skippedCapabilities);
}

/** One tool call of the turn, as this filter reads it. */
export interface CalledTool {
  /** The name the call was made with (the provider-facing name). */
  readonly name: string;
  /** The toolkit the worker bound the call to; absent for a call to a tool nobody serves. */
  readonly toolkit?: string | undefined;
}

/** The worker's `sanitize_name` (`toolkits/tool_binding.rs`): runs of other characters become one `_`, ends trimmed, compared case-blind. */
function sanitize(value: string): string {
  return value.replace(/[^A-Za-z0-9_-]+/g, '_').replace(/^[_-]+|[_-]+$/g, '').toLowerCase();
}

/** The worker's `bounded_label` cut (`MAX_NOTICE_LABEL_BYTES`); a name this long may have lost its end. */
const LABEL_BOUND_BYTES = 128;
const LABEL_CUT_SLACK_BYTES = 4;

/**
 * The bare tool a call names. A unique tool keeps its name; a name another
 * toolkit also serves is `<toolkit>__<tool>`, and a too-long one gains
 * `__<8 hex digest>` (`collision_alias` / `shortened_unique_name`).
 */
function bareToolName(call: CalledTool): string {
  let name = sanitize(call.name).replace(/__[0-9a-f]{8}$/, '');
  const qualifier = call.toolkit ? sanitize(call.toolkit) : '';
  if (qualifier && name.startsWith(`${qualifier}__`)) name = name.slice(qualifier.length + 2);
  else if (!qualifier && name.includes('__')) name = name.slice(name.lastIndexOf('__') + 2);
  return name;
}

/**
 * Whether a call is an attempt at the left-out tool `entry` (`<toolkit>.<tool>`,
 * cut to 128 bytes). A call the worker bound to a toolkit must name the same
 * toolkit and tool: another toolkit's tool of the same name is not this one.
 * A call bound to nothing (the model asked for a tool it was not offered,
 * which is how a left-out tool gets called) matches on the tool alone.
 * Compared in the worker's sanitized form, so a dotted tool name, an alias or
 * a digest suffix still matches.
 */
function callMatches(entry: string, call: CalledTool): boolean {
  const tool = bareToolName(call);
  if (tool === '') return false;
  const wanted = sanitize(entry);
  if (!call.toolkit) return wanted === tool || wanted.endsWith(`_${tool}`);
  const candidate = `${sanitize(call.toolkit)}_${tool}`;
  if (candidate === wanted) return true;
  const cut = new TextEncoder().encode(entry).length >= LABEL_BOUND_BYTES - LABEL_CUT_SLACK_BYTES;
  return cut && candidate.startsWith(wanted);
}

/**
 * #3931 (owner decision 2026-12-17): one tool left out of a toolkit that is
 * otherwise served is named only when the turn actually called it. The model
 * is never offered a left-out tool, so a reply that did not try it lost
 * nothing, and the notice read as an error in a reply that worked ("Tool
 * artifact.index_data …" under an answer that needed no index). A whole
 * toolkit, a built-in capability or an attached agent left out is still
 * always named: the agent ran without it.
 */
export function withoutUncalledTools(skipped: SkippedCapabilities, calls: readonly CalledTool[]): SkippedCapabilities {
  if (!skipped.items.some((item) => item.kind === 'tool')) return skipped;
  const items = skipped.items.filter((item) => item.kind !== 'tool' || calls.some((call) => callMatches(item.name, call)));
  return items.length === skipped.items.length ? skipped : { items, more: skipped.more };
}

function textOf(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() !== '' ? value : undefined;
}

function recordOf(value: unknown): Readonly<Record<string, unknown>> | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

/**
 * The turn's tool calls: the live or rebuilt actions, and the persisted trace
 * steps a reloaded reply may carry instead of actions.
 */
export function calledToolsOf(actions: readonly unknown[], persistedTrace: unknown): readonly CalledTool[] {
  const calls: CalledTool[] = [];
  for (const raw of actions) {
    const action = recordOf(raw);
    const name = textOf(action?.['name']);
    if (!action || !name || (action['type'] !== undefined && action['type'] !== 'tool')) continue;
    calls.push({ name, toolkit: textOf(recordOf(action['toolMeta'])?.['toolkit_name']) });
  }
  const steps = recordOf(persistedTrace)?.['steps'];
  for (const raw of Array.isArray(steps) ? (steps as readonly unknown[]) : []) {
    const step = recordOf(raw);
    const name = textOf(step?.['tool_name']);
    if (!step || !name || step['kind'] !== 'tool_call') continue;
    calls.push({ name, toolkit: textOf(recordOf(recordOf(step['attrs'])?.['metadata'])?.['toolkit_name']) });
  }
  return calls;
}

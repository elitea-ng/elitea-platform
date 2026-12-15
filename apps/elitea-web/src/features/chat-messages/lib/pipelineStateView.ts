import { getSubAgentInstanceKey } from './executionHierarchy';

const INTERNAL_KEYS = new Set([
  'messages',
  'chat_history',
  'state_types',
  'parallel_tasks',
  '_pipeline_blocked',
]);

const ENVELOPE_KEYS = new Set([
  'revision',
  'schema',
  'state',
  'writers',
  'state_types',
  'internal_keys',
  'keys',
  'truncated',
]);

export const MAX_STATE_JSON_BYTES = 512 * 1024;
const MAX_STATE_PREVIEW_CHARS = 1024;

export interface PipelineStateMeta {
  readonly keys?: readonly string[] | undefined;
  readonly internalKeys?: readonly string[] | undefined;
  readonly truncated?: boolean | undefined;
  readonly traceStepId?: number | undefined;
  readonly traceMessageGroupId?: number | undefined;
  readonly writers?: Readonly<Record<string, string>> | undefined;
  readonly stateTypes?: Readonly<Record<string, string>> | undefined;
}

export interface PipelineStatePayload {
  readonly state?: Readonly<Record<string, unknown>> | undefined;
  readonly writers?: Readonly<Record<string, string>> | undefined;
  readonly types?: Readonly<Record<string, string>> | undefined;
  readonly meta?: PipelineStateMeta | undefined;
}

export interface PipelineStateEntry {
  readonly key: string;
  readonly typeLabel: string;
  readonly writer?: string | undefined;
  readonly value: unknown;
  readonly internal: boolean;
}

export function defineSafeProp<T extends Record<string, unknown>>(target: T, key: string, value: unknown): void {
  Object.defineProperty(target, key, {
    value,
    enumerable: true,
    writable: true,
    configurable: true,
  });
}

export function ownProp(obj: Readonly<Record<string, unknown>> | undefined, key: string): unknown {
  return obj && Object.hasOwn(obj, key) ? obj[key] : undefined;
}

function safeRecordCopy(source: Readonly<Record<string, unknown>>): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const key of Object.keys(source)) {
    defineSafeProp(out, key, source[key]);
  }
  return out;
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function stringList(value: unknown): readonly string[] | undefined {
  if (!Array.isArray(value)) return undefined;
  return value.filter((item): item is string => typeof item === 'string');
}

function stringMap(value: unknown): Record<string, string> | undefined {
  const row = asRecord(value);
  if (!row) return undefined;
  const out: Record<string, string> = {};
  let count = 0;
  for (const key of Object.keys(row)) {
    const val = row[key];
    if (typeof val === 'string' && val.trim() !== '') {
      defineSafeProp(out, key, val);
      count += 1;
    }
  }
  return count > 0 ? out : undefined;
}

/** Returns true for runtime-internal LangGraph/Elitea pipeline state keys. */
export function isInternalStateKey(key: string, internalSet?: ReadonlySet<string>): boolean {
  return key.startsWith('__') || key.startsWith('hitl_') || INTERNAL_KEYS.has(key) || Boolean(internalSet?.has(key));
}

/** Parses an arbitrary JSON state map (string or record) under a strict byte budget. */
export function parseBoundedJsonRecord(raw: unknown): Readonly<Record<string, unknown>> | undefined {
  if (raw === undefined || raw === null) return undefined;
  if (typeof raw === 'string') {
    if (raw.length > MAX_STATE_JSON_BYTES) return undefined;
    const trimmed = raw.trim();
    if (!trimmed || !trimmed.startsWith('{')) return undefined;
    try {
      const parsed: unknown = JSON.parse(trimmed);
      const rec = asRecord(parsed);
      return rec ? safeRecordCopy(rec) : undefined;
    } catch {
      return undefined;
    }
  }
  const rec = asRecord(raw);
  return rec ? safeRecordCopy(rec) : undefined;
}

/**
 * Reads a `pipeline_state_v1` envelope (`{ revision, keys, internal_keys, truncated }`
 * OR `{ state, writers?, state_types? }`) or a raw state map (`tool_output`).
 * Never treats the metadata envelope itself as user state keys.
 */
export function readPipelineStatePayload(raw: unknown): PipelineStatePayload | undefined {
  const obj = asRecord(raw);
  if (!obj) return undefined;
  const keys = Object.keys(obj);
  const hasMetadataEnvelopeShape =
    keys.length > 0 &&
    keys.every((k) => ENVELOPE_KEYS.has(k)) &&
    (Object.hasOwn(obj, 'state') ||
      Object.hasOwn(obj, 'keys') ||
      Object.hasOwn(obj, 'internal_keys') ||
      (Object.hasOwn(obj, 'revision') && Object.hasOwn(obj, 'truncated')));

  if (hasMetadataEnvelopeShape) {
    const nestedState = asRecord(ownProp(obj, 'state'));
    const writers = stringMap(ownProp(obj, 'writers'));
    const types = stringMap(ownProp(obj, 'state_types'));
    const declaredKeys = stringList(ownProp(obj, 'keys'));
    const internalKeys = stringList(ownProp(obj, 'internal_keys'));
    const truncated = typeof ownProp(obj, 'truncated') === 'boolean' ? (ownProp(obj, 'truncated') as boolean) : undefined;
    const meta: PipelineStateMeta = {
      ...(declaredKeys ? { keys: declaredKeys } : {}),
      ...(internalKeys ? { internalKeys } : {}),
      ...(truncated !== undefined ? { truncated } : {}),
      ...(writers ? { writers } : {}),
      ...(types ? { stateTypes: types } : {}),
    };
    return {
      ...(nestedState ? { state: safeRecordCopy(nestedState) } : {}),
      ...(writers ? { writers } : {}),
      ...(types ? { types } : {}),
      ...(Object.keys(meta).length > 0 ? { meta } : {}),
    };
  }
  return { state: safeRecordCopy(obj) };
}

/** Parses pure JSON pipeline answers (raw JSON or single fenced JSON block, bounded & linear). */
export function parsePureJsonPipelineAnswer(content: string): Record<string, unknown> | unknown[] | undefined {
  if (content.length > MAX_STATE_JSON_BYTES) return undefined;
  const trimmed = content.trim();
  if (!trimmed) return undefined;
  let candidate = trimmed;
  if (candidate.startsWith('```')) {
    if (!candidate.endsWith('```') || candidate.length < 6) return undefined;
    const firstNewline = candidate.indexOf('\n');
    const header = firstNewline === -1 ? candidate.slice(3, -3) : candidate.slice(3, firstNewline);
    const cleanHeader = header.trim().toLowerCase();
    if (cleanHeader !== '' && cleanHeader !== 'json') return undefined;
    candidate = (firstNewline === -1 ? header : candidate.slice(firstNewline + 1, -3)).trim();
  }
  if (!candidate.startsWith('{') && !candidate.startsWith('[')) return undefined;
  try {
    const parsed: unknown = JSON.parse(candidate);
    if (Array.isArray(parsed)) return parsed as unknown[];
    const rec = asRecord(parsed);
    return rec ? safeRecordCopy(rec) : undefined;
  } catch {
    return undefined;
  }
}

export function truncateStatePreview(text: string, maxChars = MAX_STATE_PREVIEW_CHARS): string {
  return text.length > maxChars ? `${text.slice(0, maxChars)}…` : text;
}

function inferValueType(value: unknown): string {
  if (value === null) return 'null';
  if (Array.isArray(value)) {
    if (value.length > 0 && typeof value[0] === 'object' && value[0] !== null && !Array.isArray(value[0])) {
      return 'list[dict]';
    }
    return 'list';
  }
  if (typeof value === 'object') return 'dict';
  if (typeof value === 'boolean') return 'bool';
  if (typeof value === 'number') return Number.isInteger(value) ? 'int' : 'float';
  if (typeof value === 'string') return 'str';
  return typeof value;
}

export function buildStateEntries(
  state: Readonly<Record<string, unknown>>,
  writers?: Readonly<Record<string, string>>,
  showInternal = false,
  types?: Readonly<Record<string, string>>,
  internalKeys?: readonly string[],
): readonly PipelineStateEntry[] {
  const internalSet = internalKeys ? new Set(internalKeys) : undefined;
  const entries: PipelineStateEntry[] = [];
  for (const key of Object.keys(state)) {
    const value = ownProp(state, key);
    const internal = isInternalStateKey(key, internalSet);
    if (!showInternal && internal) continue;
    const typeVal = ownProp(types, key);
    const writerVal = ownProp(writers, key);
    entries.push({
      key,
      typeLabel: typeof typeVal === 'string' ? typeVal : inferValueType(value),
      writer: typeof writerVal === 'string' ? writerVal : undefined,
      value,
      internal,
    });
  }
  return entries;
}

export function visibleStateKeyCount(
  state: Readonly<Record<string, unknown>> | undefined,
  meta?: PipelineStateMeta,
): number {
  const internalSet = meta?.internalKeys ? new Set(meta.internalKeys) : undefined;
  const stateKeys = state ? Object.keys(state) : [];
  if (stateKeys.length > 0) {
    let count = 0;
    for (const key of stateKeys) {
      if (!isInternalStateKey(key, internalSet)) count += 1;
    }
    return count;
  }
  if (meta?.keys) {
    let count = 0;
    for (const key of meta.keys) {
      if (!isInternalStateKey(key, internalSet)) count += 1;
    }
    return count;
  }
  return 0;
}

interface PersistedMetaShape {
  readonly is_pipeline?: unknown;
  readonly pipeline_state_v1?: unknown;
}

interface PersistedToolActionShape {
  readonly parent_agent_name?: unknown;
  readonly parent_agent_call_id?: unknown;
  readonly parent_agent_path?: unknown;
  readonly traceStepId?: number | undefined;
  readonly traceMessageGroupId?: number | undefined;
  readonly toolOutputs?: unknown;
  readonly toolMeta?: Readonly<Record<string, unknown>> | undefined;
}

function isRootAction(action: PersistedToolActionShape): boolean {
  return !action.parent_agent_call_id && (!Array.isArray(action.parent_agent_path) || action.parent_agent_path.length === 0);
}

export interface ChildPipelineStateEntry {
  readonly state: Readonly<Record<string, unknown>>;
  readonly writers: Readonly<Record<string, string>>;
  readonly meta?: PipelineStateMeta | undefined;
}

/** Extracts persisted pipeline flag + final state + lazy trace handle from meta / root & child actions. */
export function persistedPipelineFields(
  meta: PersistedMetaShape | undefined,
  toolActions: readonly PersistedToolActionShape[] | undefined,
): {
  readonly isPipeline?: boolean;
  readonly pipelineState?: Readonly<Record<string, unknown>>;
  readonly pipelineStateWriters?: Readonly<Record<string, string>>;
  readonly pipelineStateMeta?: PipelineStateMeta;
  readonly childPipelineStates?: Readonly<Record<string, ChildPipelineStateEntry>>;
} {
  let rootStateAction: PersistedToolActionShape | undefined;
  let inferredPipeline = false;
  let childStates: Record<string, ChildPipelineStateEntry> | undefined;

  for (const action of toolActions ?? []) {
    const tm = action.toolMeta;
    if (!tm) continue;
    const isStateAction = tm['node_type'] === 'pipeline_state' || tm['pipeline_state_v1'] !== undefined;
    if (!isRootAction(action)) {
      if (!isStateAction) continue;
      const scopeKey = getSubAgentInstanceKey({
        ...(action.parent_agent_name !== undefined ? { parent_agent_name: action.parent_agent_name } : {}),
        ...(action.parent_agent_call_id !== undefined ? { parent_agent_call_id: action.parent_agent_call_id } : {}),
        ...(action.parent_agent_path !== undefined ? { parent_agent_path: action.parent_agent_path } : {}),
        toolMeta: tm,
      });
      if (!scopeKey) continue;
      const childParsed = readPipelineStatePayload(tm['pipeline_state_v1']);
      const childOutputState = parseBoundedJsonRecord(action.toolOutputs);
      const childState = childOutputState ?? childParsed?.state;
      const childMeta: PipelineStateMeta | undefined =
        childParsed?.meta || action.traceStepId !== undefined
          ? {
              ...childParsed?.meta,
              ...(action.traceStepId !== undefined ? { traceStepId: action.traceStepId } : {}),
              ...(action.traceMessageGroupId !== undefined ? { traceMessageGroupId: action.traceMessageGroupId } : {}),
            }
          : undefined;
      if (!childState && !childParsed?.writers && !childMeta) continue;
      childStates ??= {};
      defineSafeProp(childStates, scopeKey, {
        state: childState ?? {},
        writers: childParsed?.writers ?? {},
        ...(childMeta ? { meta: childMeta } : {}),
      });
      continue;
    }
    if (
      tm['pipeline_node_v1'] !== undefined ||
      tm['pipeline_state_v1'] !== undefined ||
      tm['fanout_summary_v1'] !== undefined ||
      tm['code_lifecycle_v1'] !== undefined ||
      tm['node_type'] === 'pipeline_state' ||
      tm['is_pipeline'] === true
    ) {
      inferredPipeline = true;
    }
    if (isStateAction) {
      rootStateAction = action;
    }
  }

  const parsed = readPipelineStatePayload(meta?.pipeline_state_v1 ?? rootStateAction?.toolMeta?.['pipeline_state_v1']);
  const toolOutputState = parseBoundedJsonRecord(rootStateAction?.toolOutputs);
  const resolvedState = toolOutputState ?? parsed?.state;
  const resolvedMeta: PipelineStateMeta | undefined =
    parsed?.meta || rootStateAction?.traceStepId !== undefined
      ? {
          ...parsed?.meta,
          ...(rootStateAction?.traceStepId !== undefined ? { traceStepId: rootStateAction.traceStepId } : {}),
          ...(rootStateAction?.traceMessageGroupId !== undefined ? { traceMessageGroupId: rootStateAction.traceMessageGroupId } : {}),
        }
      : undefined;

  const isPipeline = meta?.is_pipeline === true || inferredPipeline ? true : undefined;
  return {
    ...(isPipeline !== undefined ? { isPipeline } : {}),
    ...(resolvedState ? { pipelineState: resolvedState } : {}),
    ...(parsed?.writers ? { pipelineStateWriters: parsed.writers } : {}),
    ...(resolvedMeta ? { pipelineStateMeta: resolvedMeta } : {}),
    ...(childStates ? { childPipelineStates: childStates } : {}),
  };
}

/** True when an answer carries any live/persisted pipeline state map or key summary. */
export function hasPipelineStateContent(
  state: Readonly<Record<string, unknown>> | undefined,
  meta: PipelineStateMeta | undefined,
): boolean {
  return Boolean(
    (state && Object.keys(state).length > 0) ||
    (meta?.keys && meta.keys.length > 0) ||
    (meta?.internalKeys && meta.internalKeys.length > 0) ||
    meta?.traceStepId !== undefined,
  );
}

/** Builds AnswerContent's optional pipeline metadata bag from a ChatMessage. */
export function pipelineAnswerMeta(answer: {
  readonly isPipeline?: boolean | undefined;
  readonly pipelineState?: Readonly<Record<string, unknown>> | undefined;
  readonly pipelineStateWriters?: Readonly<Record<string, string>> | undefined;
  readonly pipelineStateMeta?: PipelineStateMeta | undefined;
}) {
  return answer.isPipeline || answer.pipelineState || answer.pipelineStateMeta
    ? {
        isPipeline: answer.isPipeline,
        state: answer.pipelineState,
        writers: answer.pipelineStateWriters,
        meta: answer.pipelineStateMeta,
      }
    : undefined;
}

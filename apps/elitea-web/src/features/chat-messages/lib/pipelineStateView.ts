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
]);

export interface PipelineStatePayload {
  readonly state: Readonly<Record<string, unknown>>;
  readonly writers?: Readonly<Record<string, string>> | undefined;
  readonly types?: Readonly<Record<string, string>> | undefined;
}

export interface PipelineStateEntry {
  readonly key: string;
  readonly typeLabel: string;
  readonly writer?: string | undefined;
  readonly value: unknown;
  readonly internal: boolean;
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function stringMap(value: unknown): Record<string, string> | undefined {
  const row = asRecord(value);
  if (!row) return undefined;
  const out: Record<string, string> = {};
  let count = 0;
  for (const [k, v] of Object.entries(row)) {
    if (typeof v === 'string' && v.trim() !== '') {
      out[k] = v;
      count += 1;
    }
  }
  return count > 0 ? out : undefined;
}

/** Returns true for runtime-internal LangGraph/Elitea pipeline state keys. */
export function isInternalStateKey(key: string): boolean {
  return key.startsWith('__') || key.startsWith('hitl_') || INTERNAL_KEYS.has(key);
}

/** Reads either a raw state map or a `pipeline_state_v1` envelope (`{ state, writers?, state_types? }`). */
export function readPipelineStatePayload(raw: unknown): PipelineStatePayload | undefined {
  const obj = asRecord(raw);
  if (!obj) return undefined;
  const nestedState = asRecord(obj['state']);
  const keys = Object.keys(obj);
  if (nestedState && keys.every((k) => ENVELOPE_KEYS.has(k))) {
    const writers = stringMap(obj['writers']);
    const types = stringMap(obj['state_types']);
    return {
      state: nestedState,
      ...(writers ? { writers } : {}),
      ...(types ? { types } : {}),
    };
  }
  return { state: obj };
}

/** Parses pure JSON pipeline answers (raw JSON or single fenced JSON block, zero prose). */
export function parsePureJsonPipelineAnswer(content: string): Record<string, unknown> | unknown[] | undefined {
  const trimmed = content.trim();
  if (!trimmed) return undefined;
  let candidate = trimmed;
  if (candidate.startsWith('```')) {
    const match = /^```(?:json)?\s*\n?([\s\S]*?)\n?```$/i.exec(candidate);
    if (!match?.[1]) return undefined;
    candidate = match[1].trim();
  }
  if (!candidate.startsWith('{') && !candidate.startsWith('[')) return undefined;
  try {
    const parsed: unknown = JSON.parse(candidate);
    if (typeof parsed === 'object' && parsed !== null) {
      return parsed as Record<string, unknown> | unknown[];
    }
  } catch {
    return undefined;
  }
  return undefined;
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
): readonly PipelineStateEntry[] {
  const entries: PipelineStateEntry[] = [];
  for (const [key, value] of Object.entries(state)) {
    const internal = isInternalStateKey(key);
    if (!showInternal && internal) continue;
    entries.push({
      key,
      typeLabel: types?.[key] ?? inferValueType(value),
      writer: writers?.[key],
      value,
      internal,
    });
  }
  return entries;
}

export function visibleStateKeyCount(state: Readonly<Record<string, unknown>> | undefined): number {
  if (!state) return 0;
  let count = 0;
  for (const key of Object.keys(state)) {
    if (!isInternalStateKey(key)) count += 1;
  }
  return count;
}

interface PersistedMetaShape {
  readonly is_pipeline?: unknown;
  readonly pipeline_state_v1?: unknown;
}

interface PersistedToolActionShape {
  readonly parent_agent_call_id?: unknown;
  readonly parent_agent_path?: unknown;
  readonly toolMeta?: Readonly<Record<string, unknown>> | undefined;
}

/** Extracts persisted pipeline flag + final state + writers from message meta / root action metadata. */
export function persistedPipelineFields(
  meta: PersistedMetaShape | undefined,
  toolActions: readonly PersistedToolActionShape[] | undefined,
): {
  readonly isPipeline?: boolean;
  readonly pipelineState?: Readonly<Record<string, unknown>>;
  readonly pipelineStateWriters?: Readonly<Record<string, string>>;
} {
  const rootActionState = toolActions?.reduce<unknown>((acc, action) => {
    const isRoot = !action.parent_agent_call_id && (!Array.isArray(action.parent_agent_path) || action.parent_agent_path.length === 0);
    return isRoot && action.toolMeta?.['pipeline_state_v1'] !== undefined ? action.toolMeta['pipeline_state_v1'] : acc;
  }, undefined);
  const parsed = readPipelineStatePayload(meta?.pipeline_state_v1 ?? rootActionState);
  const isPipeline = meta?.is_pipeline === true ? true : undefined;
  return {
    ...(isPipeline !== undefined ? { isPipeline } : {}),
    ...(parsed ? { pipelineState: parsed.state, ...(parsed.writers ? { pipelineStateWriters: parsed.writers } : {}) } : {}),
  };
}

/** Builds AnswerContent's optional pipeline metadata bag from a ChatMessage. */
export function pipelineAnswerMeta(answer: {
  readonly isPipeline?: boolean | undefined;
  readonly pipelineState?: Readonly<Record<string, unknown>> | undefined;
  readonly pipelineStateWriters?: Readonly<Record<string, string>> | undefined;
}) {
  return answer.isPipeline || answer.pipelineState
    ? { isPipeline: answer.isPipeline, state: answer.pipelineState, writers: answer.pipelineStateWriters }
    : undefined;
}

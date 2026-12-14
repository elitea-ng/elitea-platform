/**
 * The ELITEA keys of a pasted SKILL.md header (#3698 review): `tags`,
 * `metadata.elitea-*` and the legacy `elitea_run_settings` block, read into
 * tags and run settings the way the server reads them on import
 * (services/elitea-main/internal/api/v2/skills/frontmatter.go,
 * decodeHeaderTagsAndRunSettings). Without this a header exported by this app
 * and pasted back would lose its tags and model settings: the server strips
 * those keys from frontmatter_json. The server validates what is sent.
 */
import type { SkillRunSettings } from '../model/types';

type Header = Readonly<Record<string, unknown>>;

const RUN_SETTINGS_METADATA_KEYS: Readonly<Record<string, string>> = {
  model_name: 'elitea-model',
  temperature: 'elitea-temperature',
  max_tokens: 'elitea-max-tokens',
  reasoning_effort: 'elitea-reasoning-effort',
  ignore_project_context: 'elitea-ignore-project-context',
  selection: 'elitea-model-selection',
};
const LLM_FIELDS = ['model_name', 'temperature', 'max_tokens', 'reasoning_effort', 'selection'] as const;
/** The server's "auto" max_tokens, set when a metadata block names none. */
const AUTO_MAX_TOKENS = -1;

function asRecord(raw: unknown): Readonly<Record<string, unknown>> | undefined {
  return raw !== null && typeof raw === 'object' && !Array.isArray(raw)
    ? (raw as Record<string, unknown>)
    : undefined;
}

function jsonValue(raw: unknown): unknown {
  if (typeof raw !== 'string') return raw;
  try {
    return JSON.parse(raw) as unknown;
  } catch {
    return raw;
  }
}

function stringList(raw: unknown): readonly string[] {
  if (!Array.isArray(raw)) return [];
  return raw.filter((tag): tag is string => typeof tag === 'string' && tag.trim() !== '');
}

/** Header tags: top-level `tags` wins over `metadata.elitea-tags`, as on import. */
export function headerTags(header: Header): readonly string[] {
  if (Array.isArray(header['tags'])) return stringList(header['tags']);
  return stringList(jsonValue(asRecord(header['metadata'])?.['elitea-tags']));
}

function metadataValue(field: string, raw: unknown): unknown {
  if (typeof raw !== 'string') return raw;
  const text = raw.trim();
  if (field === 'selection') return jsonValue(raw);
  if (field === 'temperature' && text !== '' && !Number.isNaN(Number(text))) return Number(text);
  if (field === 'max_tokens' && /^-?\d+$/.test(text)) return Number(text);
  if (field === 'ignore_project_context' && /^(true|false)$/i.test(text)) return text.toLowerCase() === 'true';
  return raw;
}

function metadataBlock(header: Header): Record<string, unknown> | undefined {
  const meta = asRecord(header['metadata']);
  if (!meta) return undefined;
  const block: Record<string, unknown> = {};
  for (const [field, key] of Object.entries(RUN_SETTINGS_METADATA_KEYS)) {
    const raw = meta[key];
    if (raw !== undefined && raw !== null) block[field] = metadataValue(field, raw);
  }
  if (Object.keys(block).length === 0) return undefined;
  if (!('max_tokens' in block)) block['max_tokens'] = AUTO_MAX_TOKENS;
  return block;
}

/** Header run settings in the stored shape, or undefined when it names none. */
export function headerRunSettings(header: Header): SkillRunSettings | undefined {
  const block = asRecord(header['elitea_run_settings']) ?? metadataBlock(header);
  if (!block) return undefined;
  const llm: Record<string, unknown> = {};
  for (const field of LLM_FIELDS) {
    if (block[field] !== undefined && block[field] !== null) llm[field] = block[field];
  }
  return {
    ignore_project_context: block['ignore_project_context'] === true,
    ...(Object.keys(llm).length > 0 ? { llm_settings: llm } : {}),
  };
}

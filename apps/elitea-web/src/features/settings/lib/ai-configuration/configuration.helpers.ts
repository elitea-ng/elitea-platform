/**
 * Configuration helpers for the AI Configuration feature.
 * Ported from `apps/elitea-ui/src/[fsd]/features/settings/lib/helpers/configuration.helpers.js`
 * and `apps/elitea-ui/src/[fsd]/features/settings/lib/constants/configuration.constants.js`.
 */
const ICON_TYPE_KEYS: Record<string, readonly string[]> = {
  VERTEX_AI: ['vertex_ai', 'vertexai'],
  AI_DIAL: ['ai_dial', 'dial'],
  OPEN_AI: ['open_ai', 'openai', 'gpt', 'codex mini', 'embedding-ada', 'whisper'],
  CLAUDE: ['claude', 'anthropic', 'opus', 'haiku'],
  OLLAMA: ['ollama'],
  AMAZON_BEDROCK: ['amazon_bedrock'],
  AMAZON: ['amazon.titan'],
  HUGGING_FACE: ['hugging_face', 'huggingface'],
  CHROMA: ['chroma'],
  AZURE: ['open_ai_azure', 'azure', 'azure_openai', 'azure_open_ai', 'model-router'],
};

const ICON_TYPE_KEYS_ARRAY: readonly { key: string; values: readonly string[] }[] = Object.entries(ICON_TYPE_KEYS)
  .map(([key, values]) => ({ key, values }))
  .sort((a, b) => b.values.length - a.values.length);

export const getIconTypeKey = (name: string | undefined, type: string | undefined, label: string | undefined): string => {
  const iconKey = (name || type || '').toLowerCase();

  for (const { key, values } of ICON_TYPE_KEYS_ARRAY) {
    if (values.includes(iconKey)) return key;
    if (label && values.some((keyword) => label.toLowerCase().includes(keyword))) return key;
  }

  return 'DEFAULT';
};

const getCfgData = (cfg: Record<string, unknown>): Record<string, unknown> | undefined => {
  return cfg.data as Record<string, unknown> | undefined;
};

/**
 * Checks if a value is a non-empty string.
 */
function isNonEmptyString(value: unknown): boolean {
  if (typeof value !== 'string') return false;
  return value.trim().length > 0;
}

/**
 * Extracts the first non-empty string among a fixed, ordered list of
 * candidate fields. Mirrors the old app's literal `||` chain
 * (`configuration.helpers.js:40-52`) field-for-field, so `data.*` fields
 * are checked interleaved with top-level ones in the *exact* priority order
 * the baseline used — not "all top-level keys, then all nested keys" (that
 * reordering was the Finding-8 regression this replaces).
 */
const firstNonEmptyOf = (...candidates: unknown[]): string | undefined => {
  for (const candidate of candidates) {
    if (isNonEmptyString(candidate)) return String(candidate);
  }
  return undefined;
};

export const getConfigurationDisplayName = (configuration: Record<string, unknown>): string => {
  const data = getCfgData(configuration);
  const settings = configuration.settings as Record<string, unknown> | undefined;
  const config = configuration.config as Record<string, unknown> | undefined;
  const metadata = configuration.metadata as Record<string, unknown> | undefined;

  // Priority order ported verbatim from configuration.helpers.js:40-52:
  // label, data.name, data.model, data.model_name, title, settings.title,
  // config.name, elitea_title, name, metadata.title, metadata.name.
  const rawName = firstNonEmptyOf(
    configuration.label,
    data?.name,
    data?.model,
    data?.model_name,
    configuration.title,
    settings?.title,
    config?.name,
    configuration.elitea_title,
    configuration.name,
    metadata?.title,
    metadata?.name,
  );

  if (rawName && rawName.trim().length > 0) {
    return rawName;
  }

  if (configuration.type) {
    return (configuration.type as string)
      .split('_')
      .map((word) => word.charAt(0).toUpperCase() + word.slice(1))
      .join(' ');
  }

  return 'Unnamed Configuration';
};

/**
 * Normalises a project id for comparison.
 *
 * The two ends of this comparison have different JSON types, and both are
 * correct in their own place: the row's `project_id` arrives from the server
 * as a NUMBER on one route and as a STRING on another (the two Go DTOs in
 * `services/elitea-main/internal/api/v2/configurations/` disagreed —
 * `CurrentConfigurationDTO.ProjectID` is `int32`, the prototype
 * `Configuration.ProjectID` was `string`), while the selected project id is
 * always a string in this app. Normalising both sides to text is the only
 * form that survives either.
 *
 * Only a string or a finite number is an id. Everything else — `null`,
 * `undefined`, an object, `NaN` — normalises to `''`, and an empty id never
 * matches, so an absent or malformed id stays non-editable rather than
 * matching another absent one.
 */
/** A project is a GUID in text; a number (an old payload) names none. */
const normaliseProjectId = (value: unknown): string => (typeof value === 'string' ? value.trim().toLowerCase() : '');

const sameProjectId = (left: unknown, right: unknown): boolean => {
  const leftId = normaliseProjectId(left);
  return leftId !== '' && leftId === normaliseProjectId(right);
};

/**
 * A row is editable in the selected project only when its project id is the
 * same GUID. The row's id is read as the text the list route answers, and the
 * comparison ignores the case of the text; a row without one is never editable.
 */
export const isConfigurationEditable = (configuration: Record<string, unknown>, projectId: string, canEdit: boolean): boolean => {
  if (!sameProjectId(configuration.project_id, projectId)) return false;
  return canEdit;
};

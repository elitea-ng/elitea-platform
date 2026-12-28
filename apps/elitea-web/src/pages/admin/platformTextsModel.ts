/**
 * Console › Platform texts: what the two kinds of rows mean, as pure functions.
 *
 * AI instructions are `service_prompt` rows (section `service_prompts`) of the
 * public project; display settings are the `environment_settings` row. The
 * page reads and writes them through the generic configuration routes, and
 * the server lets only `platform.texts.manage` write them.
 */
import type { AvailableConfigurationType, ConfigurationItem, ConfigurationsListResponse } from '@/shared/api/configurationsApi';
import { t } from '@/shared/i18n';

export const SERVICE_PROMPT_SECTION = 'service_prompts';
export const SERVICE_PROMPT_TYPE = 'service_prompt';
export const ENVIRONMENT_SECTION = 'environment_settings';

/** The keys the server's type schema allows, in the order a person reads them. */
export interface InstructionRow {
  readonly key: string;
  /** The row's id, when someone has saved a text for this key. */
  readonly rowId: string | undefined;
  readonly label: string;
  readonly text: string;
  readonly builtIn: string;
  /** True when a saved text exists and differs from the built-in one. */
  readonly changed: boolean;
  readonly usedIn: string;
}

/** Every row the list carries, the project's own and the shared bucket. */
export function listedRows(data: ConfigurationsListResponse | undefined): readonly ConfigurationItem[] {
  const shared = (data as { readonly shared?: { readonly items?: readonly ConfigurationItem[] } } | undefined)?.shared?.items ?? [];
  return [...(data?.items ?? []), ...shared];
}

function dataProperties(types: readonly AvailableConfigurationType[] | undefined, type: string): Record<string, unknown> {
  const schema = types?.find((entry) => entry.type === type)?.config_schema;
  const data = (schema?.properties as Record<string, unknown> | undefined)?.data as Record<string, unknown> | undefined;
  return (data?.properties as Record<string, unknown> | undefined) ?? {};
}

/** The prompt keys the server allows. */
export function allowedPromptKeys(types: readonly AvailableConfigurationType[] | undefined): string[] {
  const keys = (dataProperties(types, SERVICE_PROMPT_TYPE).key as { enum?: unknown[] } | undefined)?.enum;
  return Array.isArray(keys) ? Array.from(new Set(keys.map((key) => String(key).trim().toLowerCase()).filter(Boolean))) : [];
}

/** The built-in text of every key, as the type schema declares it. */
export function builtInPrompts(types: readonly AvailableConfigurationType[] | undefined): Record<string, string> {
  const raw = (dataProperties(types, SERVICE_PROMPT_TYPE).prompt as { default_by_key?: unknown } | undefined)?.default_by_key;
  if (raw === null || typeof raw !== 'object') return {};
  const out: Record<string, string> = {};
  for (const [key, value] of Object.entries(raw)) if (typeof value === 'string') out[key.toLowerCase()] = value;
  return out;
}

/** Where each instruction is used, in plain words. A key with no entry says it is not used by a screen yet. */
export function usedInText(key: string): string {
  switch (key) {
    case 'llm_system_assistant':
      return t('pages.admin.platformTexts.used.llm_system_assistant', 'Pipelines: the AI helper for the system message of an LLM node');
    case 'llm_task_assistant':
      return t('pages.admin.platformTexts.used.llm_task_assistant', 'Pipelines: the AI helper for the task message of an LLM node');
    case 'code_assistant':
      return t('pages.admin.platformTexts.used.code_assistant', 'Pipelines: the AI helper for a Code node');
    case 'router_assistant':
      return t('pages.admin.platformTexts.used.router_assistant', 'Pipelines: the AI helper for the condition of a Router node');
    case 'state_modifier_assistant':
      return t('pages.admin.platformTexts.used.state_modifier_assistant', 'Pipelines: the AI helper for a State modifier node');
    case 'decision_assistant':
      return t('pages.admin.platformTexts.used.decision_assistant', 'Pipelines: the AI helper for the description of a Decision node');
    case 'printer_assistant':
      return t('pages.admin.platformTexts.used.printer_assistant', 'Pipelines: the AI helper for the final message of a Printer node');
    case 'edit_application_draft':
      return t('pages.admin.platformTexts.used.edit_application_draft', 'Agents and skills: Edit with AI');
    case 'mermaid_quick_fix':
      return t('pages.admin.platformTexts.used.mermaid_quick_fix', 'Chat: Fix with AI on a diagram that does not draw');
    default:
      return t('pages.admin.platformTexts.used.other', 'Not read by a screen of this version; kept for the API');
  }
}

/** The human name of a key: `edit_application_draft` reads "Edit application draft", `llm_task_assistant` "LLM task assistant". */
export function instructionLabel(key: string): string {
  const words = key
    .split(/[_-]+/)
    .filter(Boolean)
    .map((word) => (word === 'llm' ? 'LLM' : word))
    .join(' ');
  return words === '' ? key : words.charAt(0).toUpperCase() + words.slice(1);
}

/** The instruction rows, one per allowed key: the saved text when there is one, else the built-in one. */
export function buildInstructionRows(
  data: ConfigurationsListResponse | undefined,
  types: readonly AvailableConfigurationType[] | undefined,
): InstructionRow[] {
  const built = builtInPrompts(types);
  const saved = new Map<string, ConfigurationItem>();
  for (const row of listedRows(data)) {
    if (row.section !== SERVICE_PROMPT_SECTION) continue;
    const rawKey = row.data.key;
    const key = (typeof rawKey === 'string' ? rawKey : row.elitea_title).toLowerCase();
    if (key !== '' && !saved.has(key)) saved.set(key, row);
  }
  const keys = allowedPromptKeys(types);
  for (const key of saved.keys()) if (!keys.includes(key)) keys.push(key);
  return keys
    .map((key) => {
      const row = saved.get(key);
      const builtIn = built[key] ?? '';
      const text = typeof row?.data.prompt === 'string' && row.data.prompt.trim() !== '' ? row.data.prompt : builtIn;
      return {
        key,
        rowId: row === undefined ? undefined : String(row.id),
        label: instructionLabel(key),
        text,
        builtIn,
        changed: row !== undefined && text !== builtIn,
        usedIn: usedInText(key),
      };
    })
    .sort((a, b) => a.key.localeCompare(b.key));
}

/** The single-brace placeholders of a text (`{toolkits}`); `{{x}}` is an escaped brace, not a placeholder. */
export function placeholdersOf(text: string): string[] {
  return Array.from(new Set(Array.from(text.matchAll(/(?<!\{)\{([A-Za-z_][A-Za-z0-9_]*)\}(?!\})/g), (match) => match[1] ?? ''))).filter(Boolean);
}

/** The placeholders the built-in text has and the new text lost. */
export function missingPlaceholders(builtIn: string, text: string): string[] {
  const kept = new Set(placeholdersOf(text));
  return placeholdersOf(builtIn).filter((name) => !kept.has(name));
}

/**
 * The six common settings as form fields (issue 3994 L8): repository, branch,
 * chat model, embedding model, planner and skip tests.
 *
 * THE DOCUMENT IS THE TRUTH. The form reads its values out of the settings
 * object and writes each change back into it; the "Advanced JSON" editor shows
 * the same object. There is no second copy of the settings for the two views
 * to drift apart in.
 *
 * ALIASES ARE KEPT. A toolkit saved by an older screen may hold its repository
 * under `github_repository` or its branch under `active_branch`
 * (`entities/wiki`'s readers accept every such name, in a fixed precedence).
 * A field reads the FIRST of its names that holds a value — the one the
 * readers would use — and writes back under that same name, so an edit
 * changes the setting that is in effect rather than adding a second one that
 * loses to it. A field no name holds yet is written under its plain name.
 * Clearing a field removes the key that held it.
 */
import type { ToolkitSettings } from '@/entities/wiki';

export type SettingsField = 'repository' | 'branch' | 'llmModel' | 'embeddingModel' | 'planner' | 'skipTests';

/**
 * Each field's keys, in the precedence `entities/wiki` (and the generation)
 * read them, and the plain name a field no key holds yet is written under.
 */
const FIELDS: Readonly<Record<SettingsField, { readonly keys: readonly string[]; readonly plain: string }>> = {
  repository: { keys: ['toolkit_configuration_github_repository', 'github_repository', 'repository', 'repo'], plain: 'repository' },
  branch: {
    keys: [
      'active_branch',
      'toolkit_configuration_active_branch',
      'base_branch',
      'toolkit_configuration_base_branch',
      'github_base_branch',
      'toolkit_configuration_github_base_branch',
      'branch',
      'toolkit_configuration_branch',
    ],
    plain: 'branch',
  },
  llmModel: { keys: ['llm_model', 'toolkit_configuration_llm_model'], plain: 'llm_model' },
  embeddingModel: { keys: ['embedding_model', 'toolkit_configuration_embedding_model'], plain: 'embedding_model' },
  planner: { keys: ['planner_mode', 'planner_type'], plain: 'planner_type' },
  skipTests: { keys: ['exclude_tests'], plain: 'exclude_tests' },
};

/** The planner a generation runs; '' leaves the engine's own default. */
export type PlannerSetting = '' | 'cluster' | 'deepagents';

export interface CommonSettings {
  readonly repository: string;
  readonly branch: string;
  readonly llmModel: string;
  /** '' when the setting is absent; null when it is not text (an object only the JSON can edit). */
  readonly embeddingModel: string | null;
  readonly planner: PlannerSetting;
  /** null when the setting is absent: the generation's own default applies. */
  readonly skipTests: boolean | null;
}

function holds(value: unknown): boolean {
  return value !== undefined && value !== null && value !== '';
}

/** The key a field is in effect under, or null when none of its names holds a value. */
function keyInEffect(settings: ToolkitSettings, field: SettingsField): string | null {
  return FIELDS[field].keys.find((key) => holds(settings[key])) ?? null;
}

function valueOf(settings: ToolkitSettings, field: SettingsField): unknown {
  const key = keyInEffect(settings, field);
  return key === null ? undefined : settings[key];
}

function text(value: unknown): string {
  return typeof value === 'string' ? value : typeof value === 'number' ? String(value) : '';
}

function plannerOf(value: unknown): PlannerSetting {
  return value === 'cluster' || value === 'deepagents' ? value : '';
}

/**
 * The key each field is in effect under in `settings`, null where none is.
 * The form reads this off the document it OPENED with, so a field emptied
 * and typed again goes back under the name it had (`writeCommonSetting`'s
 * `preferred`), not under the plain one.
 */
export function fieldKeys(settings: ToolkitSettings): Readonly<Record<SettingsField, string | null>> {
  return {
    repository: keyInEffect(settings, 'repository'),
    branch: keyInEffect(settings, 'branch'),
    llmModel: keyInEffect(settings, 'llmModel'),
    embeddingModel: keyInEffect(settings, 'embeddingModel'),
    planner: keyInEffect(settings, 'planner'),
    skipTests: keyInEffect(settings, 'skipTests'),
  };
}

export function readCommonSettings(settings: ToolkitSettings): CommonSettings {
  const embedding = valueOf(settings, 'embeddingModel');
  const skip = valueOf(settings, 'skipTests');
  return {
    repository: text(valueOf(settings, 'repository')),
    branch: text(valueOf(settings, 'branch')),
    llmModel: text(valueOf(settings, 'llmModel')),
    embeddingModel: embedding === undefined || typeof embedding === 'string' ? text(embedding) : null,
    planner: plannerOf(valueOf(settings, 'planner')),
    skipTests: typeof skip === 'boolean' ? skip : null,
  };
}

/**
 * The settings with one field changed. A text value is stored as typed (the
 * operator may still be typing); an empty value, or null, removes the key the
 * field was in effect under. `preferred` is the key to write under when no
 * key holds the field now (see `fieldKeys`).
 */
export function writeCommonSetting(
  settings: ToolkitSettings,
  field: SettingsField,
  value: string | boolean | null,
  preferred: string | null = null,
): ToolkitSettings {
  const next: Record<string, unknown> = { ...settings };
  // The name in effect now; else the one the field had when the form opened
  // (it was emptied since); else the plain name.
  const key = keyInEffect(settings, field) ?? preferred ?? FIELDS[field].plain;
  if (value === null || value === '') delete next[key];
  else next[key] = value;
  return next;
}

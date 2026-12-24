/**
 * The toolkits an import file holds, as the check asks about them, and the
 * choice the person makes for each one that already exists (#4509). The
 * request carries type, name, the identifying settings that are not secrets,
 * and the tool names; never a value that could be a secret.
 */
import type { ToolkitImportCheckItem, ToolkitImportMatch } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import type { EntityExportDocument } from '../api/lifecycleApi';

type Rec = Record<string, unknown>;

/** A setting key that names a credential; its value is never sent to the check. */
const SECRET_KEY = /secret|token|password|passwd|credential|api[_-]?key|private|auth|bearer|cookie|session/i;
/** The longest identifying setting value sent: a repository or a URL, not a document. */
const MAX_SETTING_LENGTH = 256;
/** The most toolkits one check asks about (the contract's limit). */
const MAX_CHECKED_TOOLKITS = 100;

function records(value: unknown): Rec[] {
  return Array.isArray(value) ? value.filter((item): item is Rec => typeof item === 'object' && item !== null && !Array.isArray(item)) : [];
}

function strings(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((item): item is string => typeof item === 'string') : [];
}

/** The key one toolkit entry goes by in the preview: its import uuid, else its position. */
function toolkitKey(entry: Rec, index: number): string {
  const uuid = entry['import_uuid'];
  return typeof uuid === 'string' && uuid !== '' ? uuid : `#${String(index + 1)}`;
}

/** The settings that identify a toolkit and are not secrets: scalars under a key and with a value that does not look like a credential. */
function identifyingSettings(settings: unknown): Record<string, string | number | boolean> {
  const kept: Record<string, string | number | boolean> = {};
  for (const [key, value] of Object.entries((typeof settings === 'object' && settings !== null ? settings : {}) as Rec)) {
    if (SECRET_KEY.test(key)) continue;
    if (typeof value === 'string' && (value.includes('{{') || value.length > MAX_SETTING_LENGTH)) continue;
    if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean') kept[key] = value;
  }
  return kept;
}

/** The tools the file selects for a toolkit: the agents' mapping lists, else the toolkit's own `selected_tools`. */
function selectedToolNames(document: EntityExportDocument, entry: Rec, key: string): string[] {
  const mapped = records(document.applications)
    .flatMap((application) => records(application['versions']))
    .flatMap((version) => records(version['tools']))
    .filter((ref) => ref['import_uuid'] === key)
    .flatMap((ref) => strings(ref['selected_tools']));
  const names = mapped.length > 0 ? mapped : strings((entry['settings'] as Rec | undefined)?.['selected_tools']);
  return [...new Set(names)];
}

/** The toolkits of the file the check can ask about: every one but an `application` link. */
export function checkableToolkits(document: EntityExportDocument): readonly { readonly key: string; readonly entry: Rec }[] {
  return records(document.toolkits)
    .map((entry, index) => ({ key: toolkitKey(entry, index), entry }))
    .filter(({ entry }) => typeof entry['name'] === 'string' && entry['name'] !== '' && typeof entry['type'] === 'string' && entry['type'] !== 'application')
    .slice(0, MAX_CHECKED_TOOLKITS);
}

export function toolkitCheckItems(document: EntityExportDocument): ToolkitImportCheckItem[] {
  return checkableToolkits(document).map(({ key, entry }) => ({
    import_uuid: key,
    name: String(entry['name']),
    type: String(entry['type']),
    settings: identifyingSettings(entry['settings']),
    tools: selectedToolNames(document, entry, key),
  }));
}

/** What the person chose for one toolkit that exists: the existing one (which, when several), or a new one. */
export interface ToolkitChoice {
  readonly useExisting: boolean;
  readonly matchId: string | undefined;
}

function usable(matches: readonly ToolkitImportMatch[]): readonly ToolkitImportMatch[] {
  return matches.filter((match) => match.can_use);
}

/** Preselected: the existing toolkit only when it is the one match, may be used, differs in nothing and offers every tool. */
export function defaultChoice(matches: readonly ToolkitImportMatch[]): ToolkitChoice {
  const only = usable(matches).length === 1 && matches.length === 1 ? matches[0] : undefined;
  const clean = only !== undefined && only.differences.length === 0 && only.missing_tools.length === 0;
  return { useExisting: clean, matchId: only?.id };
}

/** A setting key as a person reads it: `base_url` is "base URL". */
function settingName(key: string): string {
  return key
    .split('_')
    .map((word) => (/^(url|id|api)$/.test(word) ? word.toUpperCase() : word))
    .join(' ');
}

/** In words, why the existing toolkit is not the preselected one: what differs, and which tools it lacks. */
export function mismatchLines(match: ToolkitImportMatch): readonly string[] {
  const lines: string[] = [];
  if (match.differences.length === 1) {
    lines.push(t('features.agentLifecycle.import.existingDiffers', 'Its {{setting}} is different.', { setting: settingName(match.differences[0] ?? '') }));
  } else if (match.differences.length > 1) {
    lines.push(t('features.agentLifecycle.import.existingDiffersMany', 'Its {{settings}} are different.', { settings: match.differences.map(settingName).join(', ') }));
  }
  if (match.missing_tools.length > 0) {
    lines.push(t('features.agentLifecycle.import.existingMissingTools', 'It does not offer these tools: {{tools}}', { tools: match.missing_tools.join(', ') }));
  }
  return lines;
}

/**
 * The document with the person's choices written into it: each toolkit that
 * uses an existing one names it in `use_existing_toolkit_id`. Without a choice
 * the document is returned as it was, so an import without a check is today's.
 */
export function applyToolkitChoices(document: EntityExportDocument, chosen: ReadonlyMap<string, string>): EntityExportDocument {
  if (chosen.size === 0 || document.toolkits === undefined) return document;
  const toolkits = document.toolkits.map((raw, index) => {
    const entry = raw as Rec;
    const id = chosen.get(toolkitKey(entry, index));
    return id === undefined ? raw : { ...entry, use_existing_toolkit_id: id };
  });
  return { ...document, toolkits };
}

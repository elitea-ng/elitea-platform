import { load as loadYaml } from 'js-yaml';
import JSZip from 'jszip';

import type { SkillDraft, SkillFrontmatter, SkillWriteInput } from '../model/types';
import { headerRunSettings, headerTags } from './skillHeaderMetadata';

const FRONTMATTER_PATTERN = /^---\s*\n([\s\S]*?)\n---\s*\n?([\s\S]*)$/;
/** A header for splitFrontmatter: the `---` lines stand alone, as the server reads them. */
const HEADER_PATTERN = /^---[ \t]*\n([\s\S]*?)\n---[ \t]*(?:\n([\s\S]*))?$/;
const ALLOWED_PACKAGE_ROOTS = new Set(['references', 'scripts', 'assets']);
export const MAX_IMPORT_FILE_BYTES = 32 * 1024 * 1024;

function unquote(value: string): string {
  const trimmed = value.trim();
  if (
    (trimmed.startsWith('"') && trimmed.endsWith('"')) ||
    (trimmed.startsWith("'") && trimmed.endsWith("'"))
  ) {
    return trimmed.slice(1, -1);
  }
  return trimmed;
}

function parseTags(value: string): readonly string[] {
  const trimmed = value.trim();
  if (!trimmed.startsWith('[') || !trimmed.endsWith(']')) return [];
  return trimmed
    .slice(1, -1)
    .split(',')
    .map(unquote)
    .filter(Boolean);
}

/**
 * A leading SKILL.md header split off a Markdown text: its YAML mapping and
 * the body after the closing `---`.
 */
export interface SplitFrontmatter {
  readonly header: Readonly<Record<string, unknown>>;
  readonly body: string;
}

/**
 * Splits a leading SKILL.md header off `content` (#3698-#3700). A block counts
 * as a header only when it is a YAML mapping with a `name` or `description`
 * key, so Markdown that merely opens with a `---` rule is left alone. Returns
 * null when there is no such header. The server applies the same rule
 * (services/elitea-main/internal/api/v2/skills/frontmatter.go,
 * splitInstructionsHeader).
 */
export function splitFrontmatter(content: string): SplitFrontmatter | null {
  const match = HEADER_PATTERN.exec(content.replace(/^\uFEFF/, '').replace(/\r\n?/g, '\n'));
  if (!match) return null;
  let parsed: unknown;
  try {
    parsed = loadYaml(match[1] ?? '');
  } catch {
    return null;
  }
  if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) return null;
  const header = parsed as Record<string, unknown>;
  if (!('name' in header) && !('description' in header)) return null;
  return { header, body: (match[2] ?? '').trim() };
}

const HEADER_KEY_LINE = /^(?:name|description)[ \t]*:/;

/**
 * Why the start of `content` is a broken SKILL.md header, or undefined (#3697).
 * A block that opens with `---` and names `name:` or `description:` but is not a
 * header (bad YAML, or no closing `---`) would be stored as Instructions text,
 * where neither Name nor Description follows it; the editor refuses to save it.
 * The block is read up to its closing `---` or the first blank line, so
 * Markdown that only opens with a rule, or whose later text happens to contain
 * such a line, is left alone.
 */
export function brokenHeaderMessage(content: string): string | undefined {
  const text = content.replace(/^\uFEFF/, '').replace(/\r\n?/g, '\n');
  if (!/^---[ \t]*\n/.test(text) || splitFrontmatter(text) !== null) return undefined;
  const lines = text.split('\n').slice(1);
  const end = lines.findIndex((line) => /^---[ \t]*$/.test(line) || line.trim() === '');
  const closed = end >= 0 && /^---[ \t]*$/.test(lines[end] ?? '');
  const block = end < 0 ? lines : lines.slice(0, end);
  if (!block.some((line) => HEADER_KEY_LINE.test(line))) return undefined;
  return closed ? 'The SKILL.md header is not valid YAML.' : 'The SKILL.md header is not closed with ---.';
}

/** Drops a leading SKILL.md header, for showing the body alone (Preview, #3699). */
export function stripFrontmatter(content: string): string {
  return splitFrontmatter(content)?.body ?? content;
}

/** Header keys the form or run settings take; never copied into frontmatter_json. */
const HEADER_FORM_KEYS = new Set(['name', 'description', 'tags', 'elitea_run_settings', 'elitea_version', '__proto__']);

function headerText(header: Readonly<Record<string, unknown>>, key: string): string {
  // A name the export wrote as a slug carries the display name in metadata.display_name (#3775).
  const raw = key === 'name' ? (headerDisplayName(header) ?? header[key]) : header[key];
  return typeof raw === 'string' ? raw.trim() : '';
}

const DISPLAY_NAME_KEY = 'display_name';

function headerDisplayName(header: Readonly<Record<string, unknown>>): string | undefined {
  const meta = header['metadata'];
  if (meta === null || typeof meta !== 'object' || Array.isArray(meta)) return undefined;
  const raw = (meta as Record<string, unknown>)[DISPLAY_NAME_KEY];
  return typeof raw === 'string' && raw.trim() !== '' ? raw : undefined;
}

function isEmptyRecord(value: unknown): boolean {
  return value !== null && typeof value === 'object' && !Array.isArray(value) && Object.keys(value).length === 0;
}

/** A header `metadata` mapping without the display name, which is the skill's Name, not frontmatter. */
function withoutDisplayName(raw: unknown): unknown {
  if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) return raw;
  return Object.fromEntries(Object.entries(raw as Record<string, unknown>).filter(([key]) => key !== DISPLAY_NAME_KEY));
}

/** A header field that differs from a value the user already typed. */
export interface SkillHeaderConflict {
  readonly field: 'name' | 'description';
  readonly headerValue: string;
  /** The value that was kept; the conflict is stale once the field holds anything else. */
  readonly keptValue: string;
}

export interface LiftedSkillHeader {
  readonly value: SkillWriteInput;
  /** Header values that were NOT applied because the field already held another value. */
  readonly conflicts: readonly SkillHeaderConflict[];
}

/**
 * Moves a SKILL.md header at the start of the Instructions into the form
 * (#3698). The header only fills: an empty Name or Description takes the
 * header's value, empty tags take the header's tags (`tags` or
 * `metadata.elitea-tags`), a version without run settings takes the header's
 * (`metadata.elitea-*`, `elitea_run_settings`), and every other key (license,
 * version, allowed-tools, metadata, ...) is added to the version's
 * frontmatter unless the frontmatter already has that key. A Name or
 * Description the user typed is never overwritten; the header's value comes
 * back as a conflict so the form can offer it. Returns null when the
 * Instructions do not start with a header.
 */
export function liftSkillHeader(value: SkillWriteInput): LiftedSkillHeader | null {
  const split = splitFrontmatter(value.instructions);
  if (!split) return null;
  const { header, body } = split;
  const conflicts: SkillHeaderConflict[] = [];
  const frontmatter = mergeHeaderFrontmatter(value.frontmatter_json, header);
  // Stored run settings win; the header only fills a version that has none.
  const hasRunSettings = value.run_settings !== undefined && Object.keys(value.run_settings).length > 0;
  const runSettings = hasRunSettings ? undefined : headerRunSettings(header);
  const lifted: SkillWriteInput = {
    ...value,
    name: fillField(value.name, 'name', header, conflicts),
    description: fillField(value.description, 'description', header, conflicts),
    instructions: body,
    tags: value.tags.length === 0 ? headerTags(header) : value.tags,
    ...(frontmatter ? { frontmatter_json: frontmatter } : {}),
    ...(runSettings ? { run_settings: runSettings } : {}),
  };
  return { value: lifted, conflicts };
}

function fillField(
  current: string,
  field: SkillHeaderConflict['field'],
  header: Readonly<Record<string, unknown>>,
  conflicts: SkillHeaderConflict[],
): string {
  const fromHeader = headerText(header, field);
  if (fromHeader === '') return current;
  if (current.trim() === '') return fromHeader;
  if (current.trim() !== fromHeader) conflicts.push({ field, headerValue: fromHeader, keptValue: current });
  return current;
}

/** The frontmatter with the header's extra keys added; undefined when nothing was added. */
function mergeHeaderFrontmatter(
  current: SkillFrontmatter | undefined,
  header: Readonly<Record<string, unknown>>,
): SkillFrontmatter | undefined {
  const merged: Record<string, unknown> = { ...current };
  let added = false;
  for (const [key, raw] of Object.entries(header)) {
    if (HEADER_FORM_KEYS.has(key) || Object.hasOwn(merged, key)) continue;
    const value = key === 'metadata' ? withoutDisplayName(raw) : raw;
    // A `metadata` that held only the display name is nothing to keep, as on the server.
    if (key === 'metadata' && isEmptyRecord(value)) continue;
    merged[key] = value;
    added = true;
  }
  return added ? merged : undefined;
}

function draftName(fields: ReadonlyMap<string, string>): string {
  return unquote(fields.get('display_name') ?? '') || unquote(fields.get('name') ?? '');
}

export function parseSkillMarkdown(content: string): SkillDraft {
  const match = FRONTMATTER_PATTERN.exec(content);
  if (!match) throw new Error('The file must start with YAML frontmatter.');

  const fields = new Map<string, string>();
  for (const line of (match[1] ?? '').split('\n')) {
    const separator = line.indexOf(':');
    if (separator <= 0) continue;
    fields.set(line.slice(0, separator).trim(), line.slice(separator + 1).trim());
  }

  // An export writes a slug as `name` and the display name as metadata.display_name (#3775).
  const name = draftName(fields);
  const description = unquote(fields.get('description') ?? '');
  if (name === '' || description === '') {
    throw new Error('Frontmatter must contain name and description.');
  }

  return {
    name,
    description,
    instructions: (match[2] ?? '').trim(),
    tags: parseTags(fields.get('tags') ?? ''),
  };
}

export interface SkillImportPreview {
  readonly kind: 'markdown' | 'archive' | 'plugin';
  readonly name: string;
  readonly description: string;
  readonly fileCount: number;
  /** The Instructions the file carries (a SKILL.md body); undefined for a plugin, which holds several skills. */
  readonly instructions?: string;
  readonly pluginSkills?: readonly string[];
  /** The names the import would create, for asking which already exist (one for a skill, one for each skill of a plugin). */
  readonly names: readonly string[];
}

function isMacLitter(name: string): boolean {
  return name.startsWith('__MACOSX/') || name === '__MACOSX' || name.endsWith('/.DS_Store') || name === '.DS_Store';
}

interface PluginEntry {
  readonly entry: JSZip.JSZipObject;
  /** The folder (a skill) or file name (a command) the entry sits in: the name when its header gives none. */
  readonly fallback: string;
}

function findPluginSkillEntries(entries: readonly JSZip.JSZipObject[]): readonly PluginEntry[] {
  const found: PluginEntry[] = [];
  for (const entry of entries) {
    if (entry.dir) continue;
    if (/^(?:[^/]+\/)?skills\/[^/]+\/SKILL\.md$/i.test(entry.name)) {
      const parts = entry.name.split('/');
      const idx = parts.findIndex((part) => part === 'skills');
      const folder = idx >= 0 ? parts[idx + 1] : undefined;
      if (folder) found.push({ entry, fallback: folder });
    } else if (/^(?:[^/]+\/)?commands\/[^/]+\.md$/i.test(entry.name)) {
      const base = entry.name.split('/').pop() ?? '';
      found.push({ entry, fallback: base.replace(/\.md$/i, '') });
    }
  }
  return found;
}

/**
 * The names the server will store for a plugin's skills: each SKILL.md's own
 * `name` (its display name when the export wrote a slug), not its folder, so the
 * name check asks about what the import would create (#4508). A header that
 * cannot be read keeps the folder or file name.
 */
async function pluginSkillNames(found: readonly PluginEntry[]): Promise<readonly string[]> {
  return Promise.all(
    found.map(async ({ entry, fallback }) => {
      try {
        return parseSkillMarkdown(await entry.async('string')).name;
      } catch {
        return fallback;
      }
    }),
  );
}

export async function inspectSkillImportFile(file: File): Promise<SkillImportPreview> {
  if (file.size > MAX_IMPORT_FILE_BYTES) {
    throw new Error('Import file exceeds the 32 MB limit.');
  }
  const lower = file.name.toLowerCase();
  if (lower.endsWith('.md')) {
    const draft = parseSkillMarkdown(await file.text());
    return {
      kind: 'markdown',
      name: draft.name,
      description: draft.description,
      fileCount: 0,
      instructions: draft.instructions,
      names: [draft.name],
    };
  }
  if (!lower.endsWith('.zip') && !lower.endsWith('.skill')) {
    throw new Error('Only .md, .zip, or .skill files can be imported.');
  }

  const zip = await JSZip.loadAsync(await file.arrayBuffer());
  const entries = Object.values(zip.files).filter((item) => !item.dir && !isMacLitter(item.name));

  const pluginJson = entries.find((item) => /^(?:[^/]+\/)?\.claude-plugin\/plugin\.json$/i.test(item.name));
  if (pluginJson) {
    const pluginSkills = await pluginSkillNames(findPluginSkillEntries(entries));
    if (pluginSkills.length === 0) {
      throw new Error('This plugin archive does not contain any skills or commands.');
    }
    return {
      kind: 'plugin',
      name: file.name.replace(/\.(zip|skill)$/i, ''),
      description: `Claude plugin package (${String(pluginSkills.length)} skills/commands)`,
      fileCount: entries.length,
      pluginSkills,
      names: pluginSkills,
    };
  }

  const skillEntry = entries.find((item) => /^(?:[^/]+\/)?SKILL\.md$/i.test(item.name));
  if (!skillEntry) {
    throw new Error('Archive must contain a SKILL.md file or .claude-plugin/plugin.json.');
  }

  const draft = parseSkillMarkdown(await skillEntry.async('string'));
  const rootPrefix = skillEntry.name.includes('/') ? skillEntry.name.slice(0, skillEntry.name.indexOf('/') + 1) : '';
  const packageFiles = entries.filter((item) => {
    if (item.name === skillEntry.name || !item.name.startsWith(rootPrefix)) return false;
    const rel = item.name.slice(rootPrefix.length);
    const top = rel.split('/')[0] ?? '';
    return ALLOWED_PACKAGE_ROOTS.has(top);
  });

  return {
    kind: 'archive',
    name: draft.name,
    description: draft.description,
    fileCount: packageFiles.length,
    instructions: draft.instructions,
    names: [draft.name],
  };
}

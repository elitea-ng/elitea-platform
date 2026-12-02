import JSZip from 'jszip';

import type { SkillDraft } from '../model/types';

const FRONTMATTER_PATTERN = /^---\s*\n([\s\S]*?)\n---\s*\n?([\s\S]*)$/;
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

export function parseSkillMarkdown(content: string): SkillDraft {
  const match = FRONTMATTER_PATTERN.exec(content);
  if (!match) throw new Error('The file must start with YAML frontmatter.');

  const fields = new Map<string, string>();
  for (const line of (match[1] ?? '').split('\n')) {
    const separator = line.indexOf(':');
    if (separator <= 0) continue;
    fields.set(line.slice(0, separator).trim(), line.slice(separator + 1).trim());
  }

  const name = unquote(fields.get('name') ?? '');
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
  readonly pluginSkills?: readonly string[];
}

function isMacLitter(name: string): boolean {
  return name.startsWith('__MACOSX/') || name === '__MACOSX' || name.endsWith('/.DS_Store') || name === '.DS_Store';
}

function findPluginSkillNames(entries: readonly JSZip.JSZipObject[]): readonly string[] {
  const names: string[] = [];
  for (const entry of entries) {
    if (entry.dir) continue;
    if (/^(?:[^/]+\/)?skills\/[^/]+\/SKILL\.md$/i.test(entry.name)) {
      const parts = entry.name.split('/');
      const idx = parts.findIndex((part) => part === 'skills');
      const folder = idx >= 0 ? parts[idx + 1] : undefined;
      if (folder) names.push(folder);
    } else if (/^(?:[^/]+\/)?commands\/[^/]+\.md$/i.test(entry.name)) {
      const base = entry.name.split('/').pop() ?? '';
      names.push(base.replace(/\.md$/i, ''));
    }
  }
  return names;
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
    };
  }
  if (!lower.endsWith('.zip') && !lower.endsWith('.skill')) {
    throw new Error('Only .md, .zip, or .skill files can be imported.');
  }

  const zip = await JSZip.loadAsync(await file.arrayBuffer());
  const entries = Object.values(zip.files).filter((item) => !item.dir && !isMacLitter(item.name));

  const pluginJson = entries.find((item) => /^(?:[^/]+\/)?\.claude-plugin\/plugin\.json$/i.test(item.name));
  if (pluginJson) {
    const pluginSkills = findPluginSkillNames(entries);
    if (pluginSkills.length === 0) {
      throw new Error('This plugin archive does not contain any skills or commands.');
    }
    return {
      kind: 'plugin',
      name: file.name.replace(/\.(zip|skill)$/i, ''),
      description: `Claude plugin package (${String(pluginSkills.length)} skills/commands)`,
      fileCount: entries.length,
      pluginSkills,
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
  };
}

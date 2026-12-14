import JSZip from 'jszip';
import { describe, expect, it } from 'vitest';

import {
  inspectSkillImportFile,
  liftSkillHeader,
  MAX_IMPORT_FILE_BYTES,
  parseSkillMarkdown,
  splitFrontmatter,
  stripFrontmatter,
} from './skillImport';

describe('parseSkillMarkdown', () => {
  it('parses quoted metadata, tags, and the Markdown body', () => {
    expect(
      parseSkillMarkdown(`---
name: "Review code"
description: 'Find defects'
tags: [quality, "review"]
---
# Instructions
Be careful.`),
    ).toEqual({
      name: 'Review code',
      description: 'Find defects',
      tags: ['quality', 'review'],
      instructions: '# Instructions\nBe careful.',
    });
  });

  it('allows missing or non-array tags', () => {
    expect(parseSkillMarkdown('---\nname: A\ndescription: B\ntags: quality\n---\nRun').tags).toEqual([]);
  });

  it('rejects content without frontmatter', () => {
    expect(() => parseSkillMarkdown('# Skill')).toThrow('frontmatter');
  });

  it('rejects frontmatter without required metadata', () => {
    expect(() => parseSkillMarkdown('---\nname: A\n---\nBody')).toThrow('name and description');
  });
});

describe('inspectSkillImportFile', () => {
  it('previews .skill archives and Claude plugin packages', async () => {
    const zip = new JSZip();
    zip.file('pkg/SKILL.md', '---\nname: zip-skill\ndescription: Packaged skill\n---\nBody');
    zip.file('pkg/references/guide.md', '# Guide');
    const bytes = await zip.generateAsync({ type: 'arraybuffer' });
    const archive = new File([bytes], 'pkg.skill', { type: 'application/zip' });
    Object.defineProperty(archive, 'arrayBuffer', { value: () => Promise.resolve(bytes) });

    await expect(inspectSkillImportFile(archive)).resolves.toEqual({
      kind: 'archive',
      name: 'zip-skill',
      description: 'Packaged skill',
      fileCount: 1,
    });

    const pluginZip = new JSZip();
    pluginZip.file('.claude-plugin/plugin.json', '{"name":"demo-plugin"}');
    pluginZip.file('skills/alpha/SKILL.md', '---\nname: alpha\ndescription: A\n---\nBody');
    pluginZip.file('commands/audit.md', 'Audit repository');
    const pBytes = await pluginZip.generateAsync({ type: 'arraybuffer' });
    const pluginFile = new File([pBytes], 'demo-plugin.zip', { type: 'application/zip' });
    Object.defineProperty(pluginFile, 'arrayBuffer', { value: () => Promise.resolve(pBytes) });

    await expect(inspectSkillImportFile(pluginFile)).resolves.toEqual({
      kind: 'plugin',
      name: 'demo-plugin',
      description: 'Claude plugin package (2 skills/commands)',
      fileCount: 3,
      pluginSkills: ['alpha', 'audit'],
    });
  });

  it('rejects files larger than MAX_IMPORT_FILE_BYTES before reading', async () => {
    const oversized = new File(['x'], 'huge.zip', { type: 'application/zip' });
    Object.defineProperty(oversized, 'size', { value: MAX_IMPORT_FILE_BYTES + 1 });
    await expect(inspectSkillImportFile(oversized)).rejects.toThrow('32 MB');
  });
});

describe('splitFrontmatter', () => {
  it('splits a SKILL.md header off the body, CRLF and BOM included', () => {
    expect(splitFrontmatter('\uFEFF---\r\nname: a\r\ndescription: b\r\n---\r\n\r\n# Body')).toEqual({
      header: { name: 'a', description: 'b' },
      body: '# Body',
    });
  });

  it('ignores a leading block without name or description, and invalid YAML', () => {
    expect(splitFrontmatter('---\nIntro\n---\nBody')).toBeNull();
    expect(splitFrontmatter('---\nname: [unclosed\n---\nBody')).toBeNull();
    expect(stripFrontmatter('# Plain')).toBe('# Plain');
  });
});

describe('liftSkillHeader', () => {
  const base = { name: '', description: '', instructions: '', tags: [] as readonly string[] };

  it('fills empty fields and adds new frontmatter keys without overwriting stored ones', () => {
    const lifted = liftSkillHeader({
      ...base,
      instructions: '---\nname: n\ndescription: d\ntags: [x]\nlicense: MIT\ncompatibility: any\n---\nBody',
      frontmatter_json: { license: 'Apache-2.0' },
    });
    expect(lifted).toEqual({
      value: {
        name: 'n',
        description: 'd',
        instructions: 'Body',
        tags: ['x'],
        frontmatter_json: { license: 'Apache-2.0', compatibility: 'any' },
      },
      conflicts: [],
    });
  });

  it('reports a differing typed value as a conflict instead of overwriting it', () => {
    const lifted = liftSkillHeader({ ...base, name: 'mine', instructions: '---\nname: theirs\n---\nBody' });
    expect(lifted?.value.name).toBe('mine');
    expect(lifted?.conflicts).toEqual([{ field: 'name', headerValue: 'theirs' }]);
  });

  it('returns null when Instructions have no header', () => {
    expect(liftSkillHeader({ ...base, instructions: '# Body' })).toBeNull();
  });
});

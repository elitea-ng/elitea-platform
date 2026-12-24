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
      instructions: 'Body',
      names: ['zip-skill'],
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
      names: ['alpha', 'audit'],
    });
  });

  it('names a plugin\'s skills by the SKILL.md header, not the folder (#4508)', async () => {
    const zip = new JSZip();
    zip.file('.claude-plugin/plugin.json', '{}');
    zip.file('skills/folder/SKILL.md', '---\nname: Real Name\ndescription: A\n---\nBody');
    zip.file('skills/broken/SKILL.md', 'no header');
    const bytes = await zip.generateAsync({ type: 'arraybuffer' });
    const file = new File([bytes], 'p.zip', { type: 'application/zip' });
    Object.defineProperty(file, 'arrayBuffer', { value: () => Promise.resolve(bytes) });
    await expect(inspectSkillImportFile(file)).resolves.toMatchObject({ names: ['Real Name', 'broken'] });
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

  it('restores the display name an export wrote beside its slug (#3775)', () => {
    const lifted = liftSkillHeader({
      ...base,
      instructions:
        '---\nname: my-review-helper-v2\ndescription: d\nmetadata:\n  display_name: My Review Helper (v2)\n  owner: me\n---\nBody',
    });
    expect(lifted?.value.name).toBe('My Review Helper (v2)');
    expect(lifted?.value.frontmatter_json).toEqual({ metadata: { owner: 'me' } });
  });

  it('adds no empty metadata when the header held only the display name (#3775)', () => {
    const lifted = liftSkillHeader({
      ...base,
      instructions: '---\nname: a-b\ndescription: d\nmetadata:\n  display_name: A B\n---\nBody',
    });
    expect(lifted?.value.frontmatter_json).toBeUndefined();
  });

  it('previews the display name of an exported SKILL.md (#3775)', () => {
    const draft = parseSkillMarkdown(
      '---\nname: my-review-helper-v2\ndescription: d\nmetadata:\n  display_name: My Review Helper (v2)\n---\nBody',
    );
    expect(draft.name).toBe('My Review Helper (v2)');
  });

  it('reports a differing typed value as a conflict instead of overwriting it', () => {
    const lifted = liftSkillHeader({ ...base, name: 'mine', instructions: '---\nname: theirs\n---\nBody' });
    expect(lifted?.value.name).toBe('mine');
    expect(lifted?.conflicts).toEqual([{ field: 'name', headerValue: 'theirs', keptValue: 'mine' }]);
  });

  it('reads tags and run settings from an exported header instead of dropping them', () => {
    const lifted = liftSkillHeader({
      ...base,
      instructions: [
        '---',
        'name: n',
        'description: d',
        'metadata:',
        '  elitea-tags: \'["a","b"]\'',
        '  elitea-model: gpt-x',
        '  elitea-temperature: "0.5"',
        '  owner: team',
        '---',
        'Body',
      ].join('\n'),
    });
    expect(lifted?.value.tags).toEqual(['a', 'b']);
    expect(lifted?.value.run_settings).toEqual({
      ignore_project_context: false,
      llm_settings: { model_name: 'gpt-x', temperature: 0.5, max_tokens: -1 },
    });
  });

  it('keeps stored run settings over the header', () => {
    const stored = { ignore_project_context: true };
    const lifted = liftSkillHeader({
      ...base,
      run_settings: stored,
      instructions: '---\nname: n\nelitea_run_settings:\n  model_name: m\n---\nBody',
    });
    expect(lifted?.value.run_settings).toBe(stored);
    expect(lifted?.value.frontmatter_json).toBeUndefined();
  });

  it('copies inherited-looking keys as own keys and never touches the prototype', () => {
    const lifted = liftSkillHeader({
      ...base,
      instructions: '---\nname: n\nconstructor: c\ntoString: t\n__proto__:\n  polluted: true\n---\nBody',
    });
    const fm = lifted?.value.frontmatter_json ?? {};
    expect(fm).toEqual({ constructor: 'c', toString: 't' });
    expect(Object.getPrototypeOf(fm)).toBe(Object.prototype);
    expect(JSON.stringify(fm)).toBe('{"constructor":"c","toString":"t"}');
  });

  it('returns null when Instructions have no header', () => {
    expect(liftSkillHeader({ ...base, instructions: '# Body' })).toBeNull();
  });
});

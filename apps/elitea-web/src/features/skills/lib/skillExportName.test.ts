import { describe, expect, it } from 'vitest';

import { isSkillNameRefused, skillExportName } from './skillExportName';

describe('skillExportName', () => {
  it('keeps a name that is already a spec name', () => {
    expect(skillExportName('release-notes-2')).toBe('release-notes-2');
  });

  // Same results as `TestSlugifySkillName` expects on the server.
  it('makes a lowercase export name from a free display name', () => {
    expect(skillExportName('QA5 Bad_Name!')).toBe('qa5-bad-name');
    expect(skillExportName('My Review Helper (v2)')).toBe('my-review-helper-v2');
    expect(skillExportName('  --Hello   World--  ')).toBe('hello-world');
  });

  it('cuts the reserved words and the length', () => {
    expect(skillExportName('Claude Helper')).toBe('helper');
    expect(skillExportName('my-anthropic-tool')).toBe('my-tool');
    const long = skillExportName(`${'a'.repeat(63)} bbb`);
    expect(long).toBe('a'.repeat(63));
    expect(skillExportName('x'.repeat(100))).toBe('x'.repeat(64));
  });

  it('has none for a name with no letter A-Z or digit', () => {
    expect(skillExportName('!!!')).toBeUndefined();
    expect(skillExportName('Мій скіл')).toBeUndefined();
    expect(skillExportName('claude')).toBeUndefined();
    expect(skillExportName('技能')).toBeUndefined();
  });
});

describe('isSkillNameRefused', () => {
  it('refuses only a name no export name can be made from', () => {
    expect(isSkillNameRefused('QA5 Bad_Name!')).toBe(false);
    expect(isSkillNameRefused('Мій скіл')).toBe(true);
    expect(isSkillNameRefused('   ')).toBe(false);
  });

  it('does not refuse the name a skill already holds', () => {
    expect(isSkillNameRefused('Мій скіл', 'Мій скіл')).toBe(false);
    expect(isSkillNameRefused('Мій скіл!', 'Мій скіл')).toBe(true);
  });
});

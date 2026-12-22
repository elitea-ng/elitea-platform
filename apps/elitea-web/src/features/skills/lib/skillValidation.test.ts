import { describe, expect, it } from 'vitest';

import {
  isSkillValid,
  publishShortfall,
  SKILL_DESCRIPTION_PUBLISH_MIN_LENGTH,
  SKILL_INSTRUCTIONS_PUBLISH_MIN_LENGTH,
  SKILL_DESCRIPTION_MAX_LENGTH,
  SKILL_INSTRUCTIONS_MAX_LENGTH,
  SKILL_NAME_MAX_LENGTH,
  validateSkill,
} from './skillValidation';

describe('skill validation', () => {
  it('accepts a complete skill and ignores surrounding whitespace', () => {
    const input = { name: ' Name ', description: ' Description ', instructions: ' Do it ', tags: [] };
    expect(validateSkill(input)).toEqual({});
    expect(isSkillValid(input)).toBe(true);
  });

  it('requires all three text fields', () => {
    const errors = validateSkill({ name: ' ', description: '', instructions: '\n', tags: [] });
    expect(errors).toEqual({
      name: 'Name is required.',
      description: 'Description is required.',
      instructions: 'Instructions are required.',
    });
    expect(isSkillValid({ name: '', description: '', instructions: '', tags: [] })).toBe(false);
  });

  /* elitea_issues: #5900 — asked for the Instructions limit to grow from
     2,500 to 5,000 characters; SKILL_INSTRUCTIONS_MAX_LENGTH is 50,000, ten
     times the requested ceiling, so the request is already satisfied. */
  it('enforces the published maximum lengths', () => {
    const errors = validateSkill({
      name: 'n'.repeat(SKILL_NAME_MAX_LENGTH + 1),
      description: 'd'.repeat(SKILL_DESCRIPTION_MAX_LENGTH + 1),
      instructions: 'i'.repeat(SKILL_INSTRUCTIONS_MAX_LENGTH + 1),
      tags: [],
    });
    expect(errors.name).toContain(String(SKILL_NAME_MAX_LENGTH));
    expect(errors.description).toContain(String(SKILL_DESCRIPTION_MAX_LENGTH));
    expect(errors.instructions).toContain(String(SKILL_INSTRUCTIONS_MAX_LENGTH));
  });

  // issue 3398: the publish minimums are the server's (validate.go), and a
  // short draft still saves.
  it('reports the publish shortfall in characters, the way the publish check counts, and none once the field meets it', () => {
    expect(SKILL_DESCRIPTION_PUBLISH_MIN_LENGTH).toBe(50);
    expect(SKILL_INSTRUCTIONS_PUBLISH_MIN_LENGTH).toBe(100);
    expect(publishShortfall('Reviews code.', SKILL_DESCRIPTION_PUBLISH_MIN_LENGTH)).toEqual({ min: 50, current: 13 });
    // Trimmed, like strings.TrimSpace on the server.
    expect(publishShortfall(`  ${'a'.repeat(49)}  `, 50)).toEqual({ min: 50, current: 49 });
    expect(publishShortfall('a'.repeat(50), 50)).toBeUndefined();
    // Characters, not bytes or UTF-16 units, like the server's rune count.
    expect(publishShortfall('я'.repeat(25), 50)).toEqual({ min: 50, current: 25 });
    expect(publishShortfall('😀'.repeat(50), 50)).toBeUndefined();
    expect(validateSkill({ name: 'Reviewer', description: 'Reviews code.', instructions: 'Be careful.', tags: [] })).toEqual({});
  });

  // #4373: a free display name saves, and only one no export name can be made from is refused.
  it('accepts a display name that is not a spec name and refuses one without an export name', () => {
    const base = { description: 'Description', instructions: 'Do it', tags: [] };
    expect(validateSkill({ ...base, name: 'QA5 Bad_Name!' })).toEqual({});
    expect(validateSkill({ ...base, name: 'Мій скіл' }).name).toMatch(/export name needs at least one letter A-Z or digit/);
    expect(isSkillValid({ ...base, name: 'Мій скіл' }, 'Мій скіл')).toBe(true);
  });
});

import { describe, expect, it } from 'vitest';

import { appliedSkillActions, appliedSkillNames } from './appliedSkills';

describe('appliedSkillNames', () => {
  it('reads the live turn from the final frame and a reload from the message meta', () => {
    const skills = [{ skill_id: '00000001-0000-4000-8001-000000000000', name: 'first' }, { skill_id: '00000002-0000-4000-8001-000000000000', name: 'second' }];
    expect(appliedSkillNames({ responseMetadata: { invoked_skills: skills } })).toEqual(['first', 'second']);
    expect(appliedSkillNames({ responseMetadata: undefined, invokedSkills: skills })).toEqual(['first', 'second']);
  });

  it('leaves out a skill the model loaded (it has its own step), repeats and blank names', () => {
    expect(
      appliedSkillNames({
        responseMetadata: { invoked_skills: [{ name: 'a', loaded_by_model: true }, { name: 'b' }, { name: 'b' }, { name: ' ' }, null, 'c'] },
      }),
    ).toEqual(['b']);
  });

  it('is empty when the run applied none', () => {
    expect(appliedSkillNames({ responseMetadata: {} })).toEqual([]);
    expect(appliedSkillNames({ responseMetadata: { invoked_skills: 'x' } })).toEqual([]);
  });
});

describe('appliedSkillActions', () => {
  it('makes one finished step per skill, timed with the first step', () => {
    const [step] = appliedSkillActions(['first'], { created_at: 'c', ended_at: 'e', timestamp: 't' });
    expect(step).toMatchObject({ name: 'skill_applied', status: 'complete', toolInputs: { name: 'first' }, created_at: 'c', timestamp: 't' });
  });
});

import { describe, expect, it } from 'vitest';

import { resolveSemanticStepPresentation } from './stepCategory';

/** ADR-0050 amendment 3, decision 7: a skill the model loaded from the catalogue reads "used by the model". */
describe('resolveSemanticStepPresentation — load_skill', () => {
  it('labels a skill the model loaded from the catalogue as used by the model', () => {
    const step = resolveSemanticStepPresentation({
      name: 'load_skill',
      status: 'complete',
      toolInputs: { skill: 'DeployCheck' },
      toolOutputs: JSON.stringify({ id: 'skill:7:version:107', loaded_by_model: true, skill_version_id: '00000107-0000-4000-8001-000000000000' }),
    });
    expect(step.labelKey).toBe('features.chatMessages.stepCategory.skillUsedByModel');
    expect(step.labelDefault).toBe('Skill used by the model:');
    expect(step.target).toBe('DeployCheck');
  });

  it('keeps "Loaded skill" for a skill a person picked or the agent carries', () => {
    const step = resolveSemanticStepPresentation({
      name: 'load_skill',
      status: 'complete',
      toolInputs: { skill: 'DeployCheck' },
      toolOutputs: { id: 'skill:7:version:107' },
    });
    expect(step.labelKey).toBe('features.chatMessages.stepCategory.skill');
    expect(step.labelDefault).toBe('Loaded skill:');
  });

  it('says "Loading skill" while it runs, whoever asked for it', () => {
    const step = resolveSemanticStepPresentation({ name: 'load_skill', status: 'running', toolInputs: { skill: 'DeployCheck' }, toolOutputs: { loaded_by_model: true } });
    expect(step.labelKey).toBe('features.chatMessages.stepCategory.skillLoading');
  });
});

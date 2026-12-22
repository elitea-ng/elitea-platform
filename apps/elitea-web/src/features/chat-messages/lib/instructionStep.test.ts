import { describe, expect, it } from 'vitest';

import { buildActionMetaLine, resolveSemanticStepPresentation } from './stepCategory';

const NOT_FOUND = JSON.stringify({ status: 'not_found', message: 'Continue without it.' });

/** #4103: nothing to load is an expected answer; a real failure still reads "Failed". */
describe('an instruction tool that found nothing', () => {
  it('says the skill was not found and the step was skipped', () => {
    const action = { name: 'load_skill', status: 'complete', toolInputs: { skill: 'trip-planning' }, toolOutputs: NOT_FOUND };
    const step = resolveSemanticStepPresentation(action);
    expect(step.labelDefault).toBe('Skill not found:');
    expect(step.target).toBe('trip-planning');
    expect(buildActionMetaLine(action, step.target, false)).toBe('Skipped · load_skill');
  });

  it('says the project context is not configured', () => {
    const action = { name: 'read_project_context', status: 'complete', toolInputs: {}, toolOutputs: { status: 'not_found' } };
    const step = resolveSemanticStepPresentation(action);
    expect(step.labelDefault).toBe('Not configured:');
    expect(step.target).toBe('Project context');
    expect(buildActionMetaLine(action, step.target, false)).toBe('Skipped · read_project_context');
  });

  it('keeps a real failure of the same tool as failed', () => {
    const action = { name: 'load_skill', status: 'error', toolInputs: { skill: 'a' }, toolOutputs: { error: 'service unavailable' } };
    expect(resolveSemanticStepPresentation(action).labelDefault).toBe('Loaded skill:');
    expect(buildActionMetaLine(action, 'a', true)).toBe('Failed · load_skill');
  });

  it('does not touch another tool that answers the same status', () => {
    const action = { name: 'read_file', status: 'complete', toolOutputs: { status: 'not_found' } };
    expect(resolveSemanticStepPresentation(action).labelDefault).toBe('Toolkit call:');
    expect(buildActionMetaLine(action, 'x', false)).toBe('Complete · read_file');
  });
});

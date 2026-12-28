import { describe, expect, it } from 'vitest';

import { modelParticipant, resolveDefaultModel, trySkillErrorMessage } from './useTrySkill';

describe('the model a Try starts on (ADR-0051 amendment 1, A1.3)', () => {
  it('is the one marked default, as the new-chat screen picks it', () => {
    expect(resolveDefaultModel([{ name: 'a', project_id: '00000001-0000-4000-8001-000000000000' }, { name: 'b', project_id: '00000001-0000-4000-8001-000000000000', default: true }])?.name).toBe('b');
  });

  it('is the first model when none is marked default, and nothing for a project with no model', () => {
    expect(resolveDefaultModel([{ name: 'a', project_id: '00000001-0000-4000-8001-000000000000' }, { name: 'b', project_id: '00000001-0000-4000-8001-000000000000' }])?.name).toBe('a');
    expect(resolveDefaultModel([])).toBeUndefined();
  });

  // Issue 3360: an `llm` participant made Main refuse every turn of the Try. The model rides on the conversation's
  // model responder, as a chat started from the composer carries it.
  it('is the model responder carrying the model alone: no toolkit, no tool, the model\'s own project', () => {
    expect(modelParticipant({ name: 'shared-model', project_id: '00000001-0000-4000-8001-000000000000' })).toEqual({
      entity_name: 'dummy',
      entity_meta: {},
      entity_settings: { llm_settings: { model_name: 'shared-model', model_project_id: '00000001-0000-4000-8001-000000000000' } },
    });
  });

  it('says the chat was not started for want of a model only when that is why', () => {
    expect(trySkillErrorMessage(new Error('network'))).toBe('The chat could not be started. Try again.');
  });
});

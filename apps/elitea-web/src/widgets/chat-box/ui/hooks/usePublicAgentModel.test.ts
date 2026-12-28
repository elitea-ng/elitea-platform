import { describe, expect, it } from 'vitest';

import { participantModelSettings, publicAgentRow, shownModelSettings } from './usePublicAgentModel';

const PUBLIC = '00000001-0000-4000-8001-000000000000';

describe('publicAgentRow (#3580)', () => {
  it('takes the composer picker for an agent of the public project', () => {
    const agent = { id: '00000025-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000131-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000141-0000-4000-8001-000000000000' } };
    expect(publicAgentRow(agent, PUBLIC)).toBe(agent);
  });

  it('leaves an agent of the person\'s own project on its chat-model behaviour', () => {
    const own = { id: '00000021-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000031-0000-4000-8001-000000000000', project_id: '00000019-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000041-0000-4000-8001-000000000000' } };
    expect(publicAgentRow(own, PUBLIC)).toBeUndefined();
  });

  it('ignores the model responder, a missing target and an unknown public project', () => {
    expect(publicAgentRow({ id: '00000023-0000-4000-8001-000000000000', entity_name: 'dummy', entity_meta: {} }, PUBLIC)).toBeUndefined();
    expect(publicAgentRow(undefined, PUBLIC)).toBeUndefined();
    expect(publicAgentRow({ id: '00000025-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { project_id: '00000001-0000-4000-8001-000000000000' } }, '')).toBeUndefined();
  });
});

describe('participantModelSettings (#3580)', () => {
  it('reads the stored choice, and nothing for a participant without one', () => {
    expect(participantModelSettings({ entity_settings: { llm_settings: { model_name: 'GPT-6-Luna', model_project_id: '00000001-0000-4000-8001-000000000000' } } }))
      .toEqual({ model_name: 'GPT-6-Luna', model_project_id: '00000001-0000-4000-8001-000000000000' });
    expect(participantModelSettings({ entity_settings: { version_id: '00000141-0000-4000-8001-000000000000' } })).toEqual({});
    expect(participantModelSettings({ entity_settings: { llm_settings: [] } })).toEqual({});
  });
});

describe('shownModelSettings (#3580)', () => {
  const own = { llm_settings: { model_name: 'Claude-Haiku-5.5', model_project_id: '00000001-0000-4000-8001-000000000000' } };

  it('shows the model the agent runs on until a choice is stored', () => {
    expect(shownModelSettings({ entity_settings: { version_id: '00000141-0000-4000-8001-000000000000' } }, own)).toEqual(own.llm_settings);
    expect(shownModelSettings({ entity_settings: { llm_settings: {} } }, own)).toEqual(own.llm_settings);
  });

  it('shows the stored choice once there is one', () => {
    const stored = { model_name: 'GPT-6-Luna', model_project_id: '00000001-0000-4000-8001-000000000000' };
    expect(shownModelSettings({ entity_settings: { llm_settings: stored } }, own)).toEqual(stored);
  });

  it('shows nothing before the agent\'s details load', () => {
    expect(shownModelSettings({ entity_settings: {} }, undefined)).toEqual({});
  });
});

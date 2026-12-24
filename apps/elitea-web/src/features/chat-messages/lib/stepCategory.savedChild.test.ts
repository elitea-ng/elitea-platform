import { describe, expect, it } from 'vitest';

import { resolveSemanticStepPresentation } from './stepCategory';

/**
 * #4019: a parent calls a saved child agent by its selector,
 * `elitea_agent_<application>_v_<version>`. A child with no tools of its own
 * showed that call as "Toolkit call: <agent> · elitea_agent_79_v_144"; the
 * step names the agent, never the internal id.
 */
describe('resolveSemanticStepPresentation — a call to a saved child', () => {
  const call = {
    name: 'elitea_agent_79_v_144',
    original_name: 'elitea_agent_79_v_144',
    toolInputs: { task: 'Say hi.' },
    toolOutputs: { response: 'Hi.' },
    toolMeta: { display_name: 'QA5-Plain-12161238T', toolkit_type: 'application' },
  };

  it('names the agent it called, without the internal tool name', () => {
    const step = resolveSemanticStepPresentation({ ...call, status: 'complete' });
    expect(step.labelKey).toBe('features.chatMessages.delegation.v3CalledSavedEntity');
    expect(step.labelDefault).toBe('Called saved:');
    expect(step.target).toBe('QA5-Plain-12161238T');
    expect(step.target).not.toContain('elitea_agent_');
  });

  it('says it is calling the agent while the call runs', () => {
    const step = resolveSemanticStepPresentation({ ...call, status: 'running' });
    expect(step.labelKey).toBe('features.chatMessages.delegation.savedAgent');
    expect(step.labelDefault).toBe('Calling saved agent:');
  });

  it('says pipeline for a saved pipeline', () => {
    const step = resolveSemanticStepPresentation({
      ...call,
      status: 'processing',
      toolMeta: { display_name: 'Nightly digest', toolkit_type: 'pipeline' },
    });
    expect(step.labelKey).toBe('features.chatMessages.delegation.savedPipeline');
    expect(step.target).toBe('Nightly digest');
  });

  it('falls back to the kind, never to the id, when the call carries no name', () => {
    const agent = resolveSemanticStepPresentation({ name: 'elitea_agent_79_v_144', status: 'complete' });
    expect(agent.target).toBe('Saved Agent');
    const pipeline = resolveSemanticStepPresentation({ name: 'elitea_agent_8_v_2', status: 'complete', toolMeta: { agent_type: 'pipeline' } });
    expect(pipeline.target).toBe('Saved Pipeline');
  });

  it('knows the server tool name (internal numbers) and not a name made of GUIDs', () => {
    const guid = '00000079-0000-4000-8001-000000000000';
    const named = resolveSemanticStepPresentation({ name: `elitea_agent_${guid}_v_${guid}`, status: 'complete' });
    expect(named.labelDefault).toBe('Toolkit call:');
    expect(resolveSemanticStepPresentation({ name: 'elitea_agent_79_v_144', status: 'complete' }).labelDefault).toBe('Called saved:');
  });

  it('leaves an ordinary toolkit call as it was', () => {
    const step = resolveSemanticStepPresentation({
      name: 'read_file',
      status: 'complete',
      toolMeta: { display_name: 'qa5-shelf', toolkit_type: 'artifact' },
    });
    expect(step.labelDefault).toBe('Toolkit call:');
    expect(step.target).toBe('qa5-shelf · read_file');
  });
});

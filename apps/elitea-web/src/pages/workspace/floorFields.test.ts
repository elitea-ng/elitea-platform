import { describe, expect, it } from 'vitest';

import { companionParticipant, executorFixes, threadAgentsOf, type ThreadAgent } from './useEnsureConversation';
import { cloudLeadOf } from './CloudLeadNotice';
import { defaultVersionOf, floorFields, routedRequest } from './useSendPrompt';

const coder: ThreadAgent = { participantId: '00000077-0000-4000-8001-000000000000', applicationId: '00000005-0000-4000-8001-000000000000', name: 'Coder', versionId: '00000009-0000-4000-8001-000000000000', cloud: false };
const reviewer: ThreadAgent = { participantId: '00000088-0000-4000-8001-000000000000', applicationId: '00000006-0000-4000-8001-000000000000', name: 'Reviewer', versionId: '00000010-0000-4000-8001-000000000000', cloud: true };

describe('floorFields (ADR-0050 decision 7f)', () => {
  it('addresses the agents a message names, and starts on the first one named', () => {
    expect(floorFields('@Reviewer then @Coder: check the diff', [coder, reviewer])).toEqual({ addressed_to: ['00000088-0000-4000-8001-000000000000', '00000077-0000-4000-8001-000000000000'], application_id: '00000006-0000-4000-8001-000000000000', version_id: '00000010-0000-4000-8001-000000000000', participant_id: '00000088-0000-4000-8001-000000000000', cloud_agent: true });
    expect(floorFields('@Coder and @Reviewer', [coder, reviewer])).toEqual({ addressed_to: ['00000077-0000-4000-8001-000000000000', '00000088-0000-4000-8001-000000000000'], application_id: '00000005-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', participant_id: '00000077-0000-4000-8001-000000000000' });
  });

  it('changes nothing for a thread of one agent, or a message that names none', () => {
    expect(floorFields('@Coder fix it', [coder])).toEqual({});
    expect(floorFields('fix it', [coder, reviewer])).toEqual({});
    expect(floorFields('mail me@Coderhouse', [coder, reviewer])).toEqual({});
  });

  it('starts an unaddressed message on the lead, never addressed to the composer’s agent (decision 7c, #1917)', () => {
    const lead = { floor: { policy: 'lead', lead_participant_id: '00000088-0000-4000-8001-000000000000' } };
    // A composer pick is not an address: no `addressed_to`, and the turn runs as the lead (a cloud agent here).
    expect(floorFields('fix the flaky test', [coder, reviewer], lead)).toEqual({ application_id: '00000006-0000-4000-8001-000000000000', version_id: '00000010-0000-4000-8001-000000000000', participant_id: '00000088-0000-4000-8001-000000000000', cloud_agent: true });
    expect(floorFields('fix it', [coder, reviewer], { floor: { policy: 'lead', lead_participant_id: '00000077-0000-4000-8001-000000000000' } })).toEqual({ application_id: '00000005-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', participant_id: '00000077-0000-4000-8001-000000000000' });
    // An address beats the lead.
    expect(floorFields('@Coder fix it', [coder, reviewer], lead)).toEqual({ addressed_to: ['00000077-0000-4000-8001-000000000000'], application_id: '00000005-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', participant_id: '00000077-0000-4000-8001-000000000000' });
    // A lead no longer in the thread, or the default policy: the composer's agent, as before.
    expect(floorFields('fix it', [coder, reviewer], { floor: { policy: 'lead', lead_participant_id: '00000099-0000-4000-8001-000000000000' } })).toEqual({});
    expect(floorFields('fix it', [coder, reviewer], { floor: { policy: 'addressed' } })).toEqual({});
    // A thread of one agent has no floor.
    expect(floorFields('fix it', [coder], lead)).toEqual({});
  });

  it('drops a cloud lead’s sticky modes from an unaddressed message (routedRequest)', () => {
    const base = { workspace_id: 'w', project_id: '00000001-0000-4000-8001-000000000000', conversation_id: '00000042-0000-4000-8001-000000000000', application_id: '00000005-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', prompt: 'fix it', plan_mode: true, mentions: [], skills: [] };
    const floor = floorFields('fix it', [coder, reviewer], { floor: { policy: 'lead', lead_participant_id: '00000088-0000-4000-8001-000000000000' } });
    const pinned = 'version_id' in floor ? floor.version_id : null;
    if (pinned === null) throw new Error('the lead is pinned');
    const routed = routedRequest({ ...base, ...floor, version_id: pinned });
    expect(routed).toMatchObject({ application_id: '00000006-0000-4000-8001-000000000000', cloud_agent: true, plan_mode: false });
    expect(routed).not.toHaveProperty('addressed_to');
  });
});

describe('companionParticipant', () => {
  it('marks a cloud agent’s mapping executor cloud, and a local one not at all', () => {
    const cloud = companionParticipant('00000042-0000-4000-8001-000000000000', { applicationId: '00000006-0000-4000-8001-000000000000', applicationName: 'Reviewer', versionId: '00000010-0000-4000-8001-000000000000', agentType: 'openai', cloud: true });
    expect(cloud.entity_settings).toMatchObject({ version_id: '00000010-0000-4000-8001-000000000000', executor: 'cloud' });
    expect(cloud.entity_meta).toEqual({ id: '00000006-0000-4000-8001-000000000000', name: 'Reviewer', project_id: '00000042-0000-4000-8001-000000000000' });
    const local = companionParticipant('00000042-0000-4000-8001-000000000000', { applicationId: '00000005-0000-4000-8001-000000000000', applicationName: 'Coder', versionId: '00000009-0000-4000-8001-000000000000', agentType: 'openai', cloud: false });
    expect(local.entity_settings).not.toHaveProperty('executor');
  });
});

describe('routedRequest', () => {
  const base = { workspace_id: 'w1', project_id: '00000042-0000-4000-8001-000000000000', conversation_id: '00000077-0000-4000-8001-000000000000', application_id: '00000005-0000-4000-8001-000000000000', version_id: '00000009-0000-4000-8001-000000000000', prompt: 'p', plan_mode: false, mentions: [], skills: [] };
  const grant = { grant_id: 'g', continue_step_limit: true, continue_tool_call_cap: true, hook_asks: false, remote_confirmations: false };
  const model = { name: 'gpt-test' };

  it('drops the run-to-completion grant from a routed message or a cloud agent’s turn, and the model from a cloud agent’s turn', () => {
    const routed = routedRequest({ ...base, unattended: grant, model, addressed_to: ['00000088-0000-4000-8001-000000000000', '00000077-0000-4000-8001-000000000000'], cloud_agent: true });
    expect(routed).not.toHaveProperty('unattended');
    expect(routed).not.toHaveProperty('model');
    const local = routedRequest({ ...base, unattended: grant, model, addressed_to: ['00000077-0000-4000-8001-000000000000', '00000088-0000-4000-8001-000000000000'] });
    expect(local).not.toHaveProperty('unattended');
    expect(local.model).toBe(model);
    expect(routedRequest({ ...base, unattended: grant, cloud_agent: true })).not.toHaveProperty('unattended');
  });

  it('drops plan mode and bypass from a cloud agent’s turn, and keeps them on a routed local one', () => {
    const cloud = routedRequest({ ...base, plan_mode: true, bypass_approvals: true, cloud_agent: true });
    expect(cloud.plan_mode).toBe(false);
    expect(cloud).not.toHaveProperty('bypass_approvals');
    const local = routedRequest({ ...base, plan_mode: false, bypass_approvals: true, addressed_to: ['00000077-0000-4000-8001-000000000000', '00000088-0000-4000-8001-000000000000'] });
    expect(local.bypass_approvals).toBe(true);
    expect(routedRequest({ ...base, plan_mode: true, addressed_to: ['00000077-0000-4000-8001-000000000000', '00000088-0000-4000-8001-000000000000'] }).plan_mode).toBe(true);
  });

  it('keeps a one-agent message as it was', () => {
    expect(routedRequest({ ...base, unattended: grant, model })).toEqual({ ...base, unattended: grant, model });
  });
});

describe('threadAgentsOf', () => {
  it('reads a reopened thread’s agents from its participants, a cloud one marked', () => {
    const agents = threadAgentsOf([
      { id: '70', entity_name: 'user', entity_meta: { id: '00000001-0000-4000-8001-000000000000' } },
      { id: '00000077-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000005-0000-4000-8001-000000000000', name: 'Coder' }, entity_settings: { version_id: '00000009-0000-4000-8001-000000000000' } },
      { id: '00000088-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000006-0000-4000-8001-000000000000' }, entity_settings: { version_id: '00000010-0000-4000-8001-000000000000', executor: 'cloud' }, meta: { name: 'Reviewer' } },
      // No version pin: an agent of the thread too, on its default version (#1926).
      { id: '00000099-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000007-0000-4000-8001-000000000000', name: 'Lead' } },
      // A pin this client cannot read: not an agent a turn can start on.
      { id: '100', entity_name: 'application', entity_meta: { id: '00000008-0000-4000-8001-000000000000', name: 'Broken' }, entity_settings: { version_id: 'x' } },
    ]);
    expect(agents).toEqual([
      { participantId: '00000077-0000-4000-8001-000000000000', applicationId: '00000005-0000-4000-8001-000000000000', name: 'Coder', versionId: '00000009-0000-4000-8001-000000000000', cloud: false },
      { participantId: '00000088-0000-4000-8001-000000000000', applicationId: '00000006-0000-4000-8001-000000000000', name: 'Reviewer', versionId: '00000010-0000-4000-8001-000000000000', cloud: true },
      { participantId: '00000099-0000-4000-8001-000000000000', applicationId: '00000007-0000-4000-8001-000000000000', name: 'Lead', versionId: null, cloud: false },
    ]);
    expect(threadAgentsOf(undefined)).toEqual([]);
  });
});

describe('executorFixes', () => {
  const agent = (participantId: string, cloud: boolean): ThreadAgent => ({ participantId, applicationId: `${String(participantId).padStart(8, '0')}-0000-4000-8001-000000000000`, name: `A${participantId}`, versionId: '00000001-0000-4000-8001-000000000000', cloud });
  const participants = [
    { id: '00000077-0000-4000-8001-000000000000', entity_name: 'application', entity_settings: { version_id: '00000001-0000-4000-8001-000000000000', agent_type: 'openai' } },
    { id: '00000088-0000-4000-8001-000000000000', entity_name: 'application', entity_settings: { version_id: '00000001-0000-4000-8001-000000000000', executor: 'cloud' } },
  ];

  it('rewrites a kept mapping whose executor the person changed, keeping its other settings', () => {
    expect(executorFixes(participants, [agent('00000077-0000-4000-8001-000000000000', true), agent('00000088-0000-4000-8001-000000000000', false)])).toEqual([
      { participantId: '00000077-0000-4000-8001-000000000000', settings: { version_id: '00000001-0000-4000-8001-000000000000', agent_type: 'openai', executor: 'cloud' } },
      { participantId: '00000088-0000-4000-8001-000000000000', settings: { version_id: '00000001-0000-4000-8001-000000000000' } },
    ]);
  });

  it('leaves a mapping that already says where the agent runs, and one the detail does not list', () => {
    expect(executorFixes(participants, [agent('00000077-0000-4000-8001-000000000000', false), agent('00000088-0000-4000-8001-000000000000', true), agent('00000099-0000-4000-8001-000000000000', true)])).toEqual([]);
  });
});

describe('an unpinned agent (#1926)', () => {
  const unpinned: ThreadAgent = { ...reviewer, versionId: null };

  it('starts on the unpinned lead with no version, for withVersion to resolve', () => {
    expect(floorFields('fix it', [coder, unpinned], { floor: { policy: 'lead', lead_participant_id: '00000088-0000-4000-8001-000000000000' } })).toEqual({
      application_id: '00000006-0000-4000-8001-000000000000',
      version_id: null,
      participant_id: '00000088-0000-4000-8001-000000000000',
      cloud_agent: true,
    });
  });

  it('reads the default version as the host does: meta.default_version_id, base, first (not is_default)', () => {
    expect(defaultVersionOf({ meta: { default_version_id: '00000003-0000-4000-8001-000000000000' }, versions: [{ id: '00000003-0000-4000-8001-000000000000', name: 'base' }, { id: '00000004-0000-4000-8001-000000000000', name: 'v2', is_default: true }] })).toBe('00000003-0000-4000-8001-000000000000');
    expect(defaultVersionOf({ meta: { default_version_id: '00000005-0000-4000-8001-000000000000' }, versions: [{ id: '00000003-0000-4000-8001-000000000000', name: 'base' }, { id: '00000005-0000-4000-8001-000000000000', name: 'v5' }] })).toBe('00000005-0000-4000-8001-000000000000');
    expect(defaultVersionOf({ versions: [{ id: '00000002-0000-4000-8001-000000000000', name: 'draft' }, { id: '00000003-0000-4000-8001-000000000000', name: 'base' }] })).toBe('00000003-0000-4000-8001-000000000000');
    expect(defaultVersionOf({ versions: [{ id: '00000007-0000-4000-8001-000000000000', name: 'x' }] })).toBe('00000007-0000-4000-8001-000000000000');
    expect(defaultVersionOf({ versions: [] })).toBeUndefined();
    expect(defaultVersionOf(undefined)).toBeUndefined();
  });
});

describe('cloudLeadOf (#1929)', () => {
  const lead = (id: string) => ({ floor: { policy: 'lead', lead_participant_id: id } });

  it('names a cloud lead, and a local agent to address instead', () => {
    expect(cloudLeadOf({ agents: [coder, reviewer], meta: lead('00000088-0000-4000-8001-000000000000') })).toEqual({ lead: reviewer, local: coder });
    expect(cloudLeadOf({ agents: [reviewer, { ...reviewer, participantId: '00000099-0000-4000-8001-000000000000', cloud: true }], meta: lead('00000088-0000-4000-8001-000000000000') })).toEqual({ lead: reviewer, local: undefined });
  });

  it('says nothing for a local lead, no lead, one agent or an unread thread', () => {
    expect(cloudLeadOf({ agents: [coder, reviewer], meta: lead('00000077-0000-4000-8001-000000000000') })).toBeUndefined();
    expect(cloudLeadOf({ agents: [coder, reviewer], meta: { floor: { policy: 'addressed' } } })).toBeUndefined();
    expect(cloudLeadOf({ agents: [reviewer], meta: lead('00000088-0000-4000-8001-000000000000') })).toBeUndefined();
    expect(cloudLeadOf(undefined)).toBeUndefined();
  });
});

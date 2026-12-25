/**
 * Issue 3049: a fresh team conversation whose floor has a lead showed
 * "To: <lead> (lead)" but sent the message as a model chat with no
 * participant, and Main answered `agent_target_required`. With nothing
 * picked, the send's target is the lead, so the start is the lead's agent
 * turn and "To:" names the agent the send names.
 */
import { describe, expect, it } from 'vitest';

import { conversationApi } from '@/entities/conversation';

import { floorTarget } from '../ChatBoxFloorTarget';
import { leadParticipantOf, resolvedTarget, targetForAddressed } from './useChatBoxSend.floor';
import { resolveStartContract } from './useChatBoxSend.helpers';
import { targetParticipant } from './useResolvedTarget';

const coordinator = { id: '00000041-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000007-0000-4000-8001-000000000000', name: 'Dev Coordinator' } };
const reviewer = { id: '00000042-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000008-0000-4000-8001-000000000000', name: 'Reviewer' } };
const model = { id: '43', entity_name: 'dummy', entity_meta: {} };
const person = { id: '00000044-0000-4000-8001-000000000000', entity_name: 'user', entity_meta: { id: '00000001-0000-4000-8001-000000000000' } };
const participants = [coordinator, reviewer, person, model];
const leadMeta = { floor: { policy: 'lead', lead_participant_id: '00000041-0000-4000-8001-000000000000' } };
const agents = [
  { participantId: '00000041-0000-4000-8001-000000000000', name: 'Dev Coordinator' },
  { participantId: '00000042-0000-4000-8001-000000000000', name: 'Reviewer' },
];

describe('the send target under a lead', () => {
  it('is the lead when nothing is picked, as "To:" says', () => {
    const target = resolvedTarget(targetParticipant(undefined, participants, leadMeta));
    expect(target.participant).toBe(coordinator);
    expect(target.participantId).toBe('00000041-0000-4000-8001-000000000000');
    expect(resolveStartContract(target.participant)).toBe(conversationApi.contracts.application);
    expect(floorTarget({ agents, meta: leadMeta, target })?.agent.participantId).toBe(target.participantId);
  });

  it('is the lead over the sticky agent, which Main would overrule', () => {
    expect(targetParticipant(undefined, participants, leadMeta, '00000042-0000-4000-8001-000000000000')).toBe(coordinator);
  });

  it('routes explicit Switch to model (null) to the dummy model over floor lead and sticky agent', () => {
    expect(targetParticipant(null, participants, leadMeta, '00000042-0000-4000-8001-000000000000')).toBe(model);
  });

  it('keeps a pick', () => {
    expect(targetParticipant(reviewer, participants, leadMeta)).toBe(reviewer);
    expect(targetParticipant(model, participants, leadMeta)).toBe(model);
  });

  it('is unresolved under `addressed` with nothing picked: "To:" asks to pick and Main refuses', () => {
    const target = resolvedTarget(targetParticipant(undefined, participants, {}));
    expect(target.participant).toBeUndefined();
    expect(floorTarget({ agents, meta: {}, target })).toBeUndefined();
  });

  it('ignores a lead that is no longer an agent of the conversation', () => {
    const gone = { floor: { policy: 'lead', lead_participant_id: '00000099-0000-4000-8001-000000000000' } };
    expect(leadParticipantOf(gone, participants)).toBeUndefined();
    expect(leadParticipantOf({ floor: { policy: 'lead', lead_participant_id: '00000044-0000-4000-8001-000000000000' } }, participants)).toBeUndefined();
  });
});

// Issue 3537: a "+"-menu pick reaches the target as the chat box's normalised row (`entityName`). Read as no agent, it
// sent the next message to the agent the history last addressed instead of the one just picked.
describe('targetParticipant with a normalised pick (issue 3537)', () => {
  it('sends to the picked agent, not to the one the history last addressed', () => {
    const agentA = { id: '00000021-0000-4000-8001-000000000000', entity_name: 'application' };
    const created = { id: '00000022-0000-4000-8001-000000000000', entity_name: 'application' };
    const pick = { id: '00000022-0000-4000-8001-000000000000', entityName: 'application' };
    expect(targetParticipant(pick, [agentA, created], undefined, '00000021-0000-4000-8001-000000000000')).toBe(pick);
  });
});

/** Who answers a message, one row per combination (#3931, #4036): the table of the chat docs, "Who answers". */
describe('who answers: mention, pick, lead, one agent, Orchestrator, model', () => {
  const { application, orchestrator, adhoc } = conversationApi.contracts;
  const all = participants;
  const single = [coordinator, person, model];
  const none = [person, model];
  it.each<[string, { pick?: unknown; in: readonly unknown[]; meta?: unknown; sticky?: string; addressed?: readonly string[]; orchestratorOn: boolean }, unknown, string]>([
    ['a mentioned agent answers over the picked one', { pick: coordinator, in: all, addressed: ['00000042-0000-4000-8001-000000000000'], orchestratorOn: true }, reviewer, application],
    ['a mentioned agent answers over the lead', { in: all, meta: leadMeta, addressed: ['00000042-0000-4000-8001-000000000000'], orchestratorOn: false }, reviewer, application],
    ['a mentioned agent answers after a switch to the model', { pick: null, in: all, addressed: ['00000042-0000-4000-8001-000000000000'], orchestratorOn: true }, reviewer, application],
    ['the picked agent answers with the Orchestrator on', { pick: reviewer, in: all, orchestratorOn: true }, reviewer, application],
    ['the picked agent answers over the lead', { pick: reviewer, in: all, meta: leadMeta, orchestratorOn: true }, reviewer, application],
    ['the lead answers when nothing is picked', { in: all, meta: leadMeta, sticky: '00000042-0000-4000-8001-000000000000', orchestratorOn: true }, coordinator, application],
    ['the only agent answers itself, not the Orchestrator', { in: single, orchestratorOn: true }, coordinator, application],
    ['the agent last addressed answers', { in: all, sticky: '00000042-0000-4000-8001-000000000000', orchestratorOn: true }, reviewer, application],
    ['the Orchestrator answers after a switch to the model', { pick: null, in: single, orchestratorOn: true }, model, orchestrator],
    ['the plain model answers with the Orchestrator off', { pick: null, in: single, orchestratorOn: false }, model, adhoc],
    ['the Orchestrator answers with no agent', { in: none, orchestratorOn: true }, undefined, orchestrator],
    ['the plain model answers with no agent and no Orchestrator', { in: none, orchestratorOn: false }, undefined, adhoc],
  ])('%s', (_name, input, answers, contract) => {
    const composerTarget = resolvedTarget(targetParticipant(input.pick, input.in, input.meta, input.sticky));
    const target = targetForAddressed(composerTarget, input.in, input.addressed ?? []);
    if (answers !== undefined) expect(target.participant).toBe(answers);
    expect(resolveStartContract(target.participant, input.orchestratorOn)).toBe(contract);
  });
});

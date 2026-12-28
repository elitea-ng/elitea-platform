import { describe, expect, it } from 'vitest';

import { asWireParticipant, restoredActiveParticipant } from './activeParticipantRestore';

const agentA = { id: '00000021-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000005-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000' } };
const created = { id: '00000022-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000009-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000' } };

// Issue 3537: after "+" > Create Agent in a chat where agent A answered, the page's restore ran on a participant list
// that did not hold the new row yet and cleared the pick, so "To:" fell back to agent A.
describe('restoredActiveParticipant', () => {
  it('keeps a fresh pick the participant list does not hold yet', () => {
    const pick = { id: '00000022-0000-4000-8001-000000000000', entityName: 'application' };
    expect(restoredActiveParticipant([agentA], '00000022-0000-4000-8001-000000000000', pick)).toBe(pick);
  });

  it('restores the stored participant from the list once it is there', () => {
    expect(restoredActiveParticipant([agentA, created], '00000022-0000-4000-8001-000000000000', undefined)).toBe(created);
  });

  it('drops a listed pick once a refetch no longer holds it (removed elsewhere)', () => {
    expect(restoredActiveParticipant([agentA], '00000022-0000-4000-8001-000000000000', created)).toBeUndefined();
  });

  it('drops a pick that is not the stored one', () => {
    expect(restoredActiveParticipant([agentA], '00000022-0000-4000-8001-000000000000', agentA)).toBeUndefined();
  });

  it('restores nothing when nothing was stored', () => {
    expect(restoredActiveParticipant([agentA], '', agentA)).toBeUndefined();
  });
});

describe('asWireParticipant', () => {
  it('swaps a normalised pick for the conversation row', () => {
    expect(asWireParticipant([agentA, created], { id: '00000022-0000-4000-8001-000000000000', entityName: 'application' })).toBe(created);
  });

  it('keeps a wire row as given, so a version switch keeps its new settings', () => {
    const switched = { ...created, entity_settings: { version_id: '00000040-0000-4000-8001-000000000000' } };
    expect(asWireParticipant([agentA, created], switched)).toBe(switched);
  });

  it('keeps null, the explicit model pick', () => {
    expect(asWireParticipant([agentA], null)).toBeNull();
  });
});

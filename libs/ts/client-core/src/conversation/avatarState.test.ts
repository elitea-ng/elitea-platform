import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { AGENT_STATE } from '../stream/frameTypes';
import {
  ONE_SHOT_MS,
  activeAnimatedParticipant,
  applyAgentStateFrame,
  avatarMotion,
  motionAllowed,
  newestSince,
  nextChangeAt,
  settleAvatarStates,
  shownState,
  type AvatarStates,
} from './avatarState';
import { MOTION_SPEC } from './motionSpec';

/** The id of test participant `n`. */
const pid = (n: number): string => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`;

const frame = (participant_id: unknown, state: unknown) => ({ type: 'agent_state', participant_id, state });
const motion = { reducedMotion: false };

describe('applyAgentStateFrame', () => {
  it('records a state and when it began', () => {
    const states = applyAgentStateFrame({}, frame(pid(7), 'thinking'), 100);
    assert.deepEqual(states, { [pid(7)]: { state: 'thinking', since: 100 } });
  });

  it('keeps the same object for a repeat, another frame type or a malformed frame', () => {
    const states = applyAgentStateFrame({}, frame(pid(7), 'thinking'), 100);
    assert.equal(applyAgentStateFrame(states, frame(pid(7), 'thinking'), 200), states);
    assert.equal(applyAgentStateFrame(states, { type: 'agent_llm_chunk', participant_id: pid(7), state: 'speaking' }, 200), states);
    for (const bad of [frame('', 'speaking'), frame(7, 'speaking'), frame(0, 'speaking'), frame(pid(7), 'dancing'), frame(1.5, 'speaking')]) {
      assert.equal(applyAgentStateFrame(states, bad, 200), states);
    }
  });

  it('walks a turn: thinking, working, speaking, success', () => {
    let states: AvatarStates = {};
    for (const [at, state] of [[0, 'thinking'], [10, 'working'], [20, 'speaking'], [30, 'success']] as const) {
      states = applyAgentStateFrame(states, frame(pid(7), state), at);
    }
    assert.deepEqual(states[pid(7)], { state: 'success', since: 30 });
  });
});

describe('applyAgentStateFrame activity (ADR-0061 decision 4a)', () => {
  const withActivity = (state: string, activity: unknown) => ({ type: 'agent_state', participant_id: pid(7), state, activity });

  it('keeps the activity next to the state, and a frame without one clears it', () => {
    let states = applyAgentStateFrame({}, withActivity('working', { tool: 'run_command', tool_kind: 'code_execution', program: 'cargo' }), 10);
    assert.deepEqual(states[pid(7)], { state: 'working', since: 10, activity: { tool: 'run_command', tool_kind: 'code_execution', program: 'cargo' } });
    states = applyAgentStateFrame(states, frame(pid(7), 'thinking'), 20);
    assert.deepEqual(states[pid(7)], { state: 'thinking', since: 20 });
  });

  it('another tool under the same state changes the activity, not since; the same one is a repeat', () => {
    const first = applyAgentStateFrame({}, withActivity('working', { tool: 'read_file' }), 10);
    assert.equal(applyAgentStateFrame(first, withActivity('working', { tool: 'read_file' }), 20), first);
    const second = applyAgentStateFrame(first, withActivity('working', { tool: 'grep' }), 20);
    assert.deepEqual(second[pid(7)], { state: 'working', since: 10, activity: { tool: 'grep' } });
  });

  it('drops malformed activity fields and never keeps a name outside the sanitised set', () => {
    const states = applyAgentStateFrame({}, withActivity('working', { tool: 'rm -rf /', waiting_on: 'cat', handoff_to: [0, '', 9, pid(9)], extra: 1 }), 10);
    assert.deepEqual(states[pid(7)], { state: 'working', since: 10, activity: { handoff_to: [pid(9)] } });
    const bare = applyAgentStateFrame({}, withActivity('working', 'nope'), 10);
    assert.deepEqual(bare[pid(7)], { state: 'working', since: 10 });
  });
});

describe('shownState', () => {
  it('an unknown participant is idle', () => {
    assert.equal(shownState(undefined, 0), AGENT_STATE.Idle);
  });

  it('success and error show for ONE_SHOT_MS, then idle', () => {
    for (const state of [AGENT_STATE.Success, AGENT_STATE.Error]) {
      assert.equal(shownState({ state, since: 0 }, ONE_SHOT_MS - 1), state);
      assert.equal(shownState({ state, since: 0 }, ONE_SHOT_MS), AGENT_STATE.Idle);
    }
  });

  it('a lasting state does not expire', () => {
    assert.equal(shownState({ state: AGENT_STATE.Waiting, since: 0 }, 10 * ONE_SHOT_MS), AGENT_STATE.Waiting);
  });
});

describe('nextChangeAt', () => {
  it('is the earliest one-shot end still ahead', () => {
    const states: AvatarStates = { [pid(1)]: { state: 'success', since: 100 }, [pid(2)]: { state: 'error', since: 50 }, [pid(3)]: { state: 'speaking', since: 0 } };
    assert.equal(nextChangeAt(states, 60), 50 + ONE_SHOT_MS);
    assert.equal(nextChangeAt(states, 50 + ONE_SHOT_MS), 100 + ONE_SHOT_MS);
    assert.equal(nextChangeAt(states, 100 + ONE_SHOT_MS), undefined);
  });
});

describe('activeAnimatedParticipant', () => {
  it('is the participant whose animated state began last', () => {
    const states: AvatarStates = { [pid(1)]: { state: 'speaking', since: 10 }, [pid(2)]: { state: 'working', since: 20 } };
    assert.equal(activeAnimatedParticipant(states, 30), pid(2));
  });

  it('skips an idle participant and an expired one-shot', () => {
    const states: AvatarStates = { [pid(1)]: { state: 'speaking', since: 10 }, [pid(2)]: { state: 'success', since: 20 }, [pid(3)]: { state: 'idle', since: 30 } };
    assert.equal(activeAnimatedParticipant(states, 25), pid(2));
    assert.equal(activeAnimatedParticipant(states, 20 + ONE_SHOT_MS), pid(1));
    assert.equal(activeAnimatedParticipant({ [pid(3)]: { state: 'idle', since: 0 } }, 0), undefined);
  });
});

describe('settleAvatarStates', () => {
  it('ends every looping state with the final one and keeps waiting and one-shots', () => {
    const states: AvatarStates = { [pid(1)]: { state: 'speaking', since: 10 }, [pid(2)]: { state: 'waiting', since: 11 }, [pid(3)]: { state: 'success', since: 12 }, [pid(4)]: { state: 'working', since: 13 } };
    assert.deepEqual(settleAvatarStates(states, 'success', 50), {
      [pid(1)]: { state: 'success', since: 50 }, [pid(2)]: { state: 'waiting', since: 11 }, [pid(3)]: { state: 'success', since: 12 }, [pid(4)]: { state: 'success', since: 50 },
    });
    const quiet: AvatarStates = { [pid(2)]: { state: 'waiting', since: 11 }, [pid(5)]: { state: 'idle', since: 1 } };
    assert.equal(settleAvatarStates(quiet, 'idle', 50), quiet);
  });

  it('a wait on another agent ends with the run; a wait on a person stays', () => {
    const states: AvatarStates = {
      [pid(1)]: { state: 'waiting', since: 10, activity: { waiting_on: 'agent', peer_participant_id: pid(2) } },
      [pid(2)]: { state: 'waiting', since: 11, activity: { waiting_on: 'person' } },
    };
    assert.deepEqual(settleAvatarStates(states, 'idle', 50), { [pid(1)]: { state: 'idle', since: 50 }, [pid(2)]: states[pid(2)] });
  });

  it('newestSince is the latest change, 0 for none', () => {
    assert.equal(newestSince({ [pid(1)]: { state: 'speaking', since: 10 }, [pid(2)]: { state: 'idle', since: 30 } }), 30);
    assert.equal(newestSince({}), 0);
  });
});

describe('avatarMotion', () => {
  const states: AvatarStates = { [pid(1)]: { state: 'speaking', since: 10 }, [pid(2)]: { state: 'thinking', since: 20 } };

  it('only the active participant newest message moves', () => {
    assert.equal(avatarMotion({ participantId: pid(2), newest: true }, states, 30, motion), 'thinking');
    assert.equal(avatarMotion({ participantId: pid(2), newest: false }, states, 30, motion), 'still');
    assert.equal(avatarMotion({ participantId: pid(1), newest: true }, states, 30, motion), 'still');
    assert.equal(avatarMotion({ participantId: undefined, newest: true }, states, 30, motion), 'still');
  });

  it('reduced motion and data-saver show the still', () => {
    assert.equal(avatarMotion({ participantId: pid(2), newest: true }, states, 30, { reducedMotion: true }), 'still');
    assert.equal(avatarMotion({ participantId: pid(2), newest: true }, states, 30, { reducedMotion: false, dataSaver: true }), 'still');
    assert.equal(motionAllowed({ reducedMotion: false, dataSaver: false }), true);
  });
});

describe('MOTION_SPEC', () => {
  it('has a motion for every state; only success and error are one-shots with a badge', () => {
    for (const state of Object.values(AGENT_STATE)) {
      const spec = MOTION_SPEC[state];
      assert.ok(spec.durationMs > 0, state);
      const oneShot = state === AGENT_STATE.Success || state === AGENT_STATE.Error;
      assert.equal(spec.loop, !oneShot, state);
      assert.equal(spec.badge !== undefined, oneShot, state);
      assert.ok(spec.durationMs <= ONE_SHOT_MS || spec.loop, state);
    }
  });
});

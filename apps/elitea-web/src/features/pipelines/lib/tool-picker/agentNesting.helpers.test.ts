import { describe, expect, it } from 'vitest';

import {
  AGENT_HOST_TIER,
  NESTING_REASON,
  PIPELINE_HOST_TIER,
  SWARM_REASON,
  getAgentDisabledReason,
  getNestingDisabledReason,
  wouldExceedAgentNestingDepth,
} from './agentNesting.helpers';

describe('agentNesting.helpers (EL-7085)', () => {
  it('computes nesting depth exceedance at boundary (limit vs limit + 1)', () => {
    // Issue 3542: a pipeline root is tier 1, like an agent's, so with 6 tiers a 5-tier subtree fits and a 6-tier one does not.
    expect(PIPELINE_HOST_TIER).toBe(1);
    expect(wouldExceedAgentNestingDepth(5, 6, PIPELINE_HOST_TIER)).toBe(false);
    expect(wouldExceedAgentNestingDepth(6, 6, PIPELINE_HOST_TIER)).toBe(true);
    expect(wouldExceedAgentNestingDepth(5, 6, AGENT_HOST_TIER)).toBe(false);
    expect(wouldExceedAgentNestingDepth(6, 6, AGENT_HOST_TIER)).toBe(true);
  });

  it('returns false when backend tier metadata is absent', () => {
    expect(wouldExceedAgentNestingDepth(undefined, 6, PIPELINE_HOST_TIER)).toBe(false);
    expect(wouldExceedAgentNestingDepth(2, undefined, PIPELINE_HOST_TIER)).toBe(false);
  });

  it('explains why an over-nested agent is disabled', () => {
    const reason = getNestingDisabledReason(
      { name: 'DeepAgent', agent_subtree_tiers: 6, max_agent_nesting_tiers: 6 },
      PIPELINE_HOST_TIER,
    );
    expect(reason).toBe(NESTING_REASON('DeepAgent', 6));

    expect(
      getNestingDisabledReason(
        { name: 'ShallowAgent', agent_subtree_tiers: 5, max_agent_nesting_tiers: 6 },
        PIPELINE_HOST_TIER,
      ),
    ).toBe('');
  });

  it('prioritizes Swarm Mode reason before nesting depth', () => {
    const reason = getAgentDisabledReason(
      {
        name: 'SwarmAndDeep',
        has_swarm: true,
        agent_subtree_tiers: 6,
        max_agent_nesting_tiers: 6,
      },
      PIPELINE_HOST_TIER,
    );
    expect(reason).toBe(SWARM_REASON('SwarmAndDeep'));
  });

  it('returns empty string when agent can be added', () => {
    expect(
      getAgentDisabledReason(
        { name: 'ReadyAgent', has_swarm: false, agent_subtree_tiers: 1, max_agent_nesting_tiers: 6 },
        PIPELINE_HOST_TIER,
      ),
    ).toBe('');
  });
});

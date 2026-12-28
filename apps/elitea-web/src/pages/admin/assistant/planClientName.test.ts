import { describe, expect, it } from 'vitest';

import { planClientName } from '../agentPlanCopy';

describe('the name of who made a plan', () => {
  it('names the console assistant by its own name', () => {
    expect(planClientName({ client: 'console_assistant', via: 'assistant' })).toBe('Console assistant');
  });

  it('shows a registered client as it is registered', () => {
    expect(planClientName({ client: 'Claude Code', via: 'mcp' })).toBe('Claude Code');
  });
});

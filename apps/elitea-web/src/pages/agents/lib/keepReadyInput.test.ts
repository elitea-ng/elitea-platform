import { describe, expect, it } from 'vitest';

import { agentInputLimit } from './keepReadyInput';

const MODEL = { name: 'm', context_window: 128_000, max_output_tokens: 16_000 };

describe('agentInputLimit', () => {
  it('measures against the output the agent selects, as the worker does (not 125,696)', () => {
    expect(agentInputLimit(MODEL, 16_000, {})).toBe(110_720);
  });

  it('is the automatic number when the agent selects no output', () => {
    expect(agentInputLimit(MODEL, undefined, {})).toBe(125_696);
    expect(agentInputLimit(MODEL, -1, {})).toBe(125_696);
  });

  it('follows the author context settings', () => {
    expect(agentInputLimit({ ...MODEL, context_window: 1_000_000, max_output_tokens: 128_000 }, undefined, { budget_mode: 'full' })).toBe(990_784);
    expect(agentInputLimit(MODEL, undefined, { max_context_tokens: 50_000 })).toBe(47_952);
  });

  it('keeps the input ceiling of the model', () => {
    expect(agentInputLimit({ ...MODEL, max_input_tokens: 64_000 }, undefined, {})).toBe(64_000);
  });

  it('knows no limit for an unknown model or one the worker refuses', () => {
    expect(agentInputLimit(undefined, 16_000, {})).toBeUndefined();
    expect(agentInputLimit(MODEL, 20_000, {})).toBeUndefined();
  });
});

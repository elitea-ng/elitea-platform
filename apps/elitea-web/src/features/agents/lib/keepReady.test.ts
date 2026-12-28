import { describe, expect, it } from 'vitest';

import { keepReadyBudget, keepReadyOverflow, toolkitKeepReadyTokens } from './keepReady';

const schemas = {
  github: { properties: { selected_tools: { definition_tokens: { a: 100, b: 250, c: 50 } } } },
  plain: { properties: { selected_tools: {} } },
} as never;

describe('toolkitKeepReadyTokens', () => {
  it('adds up the server numbers of the tools the agent uses', () => {
    expect(toolkitKeepReadyTokens(schemas, 'github', ['a', 'c'])).toBe(150);
  });

  it('counts every tool of the type when none is chosen', () => {
    expect(toolkitKeepReadyTokens(schemas, 'github', [])).toBe(400);
    expect(toolkitKeepReadyTokens(schemas, 'github', undefined)).toBe(400);
  });

  it('gives no number when the catalogue has none for the type', () => {
    expect(toolkitKeepReadyTokens(schemas, 'plain', ['a'])).toBeUndefined();
    expect(toolkitKeepReadyTokens(schemas, 'unknown', ['a'])).toBeUndefined();
    expect(toolkitKeepReadyTokens(undefined, 'github', ['a'])).toBeUndefined();
  });
});

describe('keepReadyBudget', () => {
  it('is a fifth of what the model can read, and unknown when the model is unknown', () => {
    expect(keepReadyBudget(10_000)).toBe(2_000);
    expect(keepReadyBudget(undefined)).toBeUndefined();
    expect(keepReadyBudget(0)).toBeUndefined();
  });
});

describe('keepReadyOverflow', () => {
  const items = [
    { key: 'first', tokens: 1_500 },
    { key: 'second', tokens: 1_000 },
    { key: 'third', tokens: 10 },
  ];

  it('leaves out the first that does not fit and everything after it, as the worker does', () => {
    expect([...keepReadyOverflow(items, 2_000)]).toEqual(['second', 'third']);
  });

  it('leaves nothing out when all fit or the model is unknown', () => {
    expect(keepReadyOverflow(items, 5_000).size).toBe(0);
    expect(keepReadyOverflow(items, undefined).size).toBe(0);
  });
});

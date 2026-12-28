import { describe, expect, it } from 'vitest';

import { keepReadyBudget, keepReadyOverflow, toolkitKeepReadySize } from './keepReady';

const schemas = {
  github: { properties: { selected_tools: { definition_tokens: { a: 100, b: 250, c: 50 } } } },
  plain: { properties: { selected_tools: {} } },
} as never;

describe('toolkitKeepReadySize', () => {
  it('adds up the server numbers of the tools the agent uses', () => {
    expect(toolkitKeepReadySize(schemas, 'github', ['a', 'c'])).toEqual({ tokens: 150, unknown: false });
  });

  it('counts every tool of the type when none is chosen', () => {
    expect(toolkitKeepReadySize(schemas, 'github', [])).toEqual({ tokens: 400, unknown: false });
    expect(toolkitKeepReadySize(schemas, 'github', undefined)).toEqual({ tokens: 400, unknown: false });
  });

  it('is unknown, not zero, when the catalogue has no numbers for the type or for a tool', () => {
    expect(toolkitKeepReadySize(schemas, 'plain', ['a']).unknown).toBe(true);
    expect(toolkitKeepReadySize(schemas, 'unknown', ['a']).unknown).toBe(true);
    expect(toolkitKeepReadySize(undefined, 'github', ['a']).unknown).toBe(true);
    expect(toolkitKeepReadySize(schemas, 'github', ['a', 'found-late'])).toEqual({ tokens: 100, unknown: true });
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
    expect([...keepReadyOverflow(items, 2_000).overflow]).toEqual(['second', 'third']);
  });

  it('leaves nothing out when all fit or the model is unknown', () => {
    expect(keepReadyOverflow(items, 5_000).overflow.size).toBe(0);
    expect(keepReadyOverflow(items, undefined).overflow.size).toBe(0);
  });

  it('does not claim that entries after one of unknown size fit', () => {
    const result = keepReadyOverflow([{ key: 'a', tokens: 100 }, { key: 'remote', tokens: undefined }, { key: 'b', tokens: 100 }], 5_000);
    expect(result.overflow.size).toBe(0);
    expect([...result.uncertain]).toEqual(['b']);
  });
});

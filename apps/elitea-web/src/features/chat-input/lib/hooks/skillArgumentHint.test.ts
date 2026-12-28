import { describe, expect, it } from 'vitest';

import { skillArgumentHint } from './skillArgumentHint';

describe('skillArgumentHint (#4501)', () => {
  const items = [
    { name: 'review', skillId: '00000001-0000-4000-8001-000000000000', isToolkit: false as const, isProject: true, argumentHint: '[file] [focus]' },
    { name: 'plain', skillId: '00000002-0000-4000-8001-000000000000', isToolkit: false as const, isProject: true },
  ];

  it('gives the hint of a skill the text ends with, until an argument is typed', () => {
    expect(skillArgumentHint('~review ', items)).toBe('[file] [focus]');
    expect(skillArgumentHint('~review', items)).toBe('[file] [focus]');
    expect(skillArgumentHint('please ~review  ', items)).toBe('[file] [focus]');
    expect(skillArgumentHint('~review src/a.ts', items)).toBeUndefined();
    expect(skillArgumentHint('~review \nmore', items)).toBeUndefined();
  });

  it('gives nothing for a skill without a hint, an unknown name, or no token', () => {
    expect(skillArgumentHint('~plain ', items)).toBeUndefined();
    expect(skillArgumentHint('~nobody ', items)).toBeUndefined();
    expect(skillArgumentHint('review ', items)).toBeUndefined();
    expect(skillArgumentHint('', items)).toBeUndefined();
  });
});

import { closeOpenMarks, splitBlocks } from '@/features/markdown/growingText';

describe('closeOpenMarks', () => {
  it.each([
    ['A **bold', 'A **bold**'],
    ['A **bold**', 'A **bold**'],
    ['A **', 'A '],
    ['Run `npm', 'Run `npm`'],
    ['An *open', 'An *open*'],
    ['2 * 3', '2 * 3'],
    ['See [the list](https://a.exam', 'See the list'],
    ['See [the li', 'See the li'],
    ['One\n- two\n-', 'One\n- two\n'],
    ['One\n\n1.', 'One\n\n'],
    ['Title\n---', 'Title\n'],
    ['Text\n\n| a | b |', 'Text\n'],
    ['Text\n\n| a | b |\n|---|---|\n| 1', 'Text\n\n| a | b |\n|---|---|\n| 1'],
    ['```py\nx = "**"', '```py\nx = "**"'],
    ['```py\nx\n``', '```py\nx'],
  ])('%j is drawn as %j', (source, want) => {
    expect(closeOpenMarks(source)).toBe(want);
  });
});

describe('splitBlocks', () => {
  const parts = (text: string) => splitBlocks(text).length;
  it('cuts at a blank line, and loses nothing', () => {
    const text = '# One\n\nTwo\nlines\n\n- a\n\n- b\n\n  more\n\nThree\n\n```\nx\n\ny\n```\n\nFour';
    expect(splitBlocks(text).join('')).toBe(text);
    expect(parts(text)).toBe(5);
  });
  it('keeps code, lists and texts with link definitions together', () => {
    expect(parts('```\na\n\nb')).toBe(1);
    expect(parts('1. a\n\n2. b')).toBe(1);
    expect(parts('See [a].\n\nText\n\n[a]: https://a.example')).toBe(1);
  });
});

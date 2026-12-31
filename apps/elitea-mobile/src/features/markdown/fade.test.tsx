import { act, render, screen } from '@testing-library/react-native';
import { StyleSheet, type TextStyle } from 'react-native';

import { nextBirths } from '@/features/markdown/fade';
import { Markdown } from '@/features/markdown/Markdown';
import { parseColor } from '@/theme/color';

const opacityOf = (text: string) => parseColor((StyleSheet.flatten(screen.getByText(text).props.style) as TextStyle).color)!.a;

describe('nextBirths', () => {
  it('dates new characters, forgets old ones and follows a shorter text', () => {
    const one = nextBirths([], 5, 1000);
    const two = nextBirths(one, 9, 1100);
    expect(two).toEqual([
      { from: 0, to: 5, at: 1000 },
      { from: 5, to: 9, at: 1100 },
    ]);
    expect(nextBirths(two, 12, 5000)).toEqual([{ from: 9, to: 12, at: 5000 }]);
    expect(nextBirths(two, 7, 1100).at(-1)?.to).toBe(7);
  });
});

describe('a growing answer', () => {
  beforeEach(() => jest.useFakeTimers());
  afterEach(() => jest.useRealTimers());
  const run = (ms: number) =>
    act(async () => {
      jest.advanceTimersByTime(ms);
    });

  it('fades its words in, and ends as plain text', async () => {
    await render(<Markdown value="Hello " streaming />);
    await run(200);
    const early = opacityOf('Hello');
    expect(early).toBeGreaterThanOrEqual(0);
    expect(early).toBeLessThan(1);
    await run(1000);
    expect(opacityOf('Hello')).toBe(1);
  });

  it.each(['Some **bold** and `code`.', '```js\nlet x = 1;\n```', '- one\n- two\n\n| a | b |\n|---|---|\n| 1 | 2 |'])('ends the same as a stored answer: %j', async (value) => {
    const texts = () => {
      const all: string[] = [];
      const walk = (n: unknown): void => {
        if (typeof n === 'string') all.push(n);
        else if (Array.isArray(n)) n.forEach(walk);
        else if (n) walk((n as { children: unknown }).children);
      };
      walk(screen.toJSON());
      return all.join('');
    };
    const view = await render(<Markdown value={value} />);
    const stored = texts();
    await view.unmount();
    const growing = await render(<Markdown value={value} streaming />);
    await run(300);
    await growing.rerender(<Markdown value={value} />);
    await run(1500);
    expect(texts()).toBe(stored);
  });
});

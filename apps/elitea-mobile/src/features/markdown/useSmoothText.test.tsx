import { act, renderHook } from '@testing-library/react-native';

import { firstReveal, nextReveal, REVEAL_STEP_MS, useSmoothText, type Reveal } from '@/features/markdown/useSmoothText';

const ANSWER = 'A Kubernetes cluster is a group of computers that work together as one system to run and manage applications. '.repeat(4).trim();

/** The lengths on screen while `arrived(step)` characters of the answer are there. */
function play(arrived: (step: number) => number, steps: number, done = false): number[] {
  let state: Reveal = firstReveal('', true);
  const lengths: number[] = [];
  for (let i = 1; i <= steps; i += 1) {
    state = nextReveal(state, ANSWER.slice(0, arrived(i)), i * REVEAL_STEP_MS, done);
    lengths.push(state.text.length);
  }
  return lengths;
}

describe('nextReveal', () => {
  it('shows whole words only', () => {
    for (const length of play(() => ANSWER.length, 40)) if (length > 0 && length < ANSWER.length) expect(ANSWER[length]).toBe(' ');
  });

  it('turns blocks into a flow: a block of 80 characters never comes in one step', () => {
    const lengths = play((i) => Math.floor(i / 10) * 80, 60);
    const steps = lengths.slice(1).map((length, i) => length - lengths[i]);
    expect(Math.max(...steps)).toBeLessThan(25);
    expect(lengths.at(-1)).toBeGreaterThan(300);
  });

  it('holds half a word, but not for long', () => {
    const half = ANSWER.indexOf('Kubernetes') + 4;
    const lengths = play(() => half, 30);
    expect(lengths[5]).toBe(1);
    expect(lengths.at(-1)).toBe(half);
  });

  it('flows out quickly once the answer is complete', () => {
    expect(play(() => ANSWER.length, 15, true).at(-1)).toBe(ANSWER.length);
  });

  it('never cuts an emoji in two', () => {
    const text = '🙂'.repeat(60);
    let state = firstReveal('', true);
    for (let i = 1; i < 90; i += 1) {
      state = nextReveal(state, text, i * REVEAL_STEP_MS, false);
      expect(state.text.length % 2).toBe(0);
    }
    expect(state.text).toBe(text);
  });
});

describe('useSmoothText', () => {
  beforeEach(() => jest.useFakeTimers());
  afterEach(() => jest.useRealTimers());
  const run = (ms: number) =>
    act(async () => {
      jest.advanceTimersByTime(ms);
    });

  it('keeps moving while text arrives, and the end of a finished answer flows out', async () => {
    const { result, rerender } = await renderHook((props: { value: string; streaming: boolean }) => useSmoothText(props.value, { streaming: props.streaming, gradual: true }), {
      initialProps: { value: 'A ', streaming: true },
    });
    await rerender({ value: ANSWER, streaming: true });
    await run(200);
    const early = result.current.text.length;
    expect(early).toBeGreaterThan(0);
    expect(early).toBeLessThan(ANSWER.length / 2);
    await rerender({ value: ANSWER, streaming: false });
    expect(result.current.text.length).toBe(early);
    await run(600);
    expect(result.current.text).toBe(ANSWER);
  });

  it('with Reduce Motion shows the text as it arrives', async () => {
    const { result, rerender } = await renderHook(({ value }: { value: string }) => useSmoothText(value, { streaming: true, gradual: false }), { initialProps: { value: '' } });
    await rerender({ value: ANSWER });
    expect(result.current).toEqual({ text: ANSWER, now: Infinity });
  });

  it('shows a long answer at once when its chat is opened again', async () => {
    const { result } = await renderHook(() => useSmoothText(ANSWER, { streaming: true, gradual: true }));
    expect(result.current.text).toBe(ANSWER);
  });
});

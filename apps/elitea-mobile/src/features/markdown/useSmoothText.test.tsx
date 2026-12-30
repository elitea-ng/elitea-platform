import { act, renderHook } from '@testing-library/react-native';

import { nextReveal, REVEAL_CATCH_UP_MS, REVEAL_STEP_MS, useSmoothText } from '@/features/markdown/useSmoothText';

const ANSWER = 'A Kubernetes cluster is a group of computers that work together as one system to run and manage applications. '.repeat(4);

describe('nextReveal', () => {
  it('ends at a word', () => {
    const end = nextReveal(0, ANSWER);
    expect(ANSWER[end]).toBe(' ');
    expect(ANSWER[end - 1]).not.toBe(' ');
  });

  it('always moves on, and ends at the end', () => {
    let shown = 0;
    let steps = 0;
    while (shown < ANSWER.length) {
      const next = nextReveal(shown, ANSWER);
      expect(next).toBeGreaterThan(shown);
      shown = next;
      steps += 1;
    }
    expect(shown).toBe(ANSWER.length);
    expect(steps).toBeGreaterThan(REVEAL_CATCH_UP_MS / REVEAL_STEP_MS);
  });

  it('never cuts an emoji in two', () => {
    const text = '🙂'.repeat(40);
    for (let shown = 0; shown < text.length; shown = nextReveal(shown, text)) expect(shown % 2).toBe(0);
  });
});

describe('useSmoothText', () => {
  beforeEach(() => jest.useFakeTimers());
  afterEach(() => jest.useRealTimers());

  it('keeps moving while text arrives faster than one step', async () => {
    const { result, rerender } = await renderHook(({ value }: { value: string }) => useSmoothText(value, { enabled: true, gradual: true }), { initialProps: { value: '' } });
    const lengths: number[] = [];
    for (let i = 1; i <= 40; i += 1) {
      await rerender({ value: ANSWER.slice(0, i * 5) });
      await act(async () => {
        jest.advanceTimersByTime(20);
      });
      lengths.push(result.current.length);
    }
    // A timer that each new piece restarts would still show nothing here.
    expect(lengths[9]).toBeGreaterThan(0);
    expect(lengths[39]).toBeGreaterThan(lengths[19]);
  });

  it('shows a big block in steps, and all of it when the answer is complete', async () => {
    const { result, rerender } = await renderHook(({ value, enabled }: { value: string; enabled: boolean }) => useSmoothText(value, { enabled, gradual: true }), {
      initialProps: { value: '', enabled: true },
    });
    await rerender({ value: ANSWER, enabled: true });
    await act(async () => {
      jest.advanceTimersByTime(REVEAL_STEP_MS);
    });
    expect(result.current.length).toBeGreaterThan(0);
    expect(result.current.length).toBeLessThan(ANSWER.length / 4);
    await rerender({ value: ANSWER, enabled: false });
    expect(result.current).toBe(ANSWER);
  });

  it('does not animate with Reduce Motion, and shows a replaced text as it is', async () => {
    const { result, rerender } = await renderHook(({ value, gradual }: { value: string; gradual: boolean }) => useSmoothText(value, { enabled: true, gradual }), {
      initialProps: { value: '', gradual: false },
    });
    await rerender({ value: ANSWER, gradual: false });
    await act(async () => {
      jest.advanceTimersByTime(REVEAL_STEP_MS);
    });
    expect(result.current).toBe(ANSWER);
    await rerender({ value: 'Another answer.', gradual: true });
    await act(async () => {
      jest.advanceTimersByTime(REVEAL_STEP_MS);
    });
    expect(result.current).toBe('Another answer.');
  });
});

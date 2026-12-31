/**
 * useSharedEventSource.test.tsx — a source the browser closed for good is
 * replaced (ADR-0076 S7a, #4861).
 *
 * A rejected stream (429, 503) answers an HTTP status, which per spec ends
 * the connection: `readyState` goes to 2 and the browser never retries it.
 * Left in the module's map, every follower of the URL stayed on a dead
 * connection until the whole tab reloaded.
 */
import { act, render } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { installTestEventSource, type TestEventSourceRegistry } from './testing';
import { useSharedEventSource } from './useSharedEventSource';

let registry: TestEventSourceRegistry;

beforeEach(() => {
  registry = installTestEventSource();
  vi.useFakeTimers();
  // Every wait is a full jitter: the top of its range keeps the clock below exact.
  vi.spyOn(Math, 'random').mockReturnValue(0.999_999_999);
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
  registry.restore();
});

interface ProbeProps {
  readonly url: string;
  readonly channel?: string;
  readonly onFrame: (event: MessageEvent) => void;
  readonly onOpen?: () => void;
}

function Probe({ url, channel = 'a', onFrame, onOpen }: ProbeProps): null {
  useSharedEventSource(url, channel, { 'budget.soft_alert': onFrame }, onOpen ? { onOpen } : {});
  return null;
}

describe('useSharedEventSource after a closed source', () => {
  it('opens a new source after the backoff, and its frames reach the same followers', () => {
    const frames: string[] = [];
    render(<Probe url="/events/p1" onFrame={(event) => frames.push(String(event.data))} />);
    expect(registry.getSources()).toHaveLength(1);

    act(() => { registry.fail(); });
    expect(registry.getSources()[0]?.readyState).toBe(2);
    act(() => { vi.advanceTimersByTime(999); });
    expect(registry.getSources()).toHaveLength(1);
    act(() => { vi.advanceTimersByTime(1); });
    expect(registry.getSources()).toHaveLength(2);
    expect(registry.getSources()[0]?.closed).toBe(true);
    expect(registry.getOpen()).toHaveLength(1);

    act(() => { registry.emit('budget.soft_alert', 'after'); });
    expect(frames).toEqual(['after']);
  });

  it('backs off again and again, then waits up to 30 s, and starts over after an open', () => {
    render(<Probe url="/events/p2" onFrame={() => undefined} />);
    for (const delay of [1_000, 2_000, 4_000, 8_000, 30_000]) {
      act(() => { registry.fail(); });
      const before = registry.getSources().length;
      act(() => { vi.advanceTimersByTime(delay - 1); });
      expect(registry.getSources()).toHaveLength(before);
      act(() => { vi.advanceTimersByTime(1); });
      expect(registry.getSources()).toHaveLength(before + 1);
    }
  });

  it('does not reopen once the last follower is gone', () => {
    const { unmount } = render(<Probe url="/events/p3" onFrame={() => undefined} />);
    act(() => { registry.fail(); });
    unmount();
    act(() => { vi.advanceTimersByTime(60_000); });
    expect(registry.getSources()).toHaveLength(1);
  });

  it('leaves a source the browser is retrying itself (CONNECTING) alone', () => {
    render(<Probe url="/events/p4" onFrame={() => undefined} />);
    act(() => { registry.drop(); });
    act(() => { vi.advanceTimersByTime(60_000); });
    expect(registry.getSources()).toHaveLength(1);
  });

  it('keeps one connection for several followers across the replacement', () => {
    render(
      <>
        <Probe url="/events/p5" channel="a" onFrame={() => undefined} />
        <Probe url="/events/p5" channel="b" onFrame={() => undefined} />
      </>,
    );
    expect(registry.getSources()).toHaveLength(1);
    act(() => { registry.fail(); });
    act(() => { vi.advanceTimersByTime(1_000); });
    expect(registry.getSources()).toHaveLength(2);
    expect(registry.getOpen()).toHaveLength(1);
  });

  it('tells a follower that joins a connection already open, once, and one that joins a connecting one nothing yet', () => {
    const opened: string[] = [];
    render(<Probe url="/events/p6" onFrame={() => undefined} />);
    act(() => { registry.emit('open'); });
    render(<Probe url="/events/p6" channel="late" onFrame={() => undefined} onOpen={() => opened.push('late')} />);
    expect(opened).toEqual(['late']);
    expect(registry.getSources()).toHaveLength(1);
    render(<Probe url="/events/p7" channel="x" onFrame={() => undefined} onOpen={() => opened.push('connecting')} />);
    expect(opened).toEqual(['late']);
  });
});

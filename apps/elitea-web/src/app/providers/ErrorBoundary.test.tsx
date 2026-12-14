import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Mock, MockInstance } from 'vitest';

import { http as mswHttp, HttpResponse } from 'msw';

import { configureGeneratedClient } from '@/shared/api/generated/mutator';
import { createHttpClient } from '@/shared/api/http';
import { resetSupportRefForTests } from '@/shared/api/supportRef';
import { configureClientTelemetry, pauseClientTelemetry } from '@/shared/telemetry';
import { server } from '@/test/setup';

import { AppErrorBoundary } from './ErrorBoundary';

function Bomb(): never {
  throw new Error('boom from a child component');
}

describe('AppErrorBoundary', () => {
  let consoleErrorSpy: MockInstance<typeof console.error>;
  let reloadSpy: Mock<() => void>;
  let originalLocation: Location;

  beforeEach(() => {
    // React logs the caught error to console.error itself in addition to
    // componentDidCatch — spying (not just asserting call count) keeps the
    // test's own console output clean while still letting us assert on OUR
    // specific log line below.
    consoleErrorSpy = vi.spyOn(console, 'error').mockImplementation(() => {});

    resetSupportRefForTests();
    originalLocation = window.location;
    reloadSpy = vi.fn();
    // jsdom's window.location.reload is not implemented; replace the whole
    // object so `handleReload`'s `window.location.reload()` call is
    // observable. A minimal stub (not a spread of the real `Location`
    // instance, which loses its prototype and every accessor property) is
    // enough: AppErrorBoundary only ever calls `.reload()`.
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { reload: reloadSpy },
    });
  });

  afterEach(() => {
    consoleErrorSpy.mockRestore();
    Object.defineProperty(window, 'location', { configurable: true, value: originalLocation });
  });

  it('renders children unchanged when nothing throws', () => {
    render(
      <AppErrorBoundary>
        <p>healthy child</p>
      </AppErrorBoundary>,
    );

    expect(screen.getByText('healthy child')).toBeTruthy();
  });

  it('RED/GREEN (a): catches a thrown error from a child and renders the fallback instead of crashing the whole tree', () => {
    // RED case, proven inline: rendering <Bomb/> with NO boundary throws out
    // of render() and testing-library propagates it — i.e. "crashing the
    // whole tree" is real, observable behaviour for this component, not a
    // strawman. This is the exact failure AppErrorBoundary exists to stop.
    expect(() => render(<Bomb />)).toThrow('boom from a child component');

    // GREEN case: the identical throw, now wrapped, does NOT propagate —
    // render() returns normally and the fallback UI is what's on screen.
    render(
      <AppErrorBoundary>
        <Bomb />
      </AppErrorBoundary>,
    );

    expect(screen.getByRole('heading', { name: 'Something went wrong' })).toBeTruthy();
    expect(
      screen.getByText('An unexpected error occurred. Reloading the page usually fixes it.'),
    ).toBeTruthy();
    expect(screen.queryByText('healthy child')).toBeNull();

    // Logging: componentDidCatch's specific console.error call fired with the real Error.
    const relevantCalls = consoleErrorSpy.mock.calls.filter(
      (call) => call[0] === '[app/providers] AppErrorBoundary caught a render error',
    );
    expect(relevantCalls).toHaveLength(1);
    const [firstCall] = relevantCalls;
    const loggedError: unknown = firstCall?.[1];
    if (!(loggedError instanceof Error)) {
      throw new Error('expected componentDidCatch to log the caught Error as its second argument');
    }
    expect(loggedError.message).toBe('boom from a child component');
  });

  it('the fallback UI is announced to assistive tech and its reload button reloads the page', async () => {
    const user = userEvent.setup();
    render(
      <AppErrorBoundary>
        <Bomb />
      </AppErrorBoundary>,
    );

    expect(screen.getByRole('alert')).toBeTruthy();

    await user.click(screen.getByRole('button', { name: 'Reload' }));
    expect(reloadSpy).toHaveBeenCalledTimes(1);
  });

  it('shows no support reference when no request has failed', () => {
    render(
      <AppErrorBoundary>
        <Bomb />
      </AppErrorBoundary>,
    );
    expect(screen.queryByTestId('error-boundary-support-ref')).toBeNull();
  });

  it('shows the reference of the last failed request and copies it (ADR-0058 E8.13a)', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    server.use(
      mswHttp.get('*/api/v2/__support__/boom', () =>
        new HttpResponse('upstream failed', { status: 502, headers: { 'X-Elitea-Support-Ref': 'sr-0123abcd' } }),
      ),
    );
    // The real location for the request (the beforeEach stub has no origin).
    Object.defineProperty(window, 'location', { configurable: true, value: originalLocation });
    const failed = await createHttpClient({ baseUrl: '/api/v2' }).get('/__support__/boom');
    expect(failed.ok).toBe(false);

    render(
      <AppErrorBoundary>
        <Bomb />
      </AppErrorBoundary>,
    );

    const reference = screen.getByTestId('error-boundary-support-ref');
    expect(reference.textContent).toContain('sr-0123abcd');
    // fireEvent, not userEvent: userEvent.setup() installs its own clipboard
    // stub on navigator.clipboard, replacing the mock above.
    fireEvent.click(screen.getByRole('button', { name: 'Copy reference' }));
    await waitFor(() => expect(writeText).toHaveBeenCalled());
    expect(writeText).toHaveBeenCalledWith('sr-0123abcd');
  });

  it('shows the trace id of a traced failure beside its reference and copies both (ADR-0058 E8.20)', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    server.use(
      mswHttp.get('*/api/v2/__support__/traced-boom', () =>
        HttpResponse.json(
          { error: 'failed', code: 'x', support_ref: 'sr-0123abce', trace_id: '4bf92f3577b34da6a3ce929d0e0e4736' },
          { status: 500, headers: { 'X-Elitea-Support-Ref': 'sr-0123abce' } },
        ),
      ),
    );
    Object.defineProperty(window, 'location', { configurable: true, value: originalLocation });
    const failed = await createHttpClient({ baseUrl: '/api/v2' }).get('/__support__/traced-boom');
    expect(failed.ok).toBe(false);

    render(
      <AppErrorBoundary>
        <Bomb />
      </AppErrorBoundary>,
    );

    expect(screen.getByTestId('error-boundary-trace-id').textContent).toContain('4bf92f3577b34da6a3ce929d0e0e4736');
    fireEvent.click(screen.getByRole('button', { name: 'Copy reference' }));
    await waitFor(() => expect(writeText).toHaveBeenCalled());
    expect(writeText).toHaveBeenCalledWith('sr-0123abce\nTrace ID: 4bf92f3577b34da6a3ce929d0e0e4736');
  });

  it('does not point a crash at a request that failed long before it', async () => {
    server.use(
      mswHttp.get('*/api/v2/__support__/old', () =>
        new HttpResponse(null, { status: 404, headers: { 'X-Elitea-Support-Ref': 'sr-stale0001' } }),
      ),
    );
    Object.defineProperty(window, 'location', { configurable: true, value: originalLocation });
    const realNow = Date.now();
    await createHttpClient({ baseUrl: '/api/v2' }).get('/__support__/old');
    const clock = vi.spyOn(Date, 'now').mockReturnValue(realNow + 5 * 60_000);
    try {
      render(
        <AppErrorBoundary>
          <Bomb />
        </AppErrorBoundary>,
      );
      expect(screen.queryByTestId('error-boundary-support-ref')).toBeNull();
    } finally {
      clock.mockRestore();
    }
  });
  it('reports a caught render error once, scrubbed, to the report route (ADR-0058 E9.3)', async () => {
    // The real location for the requests (the beforeEach stub has no origin).
    Object.defineProperty(window, 'location', { configurable: true, value: originalLocation });
    let settingsRead = false;
    const posted: unknown[] = [];
    server.use(
      mswHttp.get('*/api/v2/elitea_core/platform_settings/prompt_lib', () => {
        settingsRead = true;
        return HttpResponse.json({ client_telemetry: { policy: 'default_on', level: 'errors' } });
      }),
      mswHttp.post('*/api/v2/telemetry/client', async ({ request }) => {
        posted.push(await request.json());
        return HttpResponse.json({ accepted: true }, { status: 202 });
      }),
    );
    configureGeneratedClient({ baseUrl: '/api/v2' });
    configureClientTelemetry();
    await waitFor(() => expect(settingsRead).toBe(true));
    // The level is applied when the settings answer resolves.
    await new Promise((resolve) => setTimeout(resolve, 0));

    function Leaky(): never {
      throw new TypeError('render failed for https://app.example.com/chat/7?q=private-text in /Users/alice/app.ts');
    }
    render(
      <AppErrorBoundary>
        <Leaky />
      </AppErrorBoundary>,
    );

    await waitFor(() => expect(posted).toHaveLength(1));
    const body = JSON.stringify(posted[0]);
    expect(body).toContain('TypeError');
    expect(body).not.toContain('private-text');
    expect(body).not.toContain('alice');
  });

  it('sends no report of a render error at level off; the same setup at errors sends one (ADR-0058 E9.3, issue 3660)', async () => {
    Object.defineProperty(window, 'location', { configurable: true, value: originalLocation });
    let policy: { policy: string; level: string } = { policy: 'forbidden', level: 'errors' };
    let settingsReads = 0;
    const posted: unknown[] = [];
    server.use(
      mswHttp.get('*/api/v2/elitea_core/platform_settings/prompt_lib', () => {
        settingsReads += 1;
        return HttpResponse.json({ client_telemetry: policy });
      }),
      mswHttp.post('*/api/v2/telemetry/client', async ({ request }) => {
        posted.push(await request.json());
        return HttpResponse.json({ accepted: true }, { status: 202 });
      }),
    );
    configureGeneratedClient({ baseUrl: '/api/v2' });
    // Each configureClientTelemetry() reads the policy again (runtime.ts), so the read count marks each level as applied.
    try {
      // Level off: the policy forbids reports.
      configureClientTelemetry();
      await waitFor(() => expect(settingsReads).toBe(1));
      await new Promise((resolve) => setTimeout(resolve, 0));
      function AtOff(): never {
        throw new RangeError('render failed at level off');
      }
      const off = render(
        <AppErrorBoundary>
          <AtOff />
        </AppErrorBoundary>,
      );
      expect(screen.getByRole('heading', { name: 'Something went wrong' })).toBeTruthy();
      off.unmount();

      // The positive control: the same handlers and boundary, the policy now on at errors.
      policy = { policy: 'default_on', level: 'errors' };
      configureClientTelemetry();
      await waitFor(() => expect(settingsReads).toBe(2));
      await new Promise((resolve) => setTimeout(resolve, 0));
      function AtErrors(): never {
        throw new SyntaxError('render failed at level errors');
      }
      render(
        <AppErrorBoundary>
          <AtErrors />
        </AppErrorBoundary>,
      );
      await waitFor(() => expect(posted).toHaveLength(1));
      // The render error at off was handled before the one at errors, and it was never sent.
      const body = JSON.stringify(posted);
      expect(body).toContain('SyntaxError');
      expect(body).not.toContain('RangeError');
      expect(body).not.toContain('level off');
    } finally {
      // Leave the reporter off for any later test.
      pauseClientTelemetry();
    }
  });
});

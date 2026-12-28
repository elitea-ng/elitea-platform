import type { EffectiveTelemetryLevel, TelemetryPolicySetting } from '@elitea/client-core/telemetry';

import { createApiClient } from '@/api/client';
import type { BaseFetch } from '@/api/middleware';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { installGlobalHandlers, type ErrorUtilsLike, type RejectionTrackerHost } from '@/telemetry/globalHandlers';
import {
  REPORT_LIMITS,
  createReporter,
  sendReport,
  type ReportBody,
  type SendOutcome,
  type TelemetryContext,
} from '@/telemetry/reporter';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

/**
 * The mobile reporter (ADR-0058 E9.5, issue 2462): the global handler and the
 * unhandled-rejection hook each send one report at `errors` and none at
 * `off`; a `forbidden` policy sends nothing and stops the reporter; the
 * safeguards hold.
 */

const ORIGIN = 'https://ai.example.com';
const DEFAULT_OFF: TelemetryPolicySetting = { policy: 'default_off', level: 'errors' };

interface Harness {
  sent: ReportBody[];
  context: TelemetryContext;
  clock: { now: number };
  outcome: SendOutcome | Error;
  device: jest.Mock;
}

function harness(overrides: Partial<TelemetryContext> = {}) {
  const h: Harness = {
    sent: [],
    context: { ready: true, policy: DEFAULT_OFF, userChoice: 'errors', locked: false, ...overrides },
    clock: { now: Date.parse('2026-12-07T10:00:00Z') },
    outcome: 'sent',
    device: jest.fn(() => ({ app_version: '1.2.3', platform: 'ios', os_version: '26.1' })),
  };
  const reporter = createReporter({
    context: async () => h.context,
    send: async (body) => {
      h.sent.push(body);
      if (h.outcome instanceof Error) throw h.outcome;
      return h.outcome;
    },
    device: h.device,
    now: () => h.clock.now,
  });
  return { h, reporter };
}

function at(level: EffectiveTelemetryLevel): Partial<TelemetryContext> {
  return { userChoice: level };
}

function fakeErrorUtils() {
  const previous = jest.fn();
  let handler: (error: unknown, isFatal?: boolean) => void = previous;
  const errorUtils: ErrorUtilsLike = {
    getGlobalHandler: () => handler,
    setGlobalHandler: (next) => {
      handler = next;
    },
  };
  return { errorUtils, previous, fire: (error: unknown, isFatal = false) => handler(error, isFatal) };
}

function fakeHermes() {
  let onUnhandled: ((id: number, rejection: unknown) => void) | null = null;
  let onHandled: ((id: number) => void) | undefined;
  let nextId = 0;
  const hermes: RejectionTrackerHost = {
    enablePromiseRejectionTracker: (options) => {
      onUnhandled = options.onUnhandled;
      onHandled = options.onHandled;
    },
  };
  return {
    hermes,
    /** A rejection with no handler; returns its id. */
    reject: (rejection: unknown) => {
      nextId += 1;
      onUnhandled?.(nextId, rejection);
      return nextId;
    },
    /** A handler attached later to the rejection `id`. */
    handle: (id: number) => onHandled?.(id),
  };
}

const GRACE_MS = 20;
const tick = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

/** Installs the hooks with fakes; `settle` waits for every report they started. */
function hooked(reporter: ReturnType<typeof createReporter>) {
  const pending: Promise<void>[] = [];
  const errors = fakeErrorUtils();
  const rejections = fakeHermes();
  const installed = installGlobalHandlers(
    (error, source) => {
      const work = reporter.report(error, source);
      pending.push(work);
      return work;
    },
    { errorUtils: errors.errorUtils, hermes: rejections.hermes, isDev: false, rejectionGraceMs: GRACE_MS, fatalWaitMs: 1000 },
  );
  /** Waits past the rejection grace, then for every report the hooks started. */
  const settle = async () => {
    await tick(GRACE_MS * 3);
    await Promise.all(pending);
  };
  return { ...errors, ...rejections, installed, settle };
}

describe('the global handler and the unhandled-rejection hook', () => {
  it('installs both hooks; a non-fatal error goes on to the previous handler at once', () => {
    const { reporter } = harness();
    const hooks = hooked(reporter);
    expect(hooks.installed).toEqual({ errors: true, rejections: true });
    const error = new Error('boom');
    hooks.fire(error, false);
    expect(hooks.previous).toHaveBeenCalledWith(error, false);
  });

  it('a fatal error reaches the previous handler (which ends the process) only after its report was sent', async () => {
    const { h, reporter } = harness(at('errors'));
    const hooks = hooked(reporter);
    const error = new Error('fatal');
    hooks.fire(error, true);
    expect(hooks.previous).not.toHaveBeenCalled();
    await hooks.settle();
    await tick(0);
    expect(h.sent).toHaveLength(1);
    expect(hooks.previous).toHaveBeenCalledWith(error, true);
  });

  it('a fatal error does not wait longer than the cap for a report that hangs', async () => {
    const hooks = fakeErrorUtils();
    installGlobalHandlers(() => new Promise<void>(() => {}), { errorUtils: hooks.errorUtils, fatalWaitMs: 10 });
    hooks.fire(new Error('fatal'), true);
    expect(hooks.previous).not.toHaveBeenCalled();
    await tick(40);
    expect(hooks.previous).toHaveBeenCalledTimes(1);
  });

  it('an uncaught error sends one report at errors', async () => {
    const { h, reporter } = harness(at('errors'));
    const hooks = hooked(reporter);
    hooks.fire(new TypeError('Cannot read properties of undefined'));
    await hooks.settle();
    expect(h.sent).toHaveLength(1);
    expect(h.sent[0]).toMatchObject({
      error_class: 'TypeError',
      message: 'Cannot read properties of undefined',
      app_version: '1.2.3',
      platform: 'ios',
      os_version: '26.1',
      level: 'errors',
    });
    expect(h.sent[0].breadcrumbs).toEqual([{ type: 'error', at: '2026-12-07T10:00:00.000Z', code: 'mobile.global' }]);
  });

  it('an uncaught error sends nothing at off, and builds nothing', async () => {
    const { h, reporter } = harness(at('off'));
    const hooks = hooked(reporter);
    hooks.fire(new Error('boom'));
    await hooks.settle();
    expect(h.sent).toHaveLength(0);
    expect(h.device).not.toHaveBeenCalled();
    expect(hooks.previous).toHaveBeenCalledTimes(1);
  });

  it('an unhandled rejection sends one report at errors', async () => {
    const { h, reporter } = harness(at('errors'));
    const hooks = hooked(reporter);
    hooks.reject(new RangeError('out of range'));
    await hooks.settle();
    expect(h.sent).toHaveLength(1);
    expect(h.sent[0]).toMatchObject({ error_class: 'RangeError', message: 'out of range', level: 'errors' });
    expect(h.sent[0].breadcrumbs?.[0].code).toBe('mobile.rejection');
  });

  it('a rejection that gets a handler within the grace is not reported', async () => {
    const { h, reporter } = harness(at('errors'));
    const hooks = hooked(reporter);
    const id = hooks.reject(new Error('awaited a moment later'));
    hooks.handle(id);
    await hooks.settle();
    expect(h.sent).toHaveLength(0);
  });

  it('an unhandled rejection sends nothing at off', async () => {
    const { h, reporter } = harness(at('off'));
    const hooks = hooked(reporter);
    hooks.reject(new Error('nope'));
    await hooks.settle();
    expect(h.sent).toHaveLength(0);
  });

  it('a rejection with a value that is not an Error sends its type, never the value', async () => {
    const { h, reporter } = harness(at('errors'));
    const hooks = hooked(reporter);
    hooks.reject('the text of a chat message');
    await hooks.settle();
    expect(h.sent).toHaveLength(1);
    expect(JSON.stringify(h.sent[0])).not.toContain('chat message');
    expect(h.sent[0]).toMatchObject({ error_class: 'string', message: '' });
  });

  it('with no person choice, default_off sends nothing and default_on sends at its level', async () => {
    const off = harness({ userChoice: null });
    await off.reporter.report(new Error('a'), 'global');
    expect(off.h.sent).toHaveLength(0);
    const on = harness({ userChoice: null, policy: { policy: 'default_on', level: 'errors' } });
    await on.reporter.report(new Error('a'), 'global');
    expect(on.h.sent).toHaveLength(1);
  });

  it('sends nothing before a workspace is signed in and its policy known', async () => {
    const { h, reporter } = harness({ ready: false });
    await reporter.report(new Error('early'), 'global');
    expect(h.sent).toHaveLength(0);
    expect(reporter.isStopped()).toBe(false);
  });

  it('scrubs the report: a home path and a token in the message do not leave the device', async () => {
    const { h, reporter } = harness();
    await reporter.report(new Error('failed at /Users/alice/app with Bearer abcdefghijklmnopqrstuvwxyz0123456789'), 'global');
    const text = JSON.stringify(h.sent[0]);
    expect(text).not.toContain('alice');
    expect(text).not.toContain('abcdefghijklmnopqrstuvwxyz0123456789');
  });
});

describe('a forbidden policy', () => {
  it('sends nothing and stops the reporter for the session', async () => {
    const { h, reporter } = harness({ policy: { policy: 'forbidden', level: 'errors' }, userChoice: 'errors' });
    await reporter.report(new Error('one'), 'global');
    expect(h.sent).toHaveLength(0);
    expect(reporter.isStopped()).toBe(true);
    // The policy loosens in the same session: still nothing.
    h.context = { ...h.context, policy: { policy: 'required', level: 'errors' } };
    await reporter.report(new Error('two'), 'global');
    expect(h.sent).toHaveLength(0);
  });

  it('a missing policy (a server before 1.79) sends nothing, without stopping the reporter', async () => {
    const { h, reporter } = harness({ policy: null });
    await reporter.report(new Error('one'), 'global');
    expect(h.sent).toHaveLength(0);
    expect(reporter.isStopped()).toBe(false);
    // The next token response carries a policy: it applies at once.
    h.context = { ...h.context, policy: DEFAULT_OFF };
    await reporter.report(new Error('two'), 'global');
    expect(h.sent).toHaveLength(1);
  });

  it("the server's telemetry_forbidden stops the reporter too", async () => {
    const { h, reporter } = harness();
    h.outcome = 'forbidden';
    await reporter.report(new Error('one'), 'global');
    await reporter.report(new Error('two'), 'global');
    expect(h.sent).toHaveLength(1);
    expect(reporter.isStopped()).toBe(true);
  });

  it('a wipe (reset) lets the next workspace decide again', async () => {
    const { h, reporter } = harness({ policy: { policy: 'forbidden' } });
    await reporter.report(new Error('one'), 'global');
    reporter.reset();
    h.context = { ...h.context, policy: DEFAULT_OFF };
    await reporter.report(new Error('two'), 'global');
    expect(h.sent).toHaveLength(1);
  });
});

describe('the safeguards', () => {
  it('reports one fingerprint once a minute', async () => {
    const { h, reporter } = harness();
    const error = new Error('same');
    await reporter.report(error, 'global');
    h.clock.now += 30_000;
    await reporter.report(error, 'global');
    expect(h.sent).toHaveLength(1);
    h.clock.now += REPORT_LIMITS.fingerprintWindowMs;
    await reporter.report(error, 'global');
    expect(h.sent).toHaveLength(2);
  });

  it('reports at most 5 a minute', async () => {
    const { h, reporter } = harness();
    for (let i = 0; i < 8; i += 1) await reporter.report(new Error(`distinct ${i}`), 'global');
    expect(h.sent).toHaveLength(REPORT_LIMITS.perMinute);
    h.clock.now += 60_000;
    await reporter.report(new Error('next minute'), 'global');
    expect(h.sent).toHaveLength(REPORT_LIMITS.perMinute + 1);
  });

  it('reports at most 20 a session', async () => {
    const { h, reporter } = harness();
    for (let i = 0; i < 30; i += 1) {
      h.clock.now += 61_000;
      await reporter.report(new Error(`distinct ${i}`), 'global');
    }
    expect(h.sent).toHaveLength(REPORT_LIMITS.perSession);
    // A wipe does not reset the session count.
    reporter.reset();
    h.clock.now += 61_000;
    await reporter.report(new Error('after wipe'), 'global');
    expect(h.sent).toHaveLength(REPORT_LIMITS.perSession);
  });

  it('a failing report is dropped and never reported', async () => {
    const { h, reporter } = harness();
    const failure = new Error('Network request failed');
    h.outcome = failure;
    await reporter.report(new Error('first'), 'global');
    expect(h.sent).toHaveLength(1);
    // The send's own failure reaches a global hook: it is not reported.
    h.outcome = 'sent';
    h.clock.now += 61_000;
    await reporter.report(failure, 'rejection');
    expect(h.sent).toHaveLength(1);
    expect(reporter.isStopped()).toBe(false);
  });

  it('a failed send (an answer that is not 2xx) is not retried', async () => {
    const { h, reporter } = harness();
    h.outcome = 'failed';
    await reporter.report(new Error('first'), 'global');
    h.outcome = 'sent';
    await reporter.flush();
    expect(h.sent).toHaveLength(1);
  });
});

describe('behind the lock', () => {
  it('keeps one report in memory and sends it on unlock', async () => {
    const { h, reporter } = harness({ locked: true });
    await reporter.report(new Error('first'), 'global');
    await reporter.report(new Error('second'), 'global');
    expect(h.sent).toHaveLength(0);
    h.context = { ...h.context, locked: false };
    await reporter.flush();
    expect(h.sent).toHaveLength(1);
    expect(h.sent[0].message).toBe('first');
    await reporter.flush();
    expect(h.sent).toHaveLength(1);
  });

  it('a report dropped behind the lock uses none of the budget', async () => {
    const { h, reporter } = harness({ locked: true });
    for (let i = 0; i < 8; i += 1) await reporter.report(new Error(`locked ${i}`), 'global');
    h.context = { ...h.context, locked: false };
    await reporter.flush();
    for (let i = 0; i < 4; i += 1) await reporter.report(new Error(`unlocked ${i}`), 'global');
    expect(h.sent.map((body) => body.message)).toEqual(['locked 0', 'unlocked 0', 'unlocked 1', 'unlocked 2', 'unlocked 3']);
  });

  it('drops the waiting report on a wipe', async () => {
    const { h, reporter } = harness({ locked: true });
    await reporter.report(new Error('first'), 'global');
    reporter.reset();
    h.context = { ...h.context, locked: false };
    await reporter.flush();
    expect(h.sent).toHaveLength(0);
  });

  it('drops the waiting report when the person turned reporting off meanwhile', async () => {
    const { h, reporter } = harness({ locked: true });
    await reporter.report(new Error('first'), 'global');
    h.context = { ...h.context, locked: false, userChoice: 'off' };
    await reporter.flush();
    expect(h.sent).toHaveLength(0);
  });
});

describe('sendReport over the API client', () => {
  beforeEach(() => {
    __resetSessionForTests();
    setSession({ hydrated: true, serverOrigin: ORIGIN, projectId: gid(1) });
    setCredential({ kind: 'oauth', token: 'access-token-value' });
    jest.spyOn(console, 'warn').mockImplementation(() => {});
    jest.spyOn(console, 'info').mockImplementation(() => {});
  });
  afterEach(() => jest.restoreAllMocks());

  const body: ReportBody = { error_class: 'Error', message: 'boom', app_version: '1.2.3', platform: 'ios', level: 'errors' };

  function server(status: number, answer?: unknown) {
    const seen: { url: string; method: string; body: string }[] = [];
    const fetch: BaseFetch = jest.fn(async (input: Request) => {
      seen.push({ url: input.url, method: input.method, body: await input.text() });
      return new Response(answer === undefined ? null : JSON.stringify(answer), {
        status,
        headers: { 'Content-Type': 'application/json' },
      });
    });
    return { client: createApiClient({ origin: ORIGIN, auth: { kind: 'session' }, fetch }), seen };
  }

  it('posts the report to the workspace route', async () => {
    const { client, seen } = server(202, { accepted: true, dropped_fields: 0 });
    expect(await sendReport(client, body)).toBe('sent');
    expect(seen).toHaveLength(1);
    expect(seen[0].method).toBe('POST');
    expect(seen[0].url).toBe(`${ORIGIN}/api/v2/telemetry/client`);
    expect(JSON.parse(seen[0].body)).toEqual(body);
  });

  it('reads 403 telemetry_forbidden as forbidden, anything else as failed', async () => {
    expect(await sendReport(server(403, { error: 'telemetry_forbidden' }).client, body)).toBe('forbidden');
    expect(await sendReport(server(403, { error: 'telemetry_level_not_allowed' }).client, body)).toBe('failed');
    expect(await sendReport(server(429, { error: 'telemetry_rate_limited' }).client, body)).toBe('failed');
    expect(await sendReport(server(500).client, body)).toBe('failed');
  });
});

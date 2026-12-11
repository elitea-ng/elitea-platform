import type { TelemetryPolicySetting } from '@elitea/client-core/telemetry';

import { bindWorkspace } from '@/security/secureStorage';
import { clearLocalReport, forgetLocalReport, getLocalReport, keepLocalReport } from '@/telemetry/localReport';
import { createReporter, type ReportBody, type TelemetryContext } from '@/telemetry/reporter';
import { TEST_WORKSPACE, wsKey, type FakeSecureStore } from '@/test/fakeSecureStore';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

/**
 * The local report slot (ADR-0058 E9.14, issue 2706): at level `off` an error leaves one scrubbed
 * report on the device and sends nothing; the slot never holds a raw error.
 */

const fake = jest.requireMock<FakeSecureStore>('expo-secure-store');
const SLOT_KEY = wsKey('az.telemetry.report');
const DEFAULT_OFF: TelemetryPolicySetting = { policy: 'default_off', level: 'errors' };

beforeEach(() => {
  fake.values.clear();
  bindWorkspace(TEST_WORKSPACE);
  forgetLocalReport();
});
afterEach(() => bindWorkspace(null));

function reporter(overrides: Partial<TelemetryContext> = {}) {
  const sent: ReportBody[] = [];
  const instance = createReporter({
    context: async () => ({ ready: true, local: true, policy: DEFAULT_OFF, userChoice: 'off', locked: false, ...overrides }),
    send: async (body) => {
      sent.push(body);
      return 'sent';
    },
    device: () => ({ app_version: '1.2.3', platform: 'ios', os_version: '26.1' }),
    keep: keepLocalReport,
  });
  return { instance, sent };
}

describe('the local report slot', () => {
  it('at level off an error leaves one scrubbed report in the slot and sends no request', async () => {
    const { instance, sent } = reporter();
    await instance.report(new TypeError('bad index'), 'render');
    expect(sent).toHaveLength(0);
    const stored = fake.values.get(SLOT_KEY);
    expect(stored).toBeDefined();
    expect(JSON.parse(stored as string)).toMatchObject({ error_class: 'TypeError', message: 'bad index', platform: 'ios' });
    expect(await getLocalReport()).toBe(stored);
  });

  it('keeps only the latest report', async () => {
    const { instance } = reporter();
    await instance.report(new TypeError('first'), 'render');
    await instance.report(new RangeError('second'), 'global');
    expect(JSON.parse(fake.values.get(SLOT_KEY) as string)).toMatchObject({ error_class: 'RangeError', message: 'second' });
  });

  it('never holds a raw error: a planted marker in the message, a secret and a property stay out', async () => {
    const { instance } = reporter();
    const error = Object.assign(new Error('failed for user@example.com with Bearer abc.def.ghi'), {
      response: { text: 'PLANTED-CONVERSATION-MARKER' },
      authorization: 'Bearer top-secret-token-value',
    });
    await instance.report(error, 'global');
    const stored = fake.values.get(SLOT_KEY) as string;
    expect(stored).not.toContain('PLANTED-CONVERSATION-MARKER');
    expect(stored).not.toContain('top-secret-token-value');
    expect(stored).not.toContain('abc.def.ghi');
    expect(Object.keys(JSON.parse(stored)).sort()).toEqual(['app_version', 'breadcrumbs', 'error_class', 'message', 'os_version', 'platform', 'stack']);
  });

  it('a rejection with a value that is not an error keeps its type only', async () => {
    const { instance } = reporter();
    await instance.report({ secret: 'PLANTED-CONVERSATION-MARKER' }, 'rejection');
    expect(fake.values.get(SLOT_KEY)).not.toContain('PLANTED-CONVERSATION-MARKER');
  });

  it('is bounded to 16 KiB', async () => {
    const huge = new Error('x'.repeat(5000));
    huge.stack = Array.from({ length: 2000 }, (_, i) => `at frame${i} (app.js:${i}:1)`).join('\n');
    const { instance } = reporter();
    await instance.report(huge, 'global');
    const stored = fake.values.get(SLOT_KEY) as string;
    expect(new TextEncoder().encode(stored).length).toBeLessThanOrEqual(16 * 1024);
  });

  it('keeps nothing when the app may not keep it (no native sign-in) or the policy is forbidden', async () => {
    await reporter({ local: false, ready: false }).instance.report(new Error('a'), 'render');
    await reporter({ policy: { policy: 'forbidden' } }).instance.report(new Error('b'), 'render');
    expect(fake.values.has(SLOT_KEY)).toBe(false);
  });

  it('a level that sends still keeps the report, and a failed write never stops the send', async () => {
    const sent: ReportBody[] = [];
    const instance = createReporter({
      context: async () => ({ ready: true, local: true, policy: DEFAULT_OFF, userChoice: 'errors', locked: false }),
      send: async (body) => {
        sent.push(body);
        return 'sent';
      },
      device: () => ({ app_version: '1.2.3', platform: 'ios' }),
      keep: async () => {
        throw new Error('keychain locked');
      },
    });
    await instance.report(new Error('boom'), 'global');
    expect(sent).toHaveLength(1);
  });

  it('an item that is not the scrubbed form of itself is no slot', async () => {
    fake.values.set(SLOT_KEY, JSON.stringify({ error_class: 'E', message: 'm', app_version: '1', platform: 'ios', token: 'leak' }));
    expect(await getLocalReport()).toBeNull();
  });

  it('clearLocalReport removes it', async () => {
    await keepLocalReport({ error_class: 'E', message: 'm', app_version: '1', platform: 'ios' });
    expect(await getLocalReport()).not.toBeNull();
    expect(await clearLocalReport()).toBe(true);
    expect(fake.values.has(SLOT_KEY)).toBe(false);
    expect(await getLocalReport()).toBeNull();
  });
});

describe('races and failures of the slot', () => {
  const REPORT = { error_class: 'E', message: 'newer', app_version: '1', platform: 'ios' };

  it('a read that began before a keep does not overwrite the newer value in memory', async () => {
    const older = JSON.stringify({ error_class: 'E', message: 'older', app_version: '1', platform: 'ios' }, null, 2);
    fake.values.set(SLOT_KEY, older);
    const read = getLocalReport();
    await keepLocalReport(REPORT);
    const seen = await read;
    expect(seen).toContain('newer');
    expect(await getLocalReport()).toContain('newer');
  });

  it('a failed delete falls back to an empty item, which reads as no slot', async () => {
    await keepLocalReport(REPORT);
    fake.deleteItemAsync.mockRejectedValueOnce(new Error('keychain locked'));
    expect(await clearLocalReport()).toBe(true);
    expect(await getLocalReport()).toBeNull();
    forgetLocalReport();
    expect(await getLocalReport()).toBeNull();
  });

  it('errors that differ only in a counter are written at most as often as they would be sent', async () => {
    fake.setItemAsync.mockClear();
    const { instance } = reporter();
    for (let i = 0; i < 12; i += 1) await instance.report(new Error(`item ${i} failed`), 'global');
    const writes = fake.setItemAsync.mock.calls.filter(([key]) => key === SLOT_KEY).length;
    expect(writes).toBe(5);
  });
});

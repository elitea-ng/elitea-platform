import { bindWorkspace } from '@/security/secureStorage';
import { TELEMETRY_COPY } from '@/telemetry/consentCopy';
import { acknowledgeTelemetryNotice, forgetTelemetryLevel, telemetryNoticeAcknowledged } from '@/telemetry/levelStore';
import { telemetryNoticeBody } from '@/telemetry/useTelemetryNotice';
import { TEST_WORKSPACE, type FakeSecureStore } from '@/test/fakeSecureStore';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('expo-router', () => ({ router: { push: jest.fn() } }));

/** The first-run notice (ADR-0058 E9.7): once per workspace, acknowledged before any report. */

const fake = jest.requireMock<FakeSecureStore>('expo-secure-store');

beforeEach(() => {
  fake.values.clear();
  bindWorkspace(TEST_WORKSPACE);
  forgetTelemetryLevel();
});
afterEach(() => bindWorkspace(null));

it('is not acknowledged until the person acts on it, then stays acknowledged for the workspace', async () => {
  expect(await telemetryNoticeAcknowledged()).toBe(false);
  await acknowledgeTelemetryNotice();
  expect(await telemetryNoticeAcknowledged()).toBe(true);
  forgetTelemetryLevel();
  expect(await telemetryNoticeAcknowledged()).toBe(true);
});

it('with no workspace bound nothing is acknowledged', async () => {
  bindWorkspace(null);
  expect(await telemetryNoticeAcknowledged()).toBe(false);
});

it('says the current state, then the same statement as Settings', () => {
  expect(telemetryNoticeBody('off', false, 'ai.example.com')).toMatch(new RegExp(`^${TELEMETRY_COPY.notice.off.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}`));
  expect(telemetryNoticeBody('on', true, null)).toContain(TELEMETRY_COPY.notice.managed);
  expect(telemetryNoticeBody('on', false, null)).toContain(TELEMETRY_COPY.deviceSignals);
});

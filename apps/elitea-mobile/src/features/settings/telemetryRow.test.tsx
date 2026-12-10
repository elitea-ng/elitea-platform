import { act, fireEvent, render, renderHook, screen } from '@testing-library/react-native';

import { refreshManagedConfig } from '@/security/managedConfig';
import { bindWorkspace } from '@/security/secureStorage';
import { resetPolicy, setPolicy } from '@/security/policy';
import { __resetSessionForTests, setSession } from '@/state/session';
import { TelemetryRow } from '@/features/settings/TelemetryRow';
import { TELEMETRY_COPY } from '@/telemetry/consentCopy';
import { forgetTelemetryLevel, storedTelemetryLevel } from '@/telemetry/levelStore';
import { createReporter, type ReportBody, type TelemetryContext } from '@/telemetry/reporter';
import { useTelemetrySetting } from '@/telemetry/useTelemetrySetting';
import { TEST_WORKSPACE, type FakeSecureStore } from '@/test/fakeSecureStore';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

/**
 * Settings › Error reports (ADR-0058 E9.7, issue 2464): a managed level sets the level and shows
 * the row read only; without MDM the row writes the person's choice and the reporter follows it
 * within the policy.
 */

const fake = jest.requireMock<FakeSecureStore>('expo-secure-store');
const settle = () => act(() => new Promise<void>((resolve) => setImmediate(() => resolve())));

beforeEach(() => {
  fake.values.clear();
  __resetSessionForTests();
  setSession({ hydrated: true, serverOrigin: 'https://ai.example.com', workspaceId: TEST_WORKSPACE });
  bindWorkspace(TEST_WORKSPACE);
  forgetTelemetryLevel();
  refreshManagedConfig(() => null);
  resetPolicy();
});
afterEach(() => {
  refreshManagedConfig(() => null);
  resetPolicy();
  bindWorkspace(null);
});

/** The Settings screen's composition: the hook feeding the row. */
function Row() {
  const setting = useTelemetrySetting();
  return <TelemetryRow resolved={setting.resolved} maxLevel={setting.maxLevel} host="ai.example.com" onChoose={(level) => void setting.choose(level)} />;
}

/** The stub reporter of E9.5 over the stored choice and the managed level (as `appTelemetryContext`). */
function stubReporter(policy: TelemetryContext['policy'], managedLevel: unknown = undefined) {
  const sent: ReportBody[] = [];
  const reporter = createReporter({
    context: async () => ({ ready: true, policy, userChoice: await storedTelemetryLevel(), managedLevel, locked: false }),
    send: async (body) => {
      sent.push(body);
      return 'sent';
    },
    device: () => ({ app_version: '1.0.0', platform: 'ios' }),
  });
  return { sent, reporter };
}

it('a managed level sets the level and shows the row read only, "Managed by your organization"', async () => {
  setPolicy({ client_telemetry: { policy: 'default_off', level: 'errors_and_performance' } }, 'server');
  refreshManagedConfig(() => ({ telemetry_level: 'errors' }));
  await render(<Row />);
  await settle();
  expect(screen.getByTestId('telemetry-row-readonly')).toBeTruthy();
  expect(screen.queryByTestId('telemetry-row-control')).toBeNull();
  expect(screen.queryByRole('radio')).toBeNull();
  expect(screen.getByText(TELEMETRY_COPY.hidden.managed)).toBeTruthy();
  expect(screen.getByText(TELEMETRY_COPY.levels.errors)).toBeTruthy();
});

it('a forbidden policy shows the reason and the level off, even with a managed errors', async () => {
  setPolicy({ client_telemetry: { policy: 'forbidden' } }, 'server');
  refreshManagedConfig(() => ({ telemetry_level: 'errors' }));
  await render(<Row />);
  await settle();
  expect(screen.getByText(TELEMETRY_COPY.hidden.forbidden)).toBeTruthy();
  expect(screen.getByText(TELEMETRY_COPY.levels.off)).toBeTruthy();
});

it('without MDM the row writes the choice and the reporter follows it within the policy', async () => {
  setPolicy({ client_telemetry: { policy: 'default_off', level: 'errors' } }, 'server');
  const { sent, reporter } = stubReporter({ policy: 'default_off', level: 'errors' });
  await render(<Row />);
  await settle();
  // The policy level caps the choices: no "Errors and performance".
  expect(screen.getAllByRole('radio').map((r) => r.props.accessibilityLabel)).toEqual([TELEMETRY_COPY.levels.off, TELEMETRY_COPY.levels.errors]);
  await reporter.report(new Error('before'), 'global');
  expect(sent).toHaveLength(0);

  await fireEvent.press(screen.getByLabelText(TELEMETRY_COPY.levels.errors));
  await settle();
  expect(await storedTelemetryLevel()).toBe('errors');
  expect(screen.getByLabelText(TELEMETRY_COPY.levels.errors).props.accessibilityState).toMatchObject({ selected: true });
  await reporter.report(new Error('after'), 'global');
  expect(sent.map((b) => b.level)).toEqual(['errors']);

  await fireEvent.press(screen.getByLabelText(TELEMETRY_COPY.levels.off));
  await settle();
  await reporter.report(new Error('off again'), 'global');
  expect(sent).toHaveLength(1);
});

it('names the destination, what is and is not sent, and that device signals are not reports', async () => {
  setPolicy({ client_telemetry: { policy: 'default_on', level: 'errors' } }, 'server');
  await render(<Row />);
  await settle();
  const footer = screen.getByText(/Error reports go to ai\.example\.com/);
  expect(footer.props.children).toContain(TELEMETRY_COPY.neverTitle);
  expect(footer.props.children).toContain(TELEMETRY_COPY.deviceSignals);
});

it('the managed level disappears with the MDM dictionary: the control is back', async () => {
  setPolicy({ client_telemetry: { policy: 'default_on', level: 'errors' } }, 'server');
  refreshManagedConfig(() => ({ telemetry_level: 'off' }));
  const { result } = await renderHook(() => useTelemetrySetting());
  await settle();
  expect(result.current.resolved).toEqual({ level: 'off', control: 'hidden', reason: 'managed' });
  await act(async () => {
    refreshManagedConfig(() => null);
  });
  expect(result.current.resolved).toEqual({ level: 'errors', control: 'visible' });
});

it('every reader follows a choice made elsewhere (the notice hook beside the Settings row)', async () => {
  setPolicy({ client_telemetry: { policy: 'default_off', level: 'errors' } }, 'server');
  const first = await renderHook(() => useTelemetrySetting());
  const second = await renderHook(() => useTelemetrySetting());
  await settle();
  expect(second.result.current.resolved.level).toBe('off');
  await act(async () => {
    await first.result.current.choose('errors');
  });
  await settle();
  expect(second.result.current.resolved.level).toBe('errors');
});

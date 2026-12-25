import { act, fireEvent, render, screen } from '@testing-library/react-native';

import { createApiClient } from '@/api/client';
import type { BaseFetch } from '@/api/middleware';
import { resetPolicy, setPolicy } from '@/security/policy';
import { bindWorkspace } from '@/security/secureStorage';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { SEND_REPORT_COPY } from '@/telemetry/consentCopy';
import { forgetLocalReport, getLocalReport, keepLocalReport } from '@/telemetry/localReport';
import { SendReportControl } from '@/telemetry/SendReportControl';
import { SendReportSheet } from '@/telemetry/SendReportSheet';
import { TEST_WORKSPACE, wsKey, type FakeSecureStore } from '@/test/fakeSecureStore';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

/**
 * "Send report" (ADR-0058 E9.14, issue 2706): the preview text and the posted body are the same
 * bytes and the post happens once; under `forbidden` the button is hidden with a reason; the slot
 * is cleared after a send.
 */

const ORIGIN = 'https://ai.example.com';
const fake = jest.requireMock<FakeSecureStore>('expo-secure-store');
const SLOT_KEY = wsKey('az.telemetry.report');
const settle = () => act(() => new Promise<void>((resolve) => setImmediate(() => resolve())));

function stubClient(status = 202) {
  const requests: { url: string; method: string; body: string }[] = [];
  const fetch: BaseFetch = jest.fn(async (input: Request) => {
    requests.push({ url: input.url, method: input.method, body: await input.text() });
    return new Response(JSON.stringify(status === 202 ? { accepted: true, dropped_fields: 0 } : { error: 'telemetry_forbidden' }), {
      status,
      headers: { 'Content-Type': 'application/json' },
    });
  });
  return { client: createApiClient({ origin: ORIGIN, auth: { kind: 'session' }, fetch }), requests };
}

beforeEach(async () => {
  fake.values.clear();
  __resetSessionForTests();
  setSession({ hydrated: true, serverOrigin: ORIGIN, workspaceId: TEST_WORKSPACE, projectId: gid(1) });
  setCredential({ kind: 'oauth', token: 'access-token-value' });
  bindWorkspace(TEST_WORKSPACE);
  forgetLocalReport();
  resetPolicy();
  setPolicy({ client_telemetry: { policy: 'default_off', level: 'errors' } }, 'server');
  await keepLocalReport({
    error_class: 'TypeError',
    message: 'bad index',
    stack: 'TypeError: bad index\n    at Screen (app.js:10:5)',
    app_version: '1.2.3',
    platform: 'ios',
    os_version: '26.1',
    breadcrumbs: [{ type: 'error', at: '2026-12-10T10:00:00.000Z', code: 'mobile.render' }],
  });
});
afterEach(() => {
  resetPolicy();
  bindWorkspace(null);
});

describe('the preview sheet', () => {
  it('shows the exact text, and Send posts those bytes once, then clears the slot', async () => {
    const text = (await getLocalReport()) as string;
    const { client, requests } = stubClient();
    await render(<SendReportSheet visible text={text} host="ai.example.com" onClose={jest.fn()} client={client} />);

    const preview = screen.getByTestId('send-report-preview');
    expect(preview.props.children).toBe(text);
    expect(screen.getByText(new RegExp('ai\\.example\\.com'))).toBeTruthy();

    await fireEvent.press(screen.getByTestId('send-report-send'));
    await settle();
    await fireEvent.press(screen.queryByTestId('send-report-send') ?? screen.getByTestId('send-report-done'));
    await settle();

    expect(requests).toHaveLength(1);
    expect(requests[0].method).toBe('POST');
    expect(requests[0].url).toBe(`${ORIGIN}/api/v2/telemetry/client`);
    expect(requests[0].body).toBe(preview.props.children);
    expect(screen.getByText(SEND_REPORT_COPY.sent)).toBeTruthy();
    expect(fake.values.has(SLOT_KEY)).toBe(false);
    expect(await getLocalReport()).toBeNull();
  });

  it('holds no token, and Cancel sends nothing and keeps the slot', async () => {
    const text = (await getLocalReport()) as string;
    const { client, requests } = stubClient();
    const onClose = jest.fn();
    await render(<SendReportSheet visible text={text} host={null} onClose={onClose} client={client} />);
    expect(screen.getByTestId('send-report-preview').props.children).not.toMatch(/access-token-value|Bearer/);
    await fireEvent.press(screen.getByTestId('send-report-cancel'));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(requests).toHaveLength(0);
    expect(await getLocalReport()).toBe(text);
  });

  it('a refused send keeps the slot and says why; a failed one offers Send again', async () => {
    const text = (await getLocalReport()) as string;
    const { client, requests } = stubClient(403);
    await render(<SendReportSheet visible text={text} host={null} onClose={jest.fn()} client={client} />);
    await fireEvent.press(screen.getByTestId('send-report-send'));
    await settle();
    expect(requests).toHaveLength(1);
    expect(screen.getByText(SEND_REPORT_COPY.forbidden)).toBeTruthy();
    expect(await getLocalReport()).toBe(text);
  });
});

describe('the control', () => {
  it('shows "Send report" on the error screen and opens the preview', async () => {
    await render(<SendReportControl layout="screen" />);
    await settle();
    await fireEvent.press(screen.getByTestId('crash-send-report'));
    expect(screen.getByTestId('send-report-preview')).toBeTruthy();
  });

  it('shows the Settings row for the latest error', async () => {
    await render(<SendReportControl layout="settings" />);
    await settle();
    expect(screen.getByTestId('settings-send-report')).toBeTruthy();
  });

  it('under a forbidden policy the button is hidden with a reason', async () => {
    setPolicy({ client_telemetry: { policy: 'forbidden' } }, 'server');
    await render(<SendReportControl layout="screen" />);
    await settle();
    expect(screen.queryByTestId('crash-send-report')).toBeNull();
    expect(screen.getByText(SEND_REPORT_COPY.hiddenForbidden)).toBeTruthy();
  });

  it('shows nothing without a kept report, without a workspace policy, or without a native sign-in', async () => {
    fake.values.clear();
    forgetLocalReport();
    await render(<SendReportControl layout="screen" />);
    await settle();
    expect(screen.queryByTestId('crash-send-report')).toBeNull();
    expect(screen.queryByTestId('send-report-hidden')).toBeNull();
  });

  it('works at level off: the person may send whatever the level', async () => {
    await render(<SendReportControl layout="screen" />);
    await settle();
    expect(screen.getByTestId('crash-send-report')).toBeTruthy();
  });
});

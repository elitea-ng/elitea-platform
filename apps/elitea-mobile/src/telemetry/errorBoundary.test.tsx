import { fireEvent, render, screen } from '@testing-library/react-native';
import { Text, View } from 'react-native';

import type { EffectiveTelemetryLevel } from '@elitea/client-core/telemetry';

import { createApiClient } from '@/api/client';
import type { BaseFetch } from '@/api/middleware';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { CRASH_RETRY, CRASH_TITLE, RouteErrorBoundary, TelemetryErrorBoundary } from '@/telemetry/ErrorBoundary';
import { createReporter, sendReport, type ErrorSource } from '@/telemetry/reporter';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

/**
 * The render error boundary (ADR-0058 E9.5, issue 2462): a thrown render
 * error reaches the workspace's telemetry route once at `errors` and never at
 * `off`, and the report holds no text of the conversation the screen showed.
 */

const ORIGIN = 'https://ai.example.com';
const CONVERSATION_TEXT = 'Quarterly numbers for the Falcon acquisition, do not share';

/** A stub API client over a fake transport that records every request. */
function stubClient() {
  const requests: { url: string; method: string; body: string }[] = [];
  const fetch: BaseFetch = jest.fn(async (input: Request) => {
    requests.push({ url: input.url, method: input.method, body: await input.text() });
    return new Response(JSON.stringify({ accepted: true, dropped_fields: 0 }), {
      status: 202,
      headers: { 'Content-Type': 'application/json' },
    });
  });
  return { client: createApiClient({ origin: ORIGIN, auth: { kind: 'session' }, fetch }), requests };
}

function reporterAt(level: EffectiveTelemetryLevel) {
  const { client, requests } = stubClient();
  const reporter = createReporter({
    context: async () => ({ ready: true, policy: { policy: 'default_off', level: 'errors' }, userChoice: level, locked: false }),
    send: (body) => sendReport(client, body),
    device: () => ({ app_version: '1.2.3', platform: 'ios', os_version: '26.1' }),
  });
  const pending: Promise<void>[] = [];
  const report = (error: unknown, source: ErrorSource) => {
    pending.push(reporter.report(error, source));
  };
  return { report, requests, settle: () => Promise.all(pending) };
}

function FailingPart(): null {
  throw new TypeError("Cannot read properties of undefined (reading 'parts')");
}

/** A message bubble that shows conversation text, and one of whose parts fails to render. */
function BrokenMessage({ text }: { text: string }) {
  return (
    <View>
      <Text>{text}</Text>
      <FailingPart />
    </View>
  );
}

beforeEach(() => {
  __resetSessionForTests();
  setSession({ hydrated: true, serverOrigin: ORIGIN, projectId: gid(1) });
  setCredential({ kind: 'oauth', token: 'access-token-value' });
  // React logs the caught render error; the boundary is what is under test.
  jest.spyOn(console, 'error').mockImplementation(() => {});
  jest.spyOn(console, 'warn').mockImplementation(() => {});
});
afterEach(() => jest.restoreAllMocks());

describe('TelemetryErrorBoundary', () => {
  it('reports a thrown render error once at errors, without the conversation text', async () => {
    const { report, requests, settle } = reporterAt('errors');
    await render(
      <TelemetryErrorBoundary report={report}>
        <BrokenMessage text={CONVERSATION_TEXT} />
      </TelemetryErrorBoundary>,
    );
    await settle();

    expect(screen.getByText(CRASH_TITLE)).toBeTruthy();
    expect(requests).toHaveLength(1);
    expect(requests[0].method).toBe('POST');
    expect(requests[0].url).toBe(`${ORIGIN}/api/v2/telemetry/client`);
    expect(requests[0].body).not.toContain('Falcon');
    expect(requests[0].body).not.toContain(CONVERSATION_TEXT);
    const sent = JSON.parse(requests[0].body);
    expect(sent).toMatchObject({ error_class: 'TypeError', platform: 'ios', level: 'errors' });
    expect(sent.breadcrumbs).toEqual([expect.objectContaining({ type: 'error', code: 'mobile.render' })]);
  });

  it('sends nothing at off, and still shows the plain screen', async () => {
    const { report, requests, settle } = reporterAt('off');
    await render(
      <TelemetryErrorBoundary report={report}>
        <BrokenMessage text={CONVERSATION_TEXT} />
      </TelemetryErrorBoundary>,
    );
    await settle();
    expect(screen.getByText(CRASH_TITLE)).toBeTruthy();
    expect(requests).toHaveLength(0);
  });

  it('Try again renders the children again; the same crash is not sent twice', async () => {
    const { report, requests, settle } = reporterAt('errors');
    await render(
      <TelemetryErrorBoundary report={report}>
        <BrokenMessage text={CONVERSATION_TEXT} />
      </TelemetryErrorBoundary>,
    );
    await settle();
    await fireEvent.press(screen.getByText(CRASH_RETRY));
    await settle();
    expect(screen.getByText(CRASH_TITLE)).toBeTruthy();
    expect(requests).toHaveLength(1);
  });

  it('renders its children when nothing fails', async () => {
    const { report, requests } = reporterAt('errors');
    await render(
      <TelemetryErrorBoundary report={report}>
        <Text>fine</Text>
      </TelemetryErrorBoundary>,
    );
    expect(screen.getByText('fine')).toBeTruthy();
    expect(requests).toHaveLength(0);
  });
});

describe('RouteErrorBoundary (the route group export)', () => {
  it('reports the route error once at errors, and Try again calls the router retry', async () => {
    const { report, requests, settle } = reporterAt('errors');
    const retry = jest.fn(async () => {});
    await render(<RouteErrorBoundary error={new RangeError('bad index')} retry={retry} report={report} />);
    await settle();
    expect(requests).toHaveLength(1);
    expect(JSON.parse(requests[0].body)).toMatchObject({ error_class: 'RangeError', message: 'bad index' });
    await fireEvent.press(screen.getByText(CRASH_RETRY));
    expect(retry).toHaveBeenCalledTimes(1);
  });

  it('sends nothing at off', async () => {
    const { report, requests, settle } = reporterAt('off');
    await render(<RouteErrorBoundary error={new RangeError('bad index')} retry={jest.fn(async () => {})} report={report} />);
    await settle();
    expect(requests).toHaveLength(0);
  });
});

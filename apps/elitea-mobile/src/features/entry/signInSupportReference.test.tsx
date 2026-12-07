import { fireEvent, render, screen } from '@testing-library/react-native';
import * as Clipboard from 'expo-clipboard';
import type { WebBrowserAuthSessionResult } from 'expo-web-browser';

import { FIXTURE_ORIGIN, discoveryDocument, oauthError } from '@/api/__fixtures__/nativeClient';
import { DiscoveryDocumentSchema } from '@/api/discovery';
import type { BaseFetch } from '@/api/middleware';
import { signInWithPat } from '@/auth/devSignIn';
import { __resetNativeAuthForTests, signInWithWorkspace, type NativeSignInResult } from '@/auth/nativeAuth';
import { __resetNativeSessionForTests } from '@/auth/nativeSession';
import { COPY_SUPPORT_REF_LABEL } from '@/components/SupportReference';
import { SignInView, type NativeSignInState } from '@/features/entry/SignInView';
import { bindWorkspace } from '@/security/secureStorage';
import { __resetRegistryForTests } from '@/security/workspaceRegistry';
import { __resetSessionForTests, setSession } from '@/state/session';
import { __resetWorkspaceInfoForTests, acceptDiscovery } from '@/state/workspaceInfo';
import { TEST_WORKSPACE, type FakeSecureStore } from '@/test/fakeSecureStore';

/**
 * The support reference on mobile sign-in errors (ADR-0058 E8.13c follow-up,
 * issue 3320): the sign-in client keeps the reference a refusal named (the
 * `X-Elitea-Support-Ref` header, else the body's `support_ref`) on its
 * outcome, and the sign-in error shows it with Copy, as the chat failure
 * view does. These tests go through the real token client: only the network
 * (expo/fetch, the transport of the token endpoint) and the system browser are
 * fakes.
 */

const mockExpoFetch = jest.fn();
jest.mock('expo/fetch', () => ({ fetch: (...args: unknown[]) => mockExpoFetch(...args) }));
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('expo-web-browser', () => ({ openAuthSessionAsync: jest.fn(async () => ({ type: 'cancel' })) }));
jest.mock('expo-clipboard', () => ({ setStringAsync: jest.fn(async () => true) }));
jest.mock('expo-router', () => ({ router: { push: jest.fn() } }));
jest.mock('react-native-safe-area-context', () => require('react-native-safe-area-context/jest/mock').default);
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

const store = jest.requireMock<FakeSecureStore>('expo-secure-store');
const REDIRECT = 'ai.elitea.app:/oauth/callback';
const REFERENCE = '0123456789abcdef0123456789abcdef';
const doc = DiscoveryDocumentSchema.parse(discoveryDocument());

const pkce = {
  randomBytes: (n: number) => new Uint8Array(n).fill(1),
  sha256: async () => new Uint8Array(32).fill(2),
};

/** The system browser completes the workspace's sign-in and returns a code for this attempt. */
async function browserReturnsCode(url: string): Promise<WebBrowserAuthSessionResult> {
  const state = decodeURIComponent(/[?&]state=([^&]*)/.exec(url)?.[1] ?? '');
  return {
    type: 'success',
    url: `${REDIRECT}?code=one-time-code&state=${encodeURIComponent(state)}&iss=${encodeURIComponent(FIXTURE_ORIGIN)}`,
  };
}

/** The workspace's token endpoint answers `status` with `body` and `headers`. */
function tokenEndpointAnswers(status: number, body?: unknown, headers: Record<string, string> = {}) {
  mockExpoFetch.mockImplementation(
    async () =>
      new Response(body === undefined ? null : JSON.stringify(body), {
        status,
        headers: { 'Content-Type': 'application/json', ...headers },
      }),
  );
}

function signInScreen(native: NativeSignInState) {
  return (
    <SignInView
      host="ai.example.com"
      origin={FIXTURE_ORIGIN}
      name="Example AI"
      logo={null}
      brand={null}
      native={native}
      onUseDifferentWorkspace={jest.fn()}
    />
  );
}

function failureOf(result: NativeSignInResult): { error: string; supportRef?: string } {
  if (result.ok) throw new Error('expected a failed sign-in');
  return result;
}

beforeEach(() => {
  bindWorkspace(TEST_WORKSPACE);
  store.values.clear();
  __resetSessionForTests();
  __resetRegistryForTests();
  __resetWorkspaceInfoForTests();
  __resetNativeSessionForTests();
  __resetNativeAuthForTests();
  setSession({ hydrated: true, serverOrigin: FIXTURE_ORIGIN });
  acceptDiscovery(FIXTURE_ORIGIN, doc);
  mockExpoFetch.mockReset();
  jest.mocked(Clipboard.setStringAsync).mockClear();
  jest.spyOn(console, 'warn').mockImplementation(() => {});
  jest.spyOn(console, 'info').mockImplementation(() => {});
});
afterEach(() => jest.restoreAllMocks());

describe('native sign-in errors carry the support reference', () => {
  it('a busy workspace (503) names its reference in the header: the outcome keeps it and the error shows it with Copy', async () => {
    tokenEndpointAnswers(503, { error: 'temporarily_unavailable' }, { 'X-Elitea-Support-Ref': REFERENCE });
    const result = failureOf(await signInWithWorkspace({ openAuthSession: browserReturnsCode, pkce }));
    expect(result).toEqual({ ok: false, error: 'unavailable', supportRef: REFERENCE });

    await render(
      signInScreen({ kind: 'ready', busy: false, error: 'The workspace is busy.', supportRef: result.supportRef, onSignIn: jest.fn() }),
    );
    expect(screen.getByText('The workspace is busy.')).toBeTruthy();
    expect(screen.getByText(`Support ref: ${REFERENCE}`)).toBeTruthy();
    await fireEvent.press(screen.getByLabelText(COPY_SUPPORT_REF_LABEL));
    expect(Clipboard.setStringAsync).toHaveBeenCalledWith(REFERENCE);
  });

  it('an expired code (400 invalid_grant) with the reference in the body keeps it', async () => {
    tokenEndpointAnswers(400, { ...oauthError('invalid_grant'), support_ref: REFERENCE });
    const result = failureOf(await signInWithWorkspace({ openAuthSession: browserReturnsCode, pkce }));
    expect(result).toEqual({ ok: false, error: 'invalid_grant', supportRef: REFERENCE });
  });

  it('a refused client (401 invalid_client) keeps the header reference', async () => {
    tokenEndpointAnswers(401, oauthError('invalid_client'), { 'X-Elitea-Support-Ref': REFERENCE });
    const result = failureOf(await signInWithWorkspace({ openAuthSession: browserReturnsCode, pkce }));
    expect(result).toEqual({ ok: false, error: 'invalid_client', supportRef: REFERENCE });
  });

  it('no answer (offline) has no reference, and the error shows none', async () => {
    mockExpoFetch.mockImplementation(async () => {
      throw new TypeError('Network request failed');
    });
    const result = failureOf(await signInWithWorkspace({ openAuthSession: browserReturnsCode, pkce }));
    expect(result).toEqual({ ok: false, error: 'network' });

    await render(signInScreen({ kind: 'ready', busy: false, error: "Can't reach the workspace.", supportRef: result.supportRef, onSignIn: jest.fn() }));
    expect(screen.getByText("Can't reach the workspace.")).toBeTruthy();
    expect(screen.queryByTestId('support-reference')).toBeNull();
  });

  it('an answer without a reference adds none', async () => {
    tokenEndpointAnswers(503);
    const result = failureOf(await signInWithWorkspace({ openAuthSession: browserReturnsCode, pkce }));
    expect(result).toEqual({ ok: false, error: 'unavailable' });
  });
});

describe('developer sign-in errors carry the support reference', () => {
  it('a rejected token keeps the reference of the refusal', async () => {
    const fetch: BaseFetch = jest.fn(
      async () =>
        new Response(JSON.stringify({ error: 'unauthorized' }), {
          status: 401,
          headers: { 'Content-Type': 'application/json', 'X-Elitea-Support-Ref': REFERENCE },
        }),
    );
    const result = await signInWithPat('pat-value-for-tests', { fetch, enabled: true });
    expect(result).toEqual({ ok: false, error: 'rejected', supportRef: REFERENCE });
  });
});

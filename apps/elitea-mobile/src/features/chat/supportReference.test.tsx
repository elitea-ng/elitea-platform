import { fireEvent, render, screen } from '@testing-library/react-native';
import * as Clipboard from 'expo-clipboard';

import { createApiClient } from '@/api/client';
import { ApiError, unwrap } from '@/api/errors';
import type { BaseFetch } from '@/api/middleware';
import { COPY_SUPPORT_REF_LABEL, supportRefLine } from '@/components/SupportReference';
import { LiveReply } from '@/features/chat/ThreadRows';
import { FAILURE_TEXT, type LiveTurn } from '@/features/chat/turnController';
import { sampleLive } from '@/features/designGallery/chatFixtures';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('expo-clipboard', () => ({ setStringAsync: jest.fn(async () => true) }));

/**
 * The support reference in the chat failure view (ADR-0058 E8.13c, issue
 * 2451): a failed API call answered with `X-Elitea-Support-Ref` shows
 * "Support ref: …" under the failure, with Copy; a network failure (no
 * answer) shows no reference at all.
 */

const ORIGIN = 'https://ai.example.com';

async function failedCall(fetch: BaseFetch): Promise<ApiError> {
  const client = createApiClient({ origin: ORIGIN, auth: { kind: 'session' }, fetch });
  try {
    await unwrap(client.GET('/projects/project/default/{public_project_id}', { params: { path: { public_project_id: gid(1) } } }));
  } catch (error) {
    if (error instanceof ApiError) return error;
    throw error;
  }
  throw new Error('expected a failure');
}

function failedTurn(error: ApiError): LiveTurn {
  const live = sampleLive('thinking');
  return {
    ...live,
    failure: 'send',
    turn: {
      ...live.turn,
      phase: 'failed',
      error: { message: FAILURE_TEXT.unreachable, retryable: true, ...(error.supportRef === undefined ? {} : { supportRef: error.supportRef }) },
    },
  };
}

function renderFailure(live: LiveTurn) {
  return render(
    <LiveReply live={live} author="Research" onRetry={jest.fn()} onReconnect={jest.fn()} onDismiss={jest.fn()} onOpenTool={jest.fn()} usageAvailable={false} />,
  );
}

beforeEach(() => {
  __resetSessionForTests();
  setSession({ hydrated: true, serverOrigin: ORIGIN, projectId: gid(1) });
  setCredential({ kind: 'pat', token: 'pat-secret' });
  jest.mocked(Clipboard.setStringAsync).mockClear();
  jest.spyOn(console, 'warn').mockImplementation(() => {});
});

afterEach(() => jest.restoreAllMocks());

describe('the chat failure view and the support reference', () => {
  it('shows the reference of a failed API call, and Copy copies it', async () => {
    const error = await failedCall(jest.fn(async () => new Response(null, { status: 503, headers: { 'X-Elitea-Support-Ref': 'sr-0123456789abcdef' } })));
    await renderFailure(failedTurn(error));

    expect(screen.getByText(FAILURE_TEXT.unreachable)).toBeTruthy();
    expect(screen.getByTestId('support-reference-text')).toHaveTextContent(supportRefLine('sr-0123456789abcdef'));
    expect(screen.getByText('Support ref: sr-0123456789abcdef')).toBeTruthy();
    await fireEvent.press(screen.getByLabelText(COPY_SUPPORT_REF_LABEL));
    expect(Clipboard.setStringAsync).toHaveBeenCalledWith('sr-0123456789abcdef');
  });

  it('shows no reference for a network failure', async () => {
    const error = await failedCall(
      jest.fn(async () => {
        throw new TypeError('Network request failed');
      }),
    );
    expect(error.kind).toBe('network');
    await renderFailure(failedTurn(error));

    expect(screen.getByText(FAILURE_TEXT.unreachable)).toBeTruthy();
    expect(screen.queryByTestId('support-reference')).toBeNull();
    expect(screen.queryByText(/Support ref/)).toBeNull();
  });
});

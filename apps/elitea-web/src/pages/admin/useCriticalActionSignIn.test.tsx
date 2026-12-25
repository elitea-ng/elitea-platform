/**
 * The console round trip of a critical action (ADR-0059 R4.1, issue 2547):
 * a write refused with 401 `reauthentication_required` leaves for the sign-in
 * with the write kept, and the page offers it once on return; the replay
 * sends the same write, reason included.
 */
import { useMutation } from '@tanstack/react-query';
import { configure, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import type { ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, eliteaFetch, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { renderAdminRoute } from './__tests__/testRouter';
import type { SignInNavigator } from './criticalActionSignIn';
import { useCriticalActionSignIn } from './useCriticalActionSignIn';

configure({ asyncUtilTimeout: testTimeout(5_000) });
vi.setConfig({ testTimeout: testTimeout(30_000) });

const PAGE = '/admin/app/users';
const BODY = { action: 'set_admin_role', user_id: '00000007-0000-4000-8001-000000000000', role_names: ['admin'], reason_code: 'request', reason: 'ticket 1' };

function refusal(): Response {
  return HttpResponse.json(
    { error: { type: 'authentication_error', code: 'reauthentication_required', message: 'sign in again' } },
    { status: 401, headers: { 'X-Elitea-Reauthentication-Max-Age': '900', 'X-Elitea-Reauthentication-Method': 'oidc' } },
  );
}

function Harness({ navigator }: { readonly navigator: SignInNavigator }): ReactNode {
  const dialog = useCriticalActionSignIn(navigator);
  const setRole = useMutation({
    mutationFn: () =>
      eliteaFetch<unknown>('/admin/auth_users/administration', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(BODY),
      }),
  });
  return (
    <>
      <button
        type="button"
        onClick={() => setRole.mutate()}
      >
        set role
      </button>
      {dialog}
    </>
  );
}

let posted: unknown[] = [];

beforeEach(() => {
  posted = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
  window.sessionStorage.clear();
});

/** A page that sends its critical write with a plain call, not a mutation. */
function PlainHarness({ navigator, url }: { readonly navigator: SignInNavigator; readonly url: string }): ReactNode {
  const dialog = useCriticalActionSignIn(navigator);
  return (
    <>
      <button
        type="button"
        onClick={() => {
          eliteaFetch<unknown>(url, { method: 'POST', body: '{}' }).catch(() => undefined);
        }}
      >
        send
      </button>
      {dialog}
    </>
  );
}

describe('a critical action from an old sign-in', () => {
  it('goes through the sign-in when the page sends it with a plain call', async () => {
    server.use(http.post('*/admin/auth_users/administration', () => refusal()));
    const navigator = { assign: vi.fn<(url: string) => void>(), currentPath: () => PAGE };
    renderAdminRoute(<PlainHarness navigator={navigator} url="/admin/auth_users/administration" />);
    await userEvent.click(screen.getByRole('button', { name: 'send' }));
    await waitFor(() => expect(navigator.assign).toHaveBeenCalledTimes(1));
  });

  it('asks to repeat, without replaying, an action whose answer shows a secret once', async () => {
    let calls = 0;
    server.use(
      http.post('*/admin/scim_clients/administration/4/rotate', () => {
        calls += 1;
        return refusal();
      }),
    );
    const navigator = { assign: vi.fn<(url: string) => void>(), currentPath: () => PAGE };
    const first = renderAdminRoute(
      <PlainHarness navigator={navigator} url="/admin/scim_clients/administration/4/rotate" />,
    );
    await userEvent.click(screen.getByRole('button', { name: 'send' }));
    await waitFor(() => expect(navigator.assign).toHaveBeenCalledTimes(1));
    first.unmount();

    renderAdminRoute(<PlainHarness navigator={navigator} url="/admin/scim_clients/administration/4/rotate" />);
    await screen.findByTestId('admin-critical-replay-dialog');
    expect(screen.getByText(/Do it again on this page/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Finish' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'OK' }));
    await waitFor(() => expect(screen.queryByTestId('admin-critical-replay-dialog')).not.toBeInTheDocument());
    expect(calls).toBe(1);
  });

  it('goes through the sign-in and is finished on return with the same write', async () => {
    let answer = refusal;
    server.use(
      http.post('*/admin/auth_users/administration', async ({ request }) => {
        posted.push(await request.json());
        return answer();
      }),
    );
    const navigator = { assign: vi.fn<(url: string) => void>(), currentPath: () => PAGE };
    const first = renderAdminRoute(<Harness navigator={navigator} />);
    await userEvent.click(screen.getByRole('button', { name: 'set role' }));
    await waitFor(() =>
      expect(navigator.assign).toHaveBeenCalledWith(`/auth/oidc/login?max_age=900&target_to=${encodeURIComponent(PAGE)}`),
    );
    first.unmount();

    // Back from the sign-in: the page offers the kept write once.
    answer = () => HttpResponse.json({ ok: true });
    renderAdminRoute(<Harness navigator={navigator} />);
    const dialog = await screen.findByTestId('admin-critical-replay-dialog');
    expect(screen.getByTestId('admin-critical-replay-action')).toHaveTextContent(
      'POST /api/v2/admin/auth_users/{mode} set_admin_role',
    );
    await userEvent.click(screen.getByRole('button', { name: 'Finish' }));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(posted).toEqual([BODY, BODY]);
    expect(navigator.assign).toHaveBeenCalledTimes(1);
  });

  it('does not start another sign-in when the replay itself is refused', async () => {
    server.use(
      http.post('*/admin/auth_users/administration', async ({ request }) => {
        posted.push(await request.json());
        return refusal();
      }),
    );
    const navigator = { assign: vi.fn<(url: string) => void>(), currentPath: () => PAGE };
    const first = renderAdminRoute(<Harness navigator={navigator} />);
    await userEvent.click(screen.getByRole('button', { name: 'set role' }));
    await waitFor(() => expect(navigator.assign).toHaveBeenCalledTimes(1));
    first.unmount();

    renderAdminRoute(<Harness navigator={navigator} />);
    await screen.findByTestId('admin-critical-replay-dialog');
    await userEvent.click(screen.getByRole('button', { name: 'Finish' }));
    expect(await screen.findByTestId('admin-critical-replay-error')).toBeInTheDocument();
    expect(navigator.assign).toHaveBeenCalledTimes(1);
  });

  it('is discarded by Discard, and not offered again', async () => {
    server.use(http.post('*/admin/auth_users/administration', () => refusal()));
    const navigator = { assign: vi.fn<(url: string) => void>(), currentPath: () => PAGE };
    const first = renderAdminRoute(<Harness navigator={navigator} />);
    await userEvent.click(screen.getByRole('button', { name: 'set role' }));
    await waitFor(() => expect(navigator.assign).toHaveBeenCalled());
    first.unmount();

    const second = renderAdminRoute(<Harness navigator={navigator} />);
    await screen.findByTestId('admin-critical-replay-dialog');
    await userEvent.click(screen.getByRole('button', { name: 'Discard' }));
    await waitFor(() => expect(screen.queryByTestId('admin-critical-replay-dialog')).not.toBeInTheDocument());
    second.unmount();

    renderAdminRoute(<Harness navigator={navigator} />);
    expect(screen.queryByTestId('admin-critical-replay-dialog')).not.toBeInTheDocument();
  });
});

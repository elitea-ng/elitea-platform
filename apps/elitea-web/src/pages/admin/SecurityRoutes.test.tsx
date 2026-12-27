/**
 * The notification routes editor on Console › Security signals › Rules
 * (ADR-0058 E5.6d, issue 2673) through the REAL admin router, from the
 * `v2.yaml` examples: the default route has no delete control and its form
 * refuses every change that would leave a floor type unrouted; each field of
 * a new route maps to the request body; narrowing a route warns; a reader
 * sees no control.
 */
import { HttpResponse, http } from 'msw';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getListSecuritySignalRoutesResponseMock } from '@/shared/api/generated/admin/admin.msw';
import type { SecuritySignalRoute } from '@/shared/api/generated/model';
import { resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { SECURITY_ROUTES_EXAMPLE } from '../../../e2e/fixtures/securityRoutesExample';
import { recipientsText } from './securitySignalRoutesCopy';
import { mountAdmin, setActions, setUpAccess } from './__tests__/accessHarness';

const ROUTES = '*/console/security_signal_routes';
const LISTING = getListSecuritySignalRoutesResponseMock();
const [DEFAULT] = LISTING.routes as [SecuritySignalRoute];
const AUDITORS: SecuritySignalRoute = {
  ...DEFAULT,
  id: '00000007-0000-4000-8001-000000000000',
  name: 'Security auditors, access',
  is_default: false,
  min_severity: 'medium',
  categories: ['access'],
  include_floor_types: false,
  recipients: { kind: 'roles', permission: null, roles: ['security_auditor'], user_ids: [] },
  channels: ['bell', 'email_digest'],
};

interface Sent {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
}

function serveRoutes(routes: readonly SecuritySignalRoute[]): Sent[] {
  const sent: Sent[] = [];
  const record = async (request: Request): Promise<void> => {
    const text = await request.text();
    sent.push({ method: request.method, path: new URL(request.url).pathname, body: text === '' ? undefined : JSON.parse(text) });
  };
  server.use(
    http.get(ROUTES, () => HttpResponse.json({ routes, floor_types: LISTING.floor_types })),
    http.post(ROUTES, async ({ request }) => {
      await record(request);
      return HttpResponse.json({ ...AUDITORS, id: '00000009-0000-4000-8001-000000000000' }, { status: 201 });
    }),
    http.put(`${ROUTES}/:routeId`, async ({ request }) => {
      await record(request);
      return HttpResponse.json(AUDITORS);
    }),
    http.delete(`${ROUTES}/:routeId`, async ({ request }) => {
      await record(request);
      return new HttpResponse(null, { status: 204 });
    }),
  );
  return sent;
}

async function openRoutes(): Promise<HTMLElement> {
  await mountAdmin('/security/signals/rules', 0, 'security-rules');
  await screen.findByTestId('security-routes-table', undefined, { timeout: 15_000 });
  return screen.getByTestId('security-routes');
}

function confirmOf(dialog: HTMLElement, name: string): HTMLElement {
  return within(dialog).getByRole('button', { name });
}

function change(testId: string, value: string): void {
  fireEvent.change(screen.getByTestId(testId), { target: { value } });
}

beforeEach(() => {
  setUpAccess();
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
});

describe('the notification routes editor', () => {
  it('serves the visual spec fixture that matches the contract example', () => {
    expect(SECURITY_ROUTES_EXAMPLE).toEqual(LISTING);
  });

  it('counts named people from user_count, which a reader gets without the ids', () => {
    const named: SecuritySignalRoute = { ...AUDITORS, recipients: { kind: 'users', permission: null, roles: [], user_ids: [], user_count: 3 } };
    expect(recipientsText(named)).toBe('3 named people');
  });

  it('lists the routes and offers no delete for the default route', async () => {
    serveRoutes([DEFAULT, AUDITORS]);
    await openRoutes();
    expect(screen.getByTestId(`security-route-row-${DEFAULT.id}`)).toHaveTextContent('Default security route');
    expect(screen.getByTestId(`security-route-row-${DEFAULT.id}`)).toHaveTextContent('Holders of security.signals.view');
    expect(screen.queryByTestId(`security-route-delete-${DEFAULT.id}`)).toBeNull();
    expect(screen.getByTestId('security-route-delete-00000007-0000-4000-8001-000000000000')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('refuses a change to the default route that would leave a floor type unrouted, and sends nothing', async () => {
    const sent = serveRoutes([DEFAULT]);
    await openRoutes();
    fireEvent.click(screen.getByTestId(`security-route-edit-${DEFAULT.id}`));
    const dialog = await screen.findByTestId('security-route-form');
    expect(within(dialog).getByTestId('security-route-default-note')).toBeInTheDocument();
    const save = confirmOf(dialog, 'Save route');
    expect(save).toBeEnabled();

    fireEvent.click(screen.getByTestId('security-route-floor'));
    fireEvent.click(screen.getByTestId('security-route-enabled'));
    change('security-route-recipient-kind', 'roles');
    const problems = within(dialog).getByTestId('security-route-problems');
    expect([...problems.querySelectorAll('li')].map((item) => item.dataset.problem)).toEqual([
      'floor_enabled',
      'floor_types',
      'floor_recipients',
      'floor_permission',
    ]);
    expect(save).toBeDisabled();
    fireEvent.click(save);
    expect(sent).toEqual([]);
  }, testTimeout(30_000));

  it('accepts widening the default route without a warning', async () => {
    const sent = serveRoutes([DEFAULT]);
    await openRoutes();
    fireEvent.click(screen.getByTestId(`security-route-edit-${DEFAULT.id}`));
    const dialog = await screen.findByTestId('security-route-form');
    change('security-route-severity', 'medium');
    fireEvent.click(screen.getByTestId('security-route-channel-web-push'));
    expect(within(dialog).queryByTestId('security-route-weakening')).toBeNull();
    fireEvent.click(confirmOf(dialog, 'Save route'));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ method: 'PUT', path: `/console/security_signal_routes/${DEFAULT.id}` });
    expect(sent[0]!.body).toMatchObject({ min_severity: 'medium', channels: ['bell', 'email', 'web_push'] });
  }, testTimeout(30_000));

  it('maps each field of a new route to the request body', async () => {
    const sent = serveRoutes([DEFAULT]);
    await openRoutes();
    fireEvent.click(screen.getByTestId('security-route-new'));
    const dialog = await screen.findByTestId('security-route-form');
    expect(confirmOf(dialog, 'Save route')).toBeDisabled();
    change('security-route-name', 'Access on call');
    change('security-route-severity', 'medium');
    change('security-route-confidence', 'high');
    const categories = screen.getByTestId('security-route-categories');
    fireEvent.change(categories, { target: { value: 'access' } });
    fireEvent.keyDown(categories, { key: 'Enter' });
    fireEvent.click(screen.getByTestId('security-route-floor'));
    fireEvent.click(screen.getByTestId('security-route-derived'));
    change('security-route-recipient-kind', 'permission');
    change('security-route-permission', 'security.signals.view');
    fireEvent.click(screen.getByTestId('security-route-channel-email'));
    change('security-route-rate-cap', '30');
    fireEvent.click(confirmOf(dialog, 'Save route'));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({
      method: 'POST',
      path: '/console/security_signal_routes',
      body: {
        name: 'Access on call',
        enabled: true,
        min_severity: 'medium',
        min_confidence: 'high',
        categories: ['access'],
        project_ids: [],
        include_floor_types: true,
        include_derived: false,
        recipients: { kind: 'permission', permission: 'security.signals.view', roles: [], user_ids: [] },
        channels: ['bell', 'email'],
        rate_cap_per_hour: 30,
        digest_hour_utc: null,
      },
    });
  }, testTimeout(30_000));

  it('warns that narrowing a route raises route_narrowed, and that deleting one raises route_removed', async () => {
    const sent = serveRoutes([DEFAULT, AUDITORS]);
    await openRoutes();
    fireEvent.click(screen.getByTestId('security-route-edit-00000007-0000-4000-8001-000000000000'));
    const dialog = await screen.findByTestId('security-route-form');
    fireEvent.click(screen.getByTestId('security-route-channel-email-digest'));
    expect(within(dialog).getByTestId('security-route-weakening')).toHaveAttribute('data-kind', 'route_narrowed');
    fireEvent.click(confirmOf(dialog, 'Cancel'));
    await waitFor(() => expect(screen.queryByTestId('security-route-form')).toBeNull());

    fireEvent.click(screen.getByTestId('security-route-delete-00000007-0000-4000-8001-000000000000'));
    const confirm = await screen.findByTestId('security-route-delete-dialog');
    expect(confirm).toHaveTextContent('route_removed');
    fireEvent.click(confirmOf(confirm, 'Delete'));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ method: 'DELETE', path: '/console/security_signal_routes/00000007-0000-4000-8001-000000000000' });
  }, testTimeout(30_000));

  it('shows a reader the routes without a control', async () => {
    setActions(['audit_trail_view']);
    serveRoutes([DEFAULT, AUDITORS]);
    const routes = await openRoutes();
    expect(within(routes).queryByTestId('security-route-new')).toBeNull();
    expect(within(routes).queryByTestId(`security-route-edit-${DEFAULT.id}`)).toBeNull();
    expect(within(routes).queryByTestId('security-route-delete-00000007-0000-4000-8001-000000000000')).toBeNull();
  }, testTimeout(30_000));

  it('says the routes could not be read, never that there are none', async () => {
    server.use(http.get(ROUTES, () => HttpResponse.json({ error: 'down' }, { status: 500 })));
    await mountAdmin('/security/signals/rules', 0, 'security-rules');
    await waitFor(() => expect(screen.getByTestId('security-routes-table-error')).toBeInTheDocument(), { timeout: 15_000 });
    expect(screen.queryAllByTestId(/^security-route-row-/)).toHaveLength(0);
  }, testTimeout(30_000));
});

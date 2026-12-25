/**
 * Settings › Devices (ADR-0025 WP3): the caller's own native devices, through
 * the generated `auth` client and MSW.
 */
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { AppProviders } from '@/app/providers/AppProviders';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { DevicesContent } from './Devices';

const BASE = '/api/v2';
const LIST_PATH = `${BASE}/auth/native/devices`;
const DEVICE_PATH = `${BASE}/auth/native/devices/:deviceId`;

const PHONE = {
  id: '0b6c0d7e-0000-4000-8000-0000000000aa',
  client_id: 'com.example.mobile',
  client_name: 'Example Mobile',
  device_name: 'Pixel 9',
  platform: 'android',
  client_version: '2.1.0',
  created_at: '2026-09-01T10:00:00Z',
  last_seen_at: '2026-10-04T10:00:00Z',
  revoked_at: null,
  revoke_reason: null,
  kind: 'app',
  scopes: [] as string[],
  current: false,
  resource: null,
  default_project_id: null,
  default_project_name: null,
};

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
});

function mount() {
  return render(
    <AppProviders>
      <DevicesContent />
    </AppProviders>,
  );
}

describe('Settings › Devices', () => {
  it('shows an agent session with its scopes, and no token', async () => {
    const agent = {
      ...PHONE,
      id: 'agent-1',
      client_name: 'Example Agent',
      device_name: 'Laptop agent',
      kind: 'mcp',
      scopes: ['admin:people_access:read', 'admin:people_access:write'],
      resource: 'https://elitea.example/mcp/admin',
      access_token: 'must-not-show',
    };
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ devices: [agent, PHONE] })));
    const user = userEvent.setup();
    mount();
    const row = await screen.findByTestId('native-device-row-agent-1');
    expect(row).toHaveTextContent('Example Agent');
    expect(row).toHaveTextContent('MCP client');
    expect(row).toHaveTextContent('Allowed: admin:people_access:read, admin:people_access:write');
    expect(document.body).not.toHaveTextContent('must-not-show');
    expect(screen.getByTestId(`native-device-row-${PHONE.id}`)).not.toHaveTextContent('Allowed:');
    await user.click(within(row).getByRole('button', { name: 'Revoke Laptop agent' }));
    expect(await screen.findByTestId('native-device-revoke-dialog')).toHaveTextContent('Its next request is refused.');
  });

  it('lists the caller’s devices and revokes one after confirming', async () => {
    let devices = [PHONE];
    const revoked: string[] = [];
    server.use(
      http.get(LIST_PATH, () => HttpResponse.json({ devices })),
      http.delete(DEVICE_PATH, ({ params }) => {
        revoked.push(String(params['deviceId']));
        devices = [];
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const user = userEvent.setup();
    mount();

    const row = await screen.findByTestId(`native-device-row-${PHONE.id}`);
    expect(within(row).getByText('Pixel 9')).toBeVisible();
    expect(within(row).getByText('Example Mobile')).toBeVisible();
    expect(within(row).getByText('Android')).toBeVisible();
    expect(within(row).getByText('2.1.0')).toBeVisible();

    await user.click(within(row).getByRole('button', { name: 'Revoke Pixel 9' }));
    const dialog = await screen.findByTestId('native-device-revoke-dialog');
    expect(revoked).toEqual([]);
    await user.click(within(dialog).getByTestId('native-device-revoke-confirm'));

    await waitFor(() => expect(revoked).toEqual([PHONE.id]));
    // The list is re-read, so the revoked device leaves the page.
    expect(await screen.findByTestId('settings-devices-empty')).toBeVisible();
  });

  it('names the endpoint of a coding sign-in and the project it bills', async () => {
    const model = {
      ...PHONE,
      id: '0b6c0d7e-0000-4000-8000-0000000000bb',
      device_name: 'Agent on macOS',
      resource: 'https://elitea.example.test/llm',
      default_project_id: '00000007-0000-4000-8001-000000000000',
      default_project_name: 'Team Alpha',
    };
    const hidden = {
      ...model,
      id: '0b6c0d7e-0000-4000-8000-0000000000cc',
      device_name: 'Agent on Linux',
      default_project_name: null,
    };
    const project = {
      ...PHONE,
      id: '0b6c0d7e-0000-4000-8000-0000000000dd',
      device_name: 'Agent on Windows',
      resource: 'https://elitea.example.test/app/00000007-0000-4000-8001-000000000000/mcp',
    };
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ devices: [PHONE, model, hidden, project] })));
    mount();

    const modelRow = await screen.findByTestId(`native-device-row-${model.id}`);
    expect(within(modelRow).getByText('Model endpoint')).toBeVisible();
    expect(within(modelRow).getByText('Bills Team Alpha')).toBeVisible();
    // The name is the server's to give: without it only the id is shown.
    const hiddenRow = screen.getByTestId(`native-device-row-${hidden.id}`);
    expect(within(hiddenRow).getByText('Bills project 00000007-0000-4000-8001-000000000000')).toBeVisible();
    expect(within(hiddenRow).queryByText(/Team Alpha/)).not.toBeInTheDocument();
    const projectRow = screen.getByTestId(`native-device-row-${project.id}`);
    expect(within(projectRow).getByText('Project MCP server')).toBeVisible();
    expect(within(projectRow).queryByText(/Bills/)).not.toBeInTheDocument();
    // An application session has no endpoint.
    expect(within(screen.getByTestId(`native-device-row-${PHONE.id}`)).queryByText(/endpoint|server/i)).not.toBeInTheDocument();
  });

  it('explains how an app signs in when the caller has no devices', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ devices: [] })));
    mount();

    const empty = await screen.findByTestId('settings-devices-empty');
    expect(empty).toHaveTextContent('sign in with your workspace login');
  });

  it('reads 404 (no native client registered) as "none enabled yet", not as an error', async () => {
    let calls = 0;
    server.use(
      http.get(LIST_PATH, () => {
        calls += 1;
        return HttpResponse.json({ error: 'not_found' }, { status: 404 });
      }),
    );
    mount();

    const empty = await screen.findByTestId('settings-devices-empty');
    expect(empty).toHaveTextContent('once an administrator enables them');
    expect(screen.queryByText('Failed to load your devices.')).not.toBeInTheDocument();
    expect(calls).toBe(1);
  });
});

/**
 * Settings › General › Auto-discovery in chats (ADR-0080): the project's own
 * switch over `/elitea_core/project_chat_discovery`.
 *
 * What has to hold: the section shows the project's value (a project that
 * saved nothing is on); the project admin (`models.project_settings.edit`)
 * turns it off and on again; an editor sees it read-only; a refused write shows
 * the reason and the server's state again.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getGetRuntimeCapabilitiesQueryKey } from '@/shared/api/generated/toolkits/toolkits';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { server } from '@/test/setup';

import { ProjectGeneral } from './ProjectGeneral';

const BASE = '/api/v2';
const PROJECT = '00000007-0000-4000-8001-000000000000';

let enabled: boolean;
let reason: string | undefined;
let writes: unknown[];

function grant(permissions: readonly string[]) {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () =>
      HttpResponse.json(permissions.map((name) => ({ name, enabled: true }))),
    ),
  );
}

function mount(client = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  renderWithTheme(
    <QueryClientProvider client={client}>
      <ProjectGeneral projectId={PROJECT} projectName="Team Alpha" />
    </QueryClientProvider>,
  );
}

function section(): HTMLElement {
  return screen.getByTestId('chat-discovery-section');
}

beforeEach(() => {
  writes = [];
  enabled = true;
  reason = undefined;
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/project_info/prompt_lib/:projectId/project-info`, () =>
      HttpResponse.json({ name: 'Demo', icon_meta: null, teammates_count: 3 }),
    ),
    http.get(`${BASE}/elitea_core/project_cloud_executor/prompt_lib/:projectId`, () =>
      HttpResponse.json({
        project_id: PROJECT, platform_enabled: false, project_default_enabled: false,
        explicit: null, source: 'default', enabled: false,
      }),
    ),
    http.get(`${BASE}/elitea_core/runtime_capabilities`, () =>
      HttpResponse.json(reason === undefined ? {} : { chat_discovery: { available: false, reason } }),
    ),
    http.get(`${BASE}/elitea_core/project_chat_discovery/prompt_lib/:projectId`, () =>
      HttpResponse.json({ project_id: PROJECT, enabled }),
    ),
    http.put(`${BASE}/elitea_core/project_chat_discovery/prompt_lib/:projectId`, async ({ request }) => {
      const body = (await request.json()) as { enabled: boolean };
      writes.push(body);
      enabled = body.enabled;
      return HttpResponse.json({ project_id: PROJECT, enabled });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

const SWITCH = 'Allow Auto-discovery in this project';

describe('Settings › General — Auto-discovery in chats', () => {
  it('lets the project admin turn it off and on again', async () => {
    grant(['models.project_settings.edit', 'models.project_context.edit']);
    const user = userEvent.setup();
    mount();

    const toggle = await within(section()).findByRole('switch', { name: SWITCH });
    await waitFor(() => expect(toggle).toBeEnabled());
    expect(toggle).toBeChecked();

    await user.click(toggle);
    await waitFor(() => expect(within(section()).getByRole('switch', { name: SWITCH })).not.toBeChecked());
    await user.click(within(section()).getByRole('switch', { name: SWITCH }));
    await waitFor(() => expect(writes).toEqual([{ enabled: false }, { enabled: true }]));
    await waitFor(() => expect(within(section()).getByRole('switch', { name: SWITCH })).toBeChecked());
  });

  it('shows an editor the value read-only', async () => {
    enabled = false;
    grant(['models.project_context.edit', 'models.project_context.view']);
    mount();

    const toggle = await within(section()).findByRole('switch', { name: SWITCH });
    expect(toggle).toBeDisabled();
    expect(toggle).not.toBeChecked();
    expect(within(section()).getByText('Only a project admin can change this.')).toBeInTheDocument();
  });

  it('says why a refused write failed and shows the server value again', async () => {
    grant(['models.project_settings.edit']);
    server.use(
      http.put(`${BASE}/elitea_core/project_chat_discovery/prompt_lib/:projectId`, () =>
        HttpResponse.json({ error: 'forbidden' }, { status: 403 }),
      ),
    );
    const user = userEvent.setup();
    mount();

    const toggle = await within(section()).findByRole('switch', { name: SWITCH });
    await waitFor(() => expect(toggle).toBeEnabled());
    await user.click(toggle);

    expect(await within(section()).findByText('You do not have permission to change this setting.')).toBeInTheDocument();
    await waitFor(() => expect(within(section()).getByRole('switch', { name: SWITCH })).toBeChecked());
  });

  it('reads the project\'s runtime capabilities again after a save, so the chat button follows at once', async () => {
    grant(['models.project_settings.edit']);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const key = getGetRuntimeCapabilitiesQueryKey({ project_id: PROJECT });
    const user = userEvent.setup();
    mount(client);

    const toggle = await within(section()).findByRole('switch', { name: SWITCH });
    await waitFor(() => expect(toggle).toBeEnabled());
    await waitFor(() => expect(client.getQueryState(key)?.status).toBe('success'));
    const before = client.getQueryState(key)?.dataUpdateCount ?? 0;
    await user.click(toggle);
    await waitFor(() => expect(writes).toEqual([{ enabled: false }]));
    // Invalidating an active query refetches it: its data was updated again.
    await waitFor(() => expect(client.getQueryState(key)?.dataUpdateCount).toBeGreaterThan(before));
  });

  it('shows the switch disabled, with the reason, when an administrator ended it for the installation', async () => {
    reason = 'platform_forbidden';
    grant(['models.project_settings.edit']);
    mount();

    const toggle = await within(section()).findByRole('switch', { name: SWITCH });
    expect(await within(section()).findByText(/switched Auto-discovery off for the whole installation/)).toBeInTheDocument();
    expect(toggle).toBeDisabled();
  });
});

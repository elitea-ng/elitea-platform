/**
 * Settings › General › Security signal excerpts (ADR-0058 decision 7, story
 * E7.2a): the project's excerpt switch over `/elitea_core/security_content`.
 *
 * What has to hold: the section is shown only to the project admin
 * (`models.project_settings.edit`, which both routes need); the switch is
 * off by default; the admin can turn it on and off, and each write sends
 * exactly `{ excerpt_enabled }`; while the platform ceiling does not allow
 * an excerpt the section says so and the switch cannot be turned on.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { getGetProjectSecurityContentResponseMock } from '@/shared/api/generated/settings/settings.msw';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { server } from '@/test/setup';

import { ProjectGeneral } from './ProjectGeneral';

const BASE = '/api/v2';

let available: boolean;
let enabled: boolean;
let writes: unknown[];

function grant(permissions: readonly string[]) {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () =>
      HttpResponse.json(permissions.map((name) => ({ name, enabled: true }))),
    ),
  );
}

function mount() {
  renderWithTheme(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ProjectGeneral projectId={'00000007-0000-4000-8001-000000000000'} projectName="Team Alpha" />
    </QueryClientProvider>,
  );
}

function body() {
  return { ...getGetProjectSecurityContentResponseMock(), excerpt_enabled: enabled, excerpt_available: available };
}

beforeEach(() => {
  writes = [];
  available = true;
  enabled = getGetProjectSecurityContentResponseMock().excerpt_enabled;
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/project_info/prompt_lib/:projectId/project-info`, () =>
      HttpResponse.json({ name: 'Demo', icon_meta: null, teammates_count: 3 }),
    ),
    http.get(`${BASE}/elitea_core/security_content/prompt_lib/:projectId`, () => HttpResponse.json(body())),
    http.put(`${BASE}/elitea_core/security_content/prompt_lib/:projectId`, async ({ request }) => {
      const sent = (await request.json()) as { excerpt_enabled: boolean };
      writes.push(sent);
      enabled = sent.excerpt_enabled;
      return HttpResponse.json(body());
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

function excerptSwitch(): HTMLElement {
  return within(screen.getByTestId('excerpt-section')).getByRole('switch', { name: 'Send excerpts for this project' });
}

describe('Settings › General — security signal excerpts', () => {
  it('is off by default and lets the project admin turn it on and off', async () => {
    grant(['models.project_settings.edit']);
    const user = userEvent.setup();
    mount();

    await screen.findByTestId('excerpt-switch');
    expect(excerptSwitch()).not.toBeChecked();
    expect(excerptSwitch()).toBeEnabled();
    expect(screen.getByText(/With one administrator, this is the same person/)).toBeInTheDocument();

    await user.click(excerptSwitch());
    await waitFor(() => {
      expect(excerptSwitch()).toBeChecked();
    });
    await waitFor(() => {
      expect(excerptSwitch()).toBeEnabled();
    });
    await user.click(excerptSwitch());
    await waitFor(() => {
      expect(writes).toEqual([{ excerpt_enabled: true }, { excerpt_enabled: false }]);
    });
    await waitFor(() => {
      expect(excerptSwitch()).not.toBeChecked();
    });
  });

  it('is not shown without models.project_settings.edit', async () => {
    grant(['models.project_context.edit', 'models.project_context.view']);
    mount();

    await screen.findByTestId('cloud-executor-section');
    expect(screen.queryByTestId('excerpt-section')).not.toBeInTheDocument();
  });

  it('cannot be turned on while the platform ceiling does not allow an excerpt', async () => {
    available = false;
    grant(['models.project_settings.edit']);
    mount();

    expect(await screen.findByText(/does not allow excerpts now/)).toBeInTheDocument();
    expect(excerptSwitch()).toBeDisabled();
    expect(writes).toEqual([]);
  });

  it('says why when the server refuses turning it on', async () => {
    grant(['models.project_settings.edit']);
    server.use(
      http.put(`${BASE}/elitea_core/security_content/prompt_lib/:projectId`, async ({ request }) => {
        writes.push(await request.json());
        available = false;
        return HttpResponse.json({ error: 'conflict' }, { status: 409 });
      }),
    );
    const user = userEvent.setup();
    mount();

    await screen.findByTestId('excerpt-switch');
    await user.click(excerptSwitch());
    expect(await screen.findByText(/so the switch cannot be turned on/)).toBeInTheDocument();
    await waitFor(() => {
      expect(excerptSwitch()).not.toBeChecked();
    });
    expect(writes).toEqual([{ excerpt_enabled: true }]);
  });

  it('can still be turned off while the ceiling does not allow an excerpt', async () => {
    available = false;
    enabled = true;
    grant(['models.project_settings.edit']);
    const user = userEvent.setup();
    mount();

    await screen.findByText(/does not allow excerpts now/);
    expect(excerptSwitch()).toBeChecked();
    await user.click(excerptSwitch());
    await waitFor(() => {
      expect(writes).toEqual([{ excerpt_enabled: false }]);
    });
  });
});

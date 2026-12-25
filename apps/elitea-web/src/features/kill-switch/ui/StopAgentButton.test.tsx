/**
 * The agent page's Stop agent action (ADR-0041 decision 1): shown only with
 * safety.suspend in the project, sends an agent suspension with a reason,
 * then shows the stopped state with Resume.
 */
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';

import { StopAgentButton } from './StopAgentButton';

const BASE = '/api/v2';

let active: Record<string, unknown>[];
let creates: unknown[];
let resumes: string[];

function serve(granted: readonly string[]): void {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () =>
      HttpResponse.json(granted.map((name) => ({ name, enabled: true }))),
    ),
    http.get(`${BASE}/elitea_core/execution_suspensions/prompt_lib/:projectId`, () =>
      HttpResponse.json({ suspensions: active }),
    ),
    http.post(`${BASE}/elitea_core/execution_suspensions/prompt_lib/:projectId`, async ({ request }) => {
      const body = (await request.json()) as Record<string, unknown>;
      creates.push(body);
      const row = { id: '00000003-0000-4000-8001-000000000000', scope: 'agent', project_id: '00000007-0000-4000-8001-000000000000', application_id: '00000031-0000-4000-8001-000000000000', reason: body['reason'], active: true };
      active = [row];
      return HttpResponse.json(row, { status: 201 });
    }),
    http.post(`${BASE}/elitea_core/execution_suspensions/prompt_lib/:projectId/:id`, ({ params }) => {
      resumes.push(String(params['id']));
      active = [];
      return HttpResponse.json({ id: '00000003-0000-4000-8001-000000000000', active: false });
    }),
  );
}

function renderButton(onError = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderWithTheme(
    <QueryClientProvider client={client}>
      <StopAgentButton projectId={'00000007-0000-4000-8001-000000000000'} applicationId={'00000031-0000-4000-8001-000000000000'} onError={onError} />
    </QueryClientProvider>,
  );
  return onError;
}

beforeEach(() => {
  active = [];
  creates = [];
  resumes = [];
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('StopAgentButton', () => {
  it('is hidden without safety.suspend', async () => {
    serve(['models.applications.applications.update']);
    renderButton();
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByTestId('stop-agent-button')).not.toBeInTheDocument();
  });

  it('stops the agent with a reason and then offers Resume', async () => {
    serve(['safety.suspend']);
    const user = userEvent.setup();
    renderButton();

    await user.click(await screen.findByTestId('stop-agent-button'));
    expect(screen.getByTestId('stop-agent-confirm')).toBeDisabled();
    await user.type(screen.getByTestId('stop-agent-reason'), 'loops on customers');
    await user.click(screen.getByTestId('stop-agent-confirm'));

    expect(await screen.findByTestId('agent-stopped-chip')).toHaveTextContent('Agent stopped');
    expect(creates).toEqual([{ scope: 'agent', application_id: '00000031-0000-4000-8001-000000000000', reason: 'loops on customers' }]);

    await user.click(screen.getByRole('button', { name: 'Resume agent' }));
    await waitFor(() => {
      expect(resumes).toEqual(['00000003-0000-4000-8001-000000000000:resume']);
    });
    expect(await screen.findByTestId('stop-agent-button')).toBeInTheDocument();
  });

  it('shows a project-wide stop without an agent Resume', async () => {
    serve(['safety.suspend']);
    active = [{ id: '00000009-0000-4000-8001-000000000000', scope: 'project', project_id: '00000007-0000-4000-8001-000000000000', application_id: null, reason: 'incident', active: true }];
    renderButton();

    expect(await screen.findByTestId('agent-stopped-chip')).toHaveTextContent('Project stopped');
    expect(screen.queryByRole('button', { name: 'Resume agent' })).not.toBeInTheDocument();
  });

  // #2026: the stopped state must not rely on the theme's default chip colours,
  // which left "Agent stopped" a pale tint on the light theme.
  it('draws the stopped chip and the stop button from the error colour, outlined', async () => {
    serve(['safety.suspend']);
    renderButton();
    // MUI 9 sets variant and colour as separate classes (no compound `outlinedError`).
    const button = await screen.findByTestId('stop-agent-button');
    expect(button).toHaveClass('MuiButton-outlined', 'MuiButton-colorError');
    // The red of the theme's outlined error button, not one of its own.
    expect(rulesOf(button)).toMatch(/[^-]color:\s*var\(--[\w-]*role-danger/);
    expect(rulesOf(button)).not.toMatch(/[^-]color:\s*var\(--[\w-]*error-main/);

    active = [{ id: '00000003-0000-4000-8001-000000000000', scope: 'agent', project_id: '00000007-0000-4000-8001-000000000000', application_id: '00000031-0000-4000-8001-000000000000', reason: 'r', active: true }];
    renderButton();
    const chip = await screen.findByTestId('agent-stopped-chip');
    expect(chip).toHaveClass('MuiChip-outlined');
    expect(rulesOf(chip)).toMatch(/[^-]color:\s*var\(--[\w-]*role-danger/);
  });
});

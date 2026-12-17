/**
 * #3950: a Remote MCP saved with a name and no URL was created, and its page
 * opened on a tool list that could never load. Save stays clickable on this
 * form (#3777 decided that: only the name gates on the page), so the server
 * refuses the save, and its field error has to land under URL with the page
 * still on the create form.
 *
 * No `deps` override: the page reaches its own `useToolkitCreate()`, so the
 * refusal is the real `EliteaApiError` a 400 produces.
 */
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { CreateToolkit } from '../CreateToolkit';
import { renderToolkitsRoute } from './testRouter';

/** The sentence `settings_validation.go`'s `refuseMissingMCPURL` sends. */
const SERVER_SENTENCE = 'Enter the URL of the MCP server.';
/** What the form shows for `missing_url`: the tool-list banner's sentence for the same condition (issue 3954). */
const MISSING_URL = 'This MCP has no server URL. Add the URL in the configuration and save.';

const MCP_SCHEMA = {
  title: 'mcp',
  type: 'object',
  name_required: true,
  required: ['url'],
  metadata: { label: 'Remote MCP' },
  properties: {
    url: { type: 'string', title: 'URL', description: 'MCP server HTTP URL' },
    selected_tools: { type: 'array', items: { type: 'string' }, args_schemas: {} },
  },
};

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('issue 3950: a Remote MCP saved without a URL', () => {
  it('shows the server refusal under URL and stays on the create form', async () => {
    let creates = 0;
    let sentSettings: unknown;
    server.use(
      http.get('/api/v2/elitea_core/platform_settings/prompt_lib', () => HttpResponse.json({ mcp_enabled: true, mcp_in_menu_enabled: true })),
      http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ mcp: MCP_SCHEMA })),
      http.get('/api/v2/elitea_core/tools/prompt_lib/:projectId', () => HttpResponse.json({ rows: [], total: 0 })),
      http.get('/api/v2/configurations/configurations/:projectId', () => HttpResponse.json({ items: [], total: 0, shared: { items: [], total: 0 } })),
      http.get('/api/v2/configurations/available/', () => HttpResponse.json([])),
      http.get('/api/v2/configurations/models/:projectId', () => HttpResponse.json({ items: [], total: 0 })),
      http.post('/api/v2/elitea_core/tools/prompt_lib/:projectId', async ({ request }) => {
        creates += 1;
        sentSettings = ((await request.json()) as { readonly settings?: unknown }).settings;
        return HttpResponse.json(
          {
            error: 'the MCP needs a server URL',
            valid: false,
            settings_errors: [{ loc: ['settings', 'url'], msg: SERVER_SENTENCE, type: 'value_error', code: 'missing_url' }],
          },
          { status: 400 },
        );
      }),
    );
    const user = userEvent.setup({ delay: null });

    const { router } = renderToolkitsRoute(<CreateToolkit isMCP />, '/mcps/create', { projectId: 'proj-1', instantTransitions: true });

    await user.click(await screen.findByRole('button', { name: 'Remote MCP' }));
    await user.type(await screen.findByRole('textbox', { name: /toolkit name/i }), 'QA5-J1-nourl');
    const save = await screen.findByRole('button', { name: /^Save$/i });
    await waitFor(() => expect(save).toBeEnabled());
    await user.click(save);

    expect(await screen.findByText(MISSING_URL)).toBeInTheDocument();
    expect(creates).toBe(1);
    expect(sentSettings).not.toHaveProperty('url');
    expect(screen.getByRole('textbox', { name: /^URL/ })).toHaveAttribute('aria-invalid', 'true');
    expect(screen.queryByText('Failed to create the toolkit.')).not.toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/mcps/create');
  }, testTimeout(30_000));
});

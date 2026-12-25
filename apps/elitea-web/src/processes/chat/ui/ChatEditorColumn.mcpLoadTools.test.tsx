/**
 * Issue 3538: in a chat, "+" > MCPs > Create MCP opens the inline toolkit editor, and with a Remote MCP URL filled in
 * Load Tools stayed disabled. The chat's editor rendered the form with none of the slots the Toolkits page passes
 * (`useMcpLoadTools`), so `canLoadTools` was undefined. This drives the chat's real editor column.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { SocketClientContext } from '@/shared/api/socket/client';
import { createTestSocketClient } from '@/shared/api/socket/testing';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { ChatEditorColumn, type ChatEditorColumnProps } from './ChatEditorColumn';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const PROJECT = '00000005-0000-4000-8001-000000000000';

const schema = {
  title: 'mcp', type: 'object', metadata: { label: 'Remote MCP' },
  properties: {
    url: { type: 'string', title: 'URL' },
    selected_tools: { type: 'array', items: { type: 'string', enum: [] } },
  },
};

function props(): ChatEditorColumnProps {
  return {
    agent: {
      isEditing: false,
      agentForEditor: undefined,
      editAgent: { isCreateMode: false, onCloseAgentEditor: vi.fn() },
      agentCreation: { onAgentCreated: vi.fn() },
      config: { renderConfigurationForm: () => null, onSaveVersion: undefined, isSavingVersion: false, isConfigurationDirty: false },
    },
    pipeline: {
      isEditing: false,
      editPipeline: { editingPipeline: undefined, isPipelineCreateMode: false, onClosePipelineEditor: vi.fn() },
      pipelineCreation: { onPipelineCreated: vi.fn() },
      config: { renderConfigurationPanels: () => ({ tools: null }), onSaveVersion: undefined, isSavingVersion: false, isConfigurationDirty: false, saveError: undefined, clearSaveError: vi.fn() },
    },
    toolkit: {
      isEditing: true,
      // What "+" > MCPs > Create MCP opens: the editor in create mode for an MCP.
      editToolkit: { editingToolkit: { isCreating: true, isMCP: true }, onCloseToolkitEditor: vi.fn() },
      toolkitCreation: { onToolkitCreated: vi.fn() },
      toolkitWriteDeps: { createToolkit: vi.fn(), saveToolkit: vi.fn() },
    },
  };
}

function renderColumn(): void {
  const rootRoute = createRootRoute({
    component: () => (
      <SocketClientContext.Provider value={createTestSocketClient()}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <ChatEditorColumn {...props()} />
        </ThemeProvider>
      </SocketClientContext.Provider>
    ),
  });
  const router = createRouter({
    routeTree: rootRoute,
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => PROJECT } },
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

/** A cheap text probe first, then one role query (see `pages/toolkits/__tests__/mcpDiscoveryWiring.test.tsx`). */
async function findButton(name: string): Promise<HTMLElement> {
  await screen.findAllByText(name, { selector: 'button, button *' });
  return screen.getByRole('button', { name });
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('/api/v2/elitea_core/platform_settings/prompt_lib', () => HttpResponse.json({ mcp_enabled: true, mcp_in_menu_enabled: true })),
    http.get('/api/v2/elitea_core/toolkits/prompt_lib/:projectId', () => HttpResponse.json({ mcp: schema })),
    http.get('/api/v2/configurations/configurations/:projectId', () => HttpResponse.json({ items: [], total: 0, shared: { items: [], total: 0 } })),
    http.get('/api/v2/configurations/available/', () => HttpResponse.json([])),
    http.get('/api/v2/configurations/models/:projectId', () => HttpResponse.json({ items: [], total: 0 })),
    http.get('/api/v2/auth/permissions/prompt_lib/:projectId', () => HttpResponse.json([])),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('the chat inline editor for a new Remote MCP (issue 3538)', () => {
  it('enables Load Tools once the URL is filled, and lists the server tools', async () => {
    let requests = 0;
    server.use(http.post(`/api/v2/elitea_core/mcp_sync_tools/prompt_lib/${PROJECT}`, () => {
      requests++;
      return HttpResponse.json({ success: true, tools: [{ name: 'read_wiki_structure', inputSchema: { type: 'object' } }] });
    }));
    renderColumn();
    const user = userEvent.setup({ delay: null });

    await user.click(await findButton('Remote MCP'));
    const url = await screen.findByRole('textbox', { name: 'URL' });
    await user.click(url);
    await user.paste('https://mcp.deepwiki.com/mcp');

    const loadTools = await findButton('Load Tools');
    await waitFor(() => expect(loadTools).toBeEnabled());
    await user.click(loadTools);
    await waitFor(() => expect(requests).toBe(1));
    expect(await screen.findByText('Read wiki structure')).toBeInTheDocument();
  });
});

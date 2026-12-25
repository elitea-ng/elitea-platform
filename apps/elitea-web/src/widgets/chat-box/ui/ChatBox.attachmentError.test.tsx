/**
 * Issue 3561 through the REAL `ChatBox`: a refused file shows the composer's
 * attachment alert, naming the file and the reason. The slot builder and
 * `PlusChatButton` tests pin the forwarding; this pins that the alert is
 * mounted and wired on both surfaces, the chat and the agent editor's test
 * chat. Only the network is substituted.
 */
import type { ReactElement } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { SocketClientContext } from '@/shared/api/socket/client';
import { createTestSocketClient } from '@/shared/api/socket/testing';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';
import { INTEGRATION_TIMEOUT_MS } from '@/test/timeouts';

import ChatBox from './ChatBox';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const UUID = '00000000-0000-4000-8000-000000003561';
const USER = { id: '900', entity_name: 'user', entity_meta: { id: '00000006-0000-4000-8001-000000000000' }, meta: { user_name: 'Reader' } };
const AGENT = { id: '901', entity_name: 'application', entity_meta: { id: '00000144-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', name: 'Agent B' }, entity_settings: { version_id: '00000165-0000-4000-8001-000000000000' } };
const CONVERSATION = { id: '00003561-0000-4000-8001-000000000000', uuid: UUID, name: 'Attachments', participants: [USER, AGENT], message_groups: [] };
const APPLICATION = { id: '00000144-0000-4000-8001-000000000000', name: 'Agent B', versions: [{ id: '165', name: 'base' }],
  version_details: { id: '165', meta: { internal_tools: ['attachments'] }, tools: [] } };

let registry: TestEventSourceRegistry;
let scrollIntoView: PropertyDescriptor | undefined;

beforeEach(() => {
  registry = installTestEventSource();
  vi.stubGlobal('elitea_ui_config', { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: 'public' });
  scrollIntoView = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollIntoView');
  Object.defineProperty(Element.prototype, 'scrollIntoView', { configurable: true, writable: true, value: vi.fn() });
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/elitea_core/application/prompt_lib/00000002-0000-4000-8001-000000000000/:id', () => HttpResponse.json(APPLICATION)),
    http.get('*/configurations/models/00000002-0000-4000-8001-000000000000', () => HttpResponse.json({ items: [{ name: 'fixture-model', project_id: '00000002-0000-4000-8001-000000000000', default: true }], default_model_name: 'fixture-model' })),
    // Only PDF is served, so an .exe is refused by type.
    http.get('*/elitea_core/index_types/prompt_lib/00000002-0000-4000-8001-000000000000', () => HttpResponse.json({ items: [], total: 0, document_types: { pdf: 'application/pdf' } })),
    http.get('*/configurations/tts_voices/*', () => HttpResponse.json({ items: [] })),
  );
});

afterEach(() => {
  if (scrollIntoView === undefined) Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
  else Object.defineProperty(Element.prototype, 'scrollIntoView', scrollIntoView);
  registry.restore();
  vi.unstubAllGlobals();
  resetConfigForTests();
  resetGeneratedClient();
});

function renderChat(isAgentsPage: boolean): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  const socketClient = createTestSocketClient();
  function Root(): ReactElement {
    return (
      <QueryClientProvider client={queryClient}>
        <SocketClientContext.Provider value={socketClient}>
          <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
            <ChatBox projectId={'00000002-0000-4000-8001-000000000000'} conversation={{ active: CONVERSATION }} participant={{ active: AGENT }} isAgentsPage={isAgentsPage}
              user={{ id: '00000006-0000-4000-8001-000000000000', name: 'Reader', avatar: '' }} setChatHistory={() => {}} />
          </ThemeProvider>
        </SocketClientContext.Provider>
      </QueryClientProvider>
    );
  }
  const router = createRouter({
    routeTree: createRootRoute({ component: Root }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => '2' } },
  });
  render(<RouterProvider router={router} />);
}

/** `input.files` is read-only in jsdom, so the picked set is installed directly. */
async function pick(file: File): Promise<void> {
  const input = await waitFor(() => {
    const found = document.querySelector<HTMLInputElement>('input[type="file"]');
    if (found === null) throw new Error('Expected a file input');
    return found;
  });
  Object.defineProperty(input, 'files', { configurable: true, value: [file] });
  fireEvent.change(input);
}

const EXE = new File(['MZ'], 'qa5-installer.exe', { type: 'application/x-msdownload' });

it('names a refused file in the chat composer alert', async () => {
  const user = userEvent.setup();
  renderChat(false);
  await user.click(await screen.findByTestId('plus-menu-button'));
  await screen.findByTestId('plus-menu-attachments');
  await pick(EXE);

  const alert = await screen.findByTestId('chat-attachment-error');
  expect(alert).toHaveTextContent('"qa5-installer.exe" is not a supported file type.');
}, INTEGRATION_TIMEOUT_MS);

it('names a refused file on the agent editor test chat paperclip', async () => {
  renderChat(true);
  await screen.findByTestId('chat-message-input');
  await pick(EXE);

  const alert = await screen.findByTestId('chat-attachment-error');
  expect(alert).toHaveTextContent('qa5-installer.exe');
}, INTEGRATION_TIMEOUT_MS);

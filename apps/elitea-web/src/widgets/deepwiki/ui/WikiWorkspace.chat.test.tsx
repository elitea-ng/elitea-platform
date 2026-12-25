/**
 * The workspace's chat entry points (issue 3990), wired end to end: the
 * header's Ask opens the docked chat about the whole wiki, a heading's Ask
 * opens it about that section with a question ready, the page's model slot
 * and full-height hand-off reach the panel, and `openOnLoad` (back from the
 * full-height page) opens it on arrival.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { RepositoryIdentity, ToolkitSettings, WikiManifest } from '@/entities/wiki';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { WikiWorkspace, type WikiWorkspaceProps } from './WikiWorkspace';

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const WIKI_ID = 'acme--svc--main';
const IDENTITY: RepositoryIdentity = { repository: 'acme/svc', branch: null };
const SETTINGS: ToolkitSettings = { repository: 'acme/svc', branch: 'main', llm_model: 'gpt-5' };
const PAGE_KEY = `${WIKI_ID}/wiki_pages/ops/deploy.md`;
const MANIFEST: WikiManifest = {
  wiki_id: WIKI_ID,
  wiki_title: 'Service Wiki',
  wiki_version_id: 'v1',
  repository: 'acme/svc',
  branch: 'main',
  pages: [PAGE_KEY],
};

beforeEach(() => {
  window.localStorage.clear();
  Element.prototype.scrollIntoView = function scrollIntoView() {
    return undefined;
  };
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket`, () =>
      HttpResponse.json({
        objects: [
          { key: `${WIKI_ID}/wiki_manifest_v1.json`, size_bytes: 10 },
          { key: PAGE_KEY, size_bytes: 10 },
        ],
      }),
    ),
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket/*`, ({ params }) =>
      String(params['0']).endsWith('.json')
        ? HttpResponse.json(MANIFEST)
        : HttpResponse.text('# Deploy\n\nIntro.\n\n## Rollout steps\n\nShip it carefully.'),
    ),
    http.get(`${BASE}/elitea_core/conversations/prompt_lib/:projectId`, () => HttpResponse.json({ total: 0, rows: [] })),
  );
});
afterEach(() => {
  resetGeneratedClient();
});

function show(chat?: WikiWorkspaceProps['chat']) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <WikiWorkspace projectId={'00000007-0000-4000-8001-000000000000'} identity={IDENTITY} toolkitId={'00000042-0000-4000-8001-000000000000'} settings={SETTINGS} toolkit={{ id: '00000042-0000-4000-8001-000000000000' }} chat={chat} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

describe('the workspace chat', () => {
  it("opens about the whole wiki from the header's Ask, with the page's model picker", async () => {
    const user = userEvent.setup();
    show({ llmModel: '', modelPicker: <span>Default (gpt-5)</span> });
    await user.click(await screen.findByRole('button', { name: 'Ask about this repository' }));
    const drawer = await screen.findByTestId('wiki-chat-drawer');
    expect(within(drawer).getByTestId('wiki-chat-scope')).toHaveTextContent('Whole wiki');
    expect(within(drawer).getByTestId('wiki-chat-model')).toHaveTextContent('Default (gpt-5)');
  });

  it("opens about a section from its heading's Ask, the question in the composer", async () => {
    const user = userEvent.setup();
    show();
    const heading = await screen.findByRole('heading', { name: /Rollout steps/ });
    await user.click(within(heading).getByTestId('markdown-heading-ask'));
    const drawer = await screen.findByTestId('wiki-chat-drawer');
    expect(within(drawer).getByTestId('wiki-chat-scope')).toHaveTextContent('This page › Rollout steps');
    expect(within(drawer).getByTestId('wiki-chat-input')).toHaveValue('Explain Rollout steps');
    // Removing the chip goes back to the whole wiki.
    await user.click(within(drawer).getByTestId('wiki-chat-scope-clear'));
    await waitFor(() => {
      expect(within(drawer).getByTestId('wiki-chat-scope')).toHaveTextContent('Whole wiki');
    });
  });

  it('opens on arrival when the page asks for it, and hands the conversation to the full-height page', async () => {
    const onExpand = vi.fn();
    show({ llmModel: '', modelPicker: null, onExpand, openOnLoad: true });
    const drawer = await screen.findByTestId('wiki-chat-drawer');
    expect(drawer).toBeVisible();
    await userEvent.setup().click(within(drawer).getByTestId('wiki-chat-expand'));
    expect(onExpand).toHaveBeenCalledWith(undefined);
  });
});

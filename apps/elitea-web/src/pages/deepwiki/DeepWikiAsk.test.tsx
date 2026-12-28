/**
 * `/deepwiki/$toolkitId/ask` (issue 3990), from the page down: the toolkit is
 * resolved, the open version pins the chat, the session list and the URL
 * agree, and the chosen model reaches the provider.
 *
 * Page level on purpose: the Inventory port shipped a page whose composition
 * nothing executed, and the coverage gate found it before a reviewer did.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { DeepWikiAsk, type DeepWikiAskProps } from './DeepWikiAsk';

const BASE = 'http://elitea.test/api/v2';
const TOOLKIT_ROUTE = `${BASE}/elitea_core/tool/prompt_lib/:projectId/:toolkitId`;
const LIST_ROUTE = `${BASE}/artifacts/objects/:projectId/:bucket`;
const OBJECT_ROUTE = `${BASE}/artifacts/objects/:projectId/:bucket/*`;
const MANIFEST = {
  wiki_id: 'acme--notes-service--main',
  wiki_version_id: 'v-1',
  wiki_title: 'notes-service (main)',
  repository: 'acme/notes-service',
  branch: 'main',
  pages: ['wiki_pages/overview/main-page.md'],
};
const MANIFEST_KEY = `${MANIFEST.wiki_id}/wiki_manifest_1.json`;
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

let sent: Record<string, unknown>[] = [];

function serveWiki(conversations: readonly { id: string; name: string; key: string }[] = []): void {
  server.use(
    http.get(TOOLKIT_ROUTE, () =>
      HttpResponse.json({ id: '00000042-0000-4000-8001-000000000000', name: 'Notes wiki', type: 'wikis', settings: { repository: 'acme/notes-service', branch: 'main', llm_model: 'gpt-5' } }),
    ),
    http.get(LIST_ROUTE, () => HttpResponse.json({ objects: [{ key: MANIFEST_KEY, size_bytes: 1 }] })),
    http.get(OBJECT_ROUTE, ({ params }) =>
      String(params['0']) === MANIFEST_KEY ? HttpResponse.json(MANIFEST) : HttpResponse.text('# page'),
    ),
    http.get(`${BASE}/elitea_core/conversations/prompt_lib/:projectId`, () =>
      HttpResponse.json({
        total: conversations.length,
        rows: conversations.map((row) => ({ id: row.id, name: row.name, meta: { wiki_chat_key: row.key } })),
      }),
    ),
    http.get(`${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`, ({ params }) =>
      HttpResponse.json({
        message_groups: [
          {
            reply_to_id: '00000001-0000-4000-8001-000000000000',
            message_items: [{ item_type: 'text_message', item_details: { content: `Answer in ${String(params['conversationId'])}` } }],
          },
          { message_items: [{ item_type: 'text_message', item_details: { content: 'A question' } }] },
        ],
      }),
    ),
    http.get(`${BASE}/configurations/models/:projectId`, () =>
      HttpResponse.json({ total: 1, items: [{ name: 'claude-sonnet', project_id: '00000007-0000-4000-8001-000000000000', display_name: 'Sonnet' }] }),
    ),
    http.post(`${BASE}/deepwiki/tools/:projectId/:toolkit/:tool/invoke`, async ({ request }) => {
      sent.push(((await request.json()) as { parameters: Record<string, unknown> }).parameters);
      return HttpResponse.json({ invocation_id: 'inv-1' });
    }),
    http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () =>
      HttpResponse.json({ status: 'InProgress' }),
    ),
  );
}

/** A screen wide enough for the session column (`md` and up). */
function wideScreen(): void {
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (query: string) => ({
      matches: query.includes('min-width'),
      media: query,
      onchange: null,
      addListener: () => undefined,
      removeListener: () => undefined,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
      dispatchEvent: () => false,
    }),
  });
}
const originalMatchMedia = Object.getOwnPropertyDescriptor(window, 'matchMedia');

beforeEach(() => {
  sent = [];
  window.localStorage.clear();
  window.sessionStorage.clear();
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
  if (originalMatchMedia === undefined) Reflect.deleteProperty(window, 'matchMedia');
  else Object.defineProperty(window, 'matchMedia', originalMatchMedia);
});

function show(overrides: Partial<DeepWikiAskProps> = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  const props: DeepWikiAskProps = {
    projectId: '00000007-0000-4000-8001-000000000000',
    toolkitId: '00000042-0000-4000-8001-000000000000',
    conversationId: undefined,
    onConversationChange: vi.fn(),
    onDock: vi.fn(),
    ...overrides,
  };
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <DeepWikiAsk {...props} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return props;
}

describe('DeepWikiAsk', () => {
  it('asks about the whole wiki, pinned to the open version, with the toolkit model', async () => {
    serveWiki();
    show();
    expect(await screen.findByTestId('wiki-chat-page')).toBeInTheDocument();
    expect(screen.getByText('notes-service (main)')).toBeVisible();
    expect(screen.getByTestId('wiki-chat-scope')).toHaveTextContent('Whole wiki');
    // The default row names the toolkit's own model.
    expect(screen.getByTestId('wiki-chat-model')).toHaveTextContent('Default (gpt-5)');

    const user = userEvent.setup();
    await user.type(screen.getByLabelText('Question'), 'What is it?');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    await waitFor(() => {
      expect(sent).toHaveLength(1);
    });
    expect(sent[0]).toMatchObject({ question: 'What is it?', llm_model: 'gpt-5' });
    expect(sent[0]).not.toHaveProperty('context_paths');
  });

  it('sends a model chosen in the picker with the next question', async () => {
    serveWiki();
    show();
    const user = userEvent.setup();
    await user.click(await screen.findByTestId('model-selector-name'));
    await user.click(await screen.findByRole('menuitemradio', { name: /Sonnet/ }));
    await user.type(screen.getByLabelText('Question'), 'And now?');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    await waitFor(() => {
      expect(sent).toHaveLength(1);
    });
    expect(sent[0]).toMatchObject({ llm_model: 'claude-sonnet', llm_settings: { model_name: 'claude-sonnet' } });
  });

  it('keeps the answer on screen and learns the new conversation id when the listing lags it', async () => {
    // The server files a new conversation after the answer has been served
    // (internal/providerhost/chathistory), so the listing right after the
    // answer may not have it yet. The page must neither wipe the answer with
    // that empty listing nor give up on putting the id in the URL.
    serveWiki();
    let listings = 0;
    server.use(
      http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () =>
        HttpResponse.json({ status: 'Completed', result: 'Filed later.' }),
      ),
      http.get(`${BASE}/elitea_core/conversations/prompt_lib/:projectId`, () => {
        listings += 1;
        const key = window.localStorage.getItem('el.deepwiki.chat.conversation.00000007-0000-4000-8001-000000000000.00000042-0000-4000-8001-000000000000') ?? '';
        // Before the question and right after the answer: nothing filed yet.
        const rows = listings <= 2 ? [] : [{ id: '00000095-0000-4000-8001-000000000000', name: 'Fresh', meta: { wiki_chat_key: key } }];
        return HttpResponse.json({ total: rows.length, rows });
      }),
      http.get(`${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`, () =>
        // The row is there but the answer is not written yet.
        HttpResponse.json({
          message_groups: [{ message_items: [{ item_type: 'text_message', item_details: { content: 'q' } }] }],
        }),
      ),
    );
    const props = show();
    const user = userEvent.setup();
    await user.type(await screen.findByLabelText('Question'), 'q');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    expect(await screen.findByText('Filed later.')).toBeVisible();
    await waitFor(
      () => {
        expect(props.onConversationChange).toHaveBeenCalledWith('00000095-0000-4000-8001-000000000000', { replace: true });
      },
      { timeout: 4000 },
    );
    expect(screen.getByText('Filed later.')).toBeVisible();
  });

  it('resumes the conversation in the URL, and lists it as the open one', async () => {
    serveWiki([
      { id: '00000091-0000-4000-8001-000000000000', name: 'Router questions', key: 'key-91' },
      { id: '00000092-0000-4000-8001-000000000000', name: 'Storage questions', key: 'key-92' },
    ]);
    wideScreen();
    const props = show({ conversationId: '00000092-0000-4000-8001-000000000000' });
    expect(await screen.findByText('Answer in 00000092-0000-4000-8001-000000000000')).toBeVisible();
    const list = screen.getByTestId('wiki-chat-session-list');
    await waitFor(() => {
      expect(within(list).getByText('Storage questions').closest('[data-conversation-id]')).toHaveAttribute('aria-current', 'page');
    });
    // The URL already names the open conversation: nothing to write back.
    expect(props.onConversationChange).not.toHaveBeenCalled();
  });

  it('resumes a linked conversation older than the listing reaches, by id', async () => {
    serveWiki([{ id: '00000091-0000-4000-8001-000000000000', name: 'Recent', key: 'key-91' }]);
    server.use(
      http.get(`${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`, ({ params, request }) => {
        const id = String(params['conversationId']);
        if (new URL(request.url).searchParams.get('messages_limit') === '0') {
          return id === '00000300-0000-4000-8001-000000000000'
            ? HttpResponse.json({
                id: '00000300-0000-4000-8001-000000000000',
                name: 'From last year',
                source: 'deepwiki',
                meta: { wiki_chat_key: 'key-300' },
                participants: [{ entity_name: 'toolkit', entity_meta: { id: '00000042-0000-4000-8001-000000000000' } }],
              })
            : HttpResponse.json({ error: 'not found' }, { status: 404 });
        }
        return HttpResponse.json({
          message_groups: [
            { reply_to_id: '00000001-0000-4000-8001-000000000000', message_items: [{ item_type: 'text_message', item_details: { content: `Answer in ${id}` } }] },
          ],
        });
      }),
    );
    wideScreen();
    const props = show({ conversationId: '00000300-0000-4000-8001-000000000000' });
    expect(await screen.findByText('Answer in 00000300-0000-4000-8001-000000000000')).toBeVisible();
    await waitFor(() => {
      expect(screen.getByText('From last year').closest('[data-conversation-id]')).toHaveAttribute('aria-current', 'page');
    });
    expect(props.onConversationChange).not.toHaveBeenCalled();
  });

  it('puts the conversation the browser holds in the URL, replacing the entry', async () => {
    serveWiki([{ id: '00000091-0000-4000-8001-000000000000', name: 'Router questions', key: 'key-91' }]);
    const props = show();
    // A browser that has never been here adopts the latest conversation.
    await waitFor(() => {
      expect(props.onConversationChange).toHaveBeenCalledWith('00000091-0000-4000-8001-000000000000', { replace: true });
    });
  });

  it('pushes a session chosen from the list, and a new conversation as no session', async () => {
    serveWiki([
      { id: '00000091-0000-4000-8001-000000000000', name: 'Router questions', key: 'key-91' },
      { id: '00000092-0000-4000-8001-000000000000', name: 'Storage questions', key: 'key-92' },
    ]);
    wideScreen();
    const props = show({ conversationId: '00000091-0000-4000-8001-000000000000' });
    const user = userEvent.setup();
    await user.click(await screen.findByText('Storage questions'));
    expect(props.onConversationChange).toHaveBeenCalledWith('00000092-0000-4000-8001-000000000000', { replace: false });
    await user.click(screen.getByTestId('wiki-chat-session-new'));
    expect(props.onConversationChange).toHaveBeenCalledWith(undefined, { replace: false });
  });

  it('goes back to the reader with the chat docked', async () => {
    serveWiki();
    const props = show();
    await userEvent.setup().click(await screen.findByTestId('wiki-chat-dock'));
    expect(props.onDock).toHaveBeenCalledTimes(1);
  });

  it('refuses rather than opening a chat when the toolkit cannot be read', async () => {
    server.use(http.get(TOOLKIT_ROUTE, () => HttpResponse.json({ error: 'nope' }, { status: 500 })));
    show();
    expect(await screen.findByTestId('deepwiki-toolkit-error')).toBeInTheDocument();
    expect(screen.queryByTestId('wiki-chat-page')).toBeNull();
  });
});

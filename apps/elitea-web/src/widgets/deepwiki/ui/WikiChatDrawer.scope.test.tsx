/**
 * The docked chat's scope, model and hand-offs (issue 3990), through the real
 * network boundary: what the composer shows is what the provider receives.
 *
 * Against the drawer before 3990 these fail: it had no scope (every question
 * went out with no page unless one was attached by hand), sent the toolkit's
 * model whatever the reader chose, and had no way to the full-height page.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ComponentProps } from 'react';
import { ThemeProvider } from '@mui/material/styles';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import type { WikiChatTarget } from '../api/wikiChatApi';
import { WikiChatDrawer } from './WikiChatDrawer';

const BASE = 'http://elitea.test/api/v2';
const TARGET: WikiChatTarget = {
  projectId: '00000007-0000-4000-8001-000000000000',
  toolkitId: '00000042-0000-4000-8001-000000000000',
  toolkitName: 'wikis',
  toolkitType: 'wikis',
  settings: { llm_model: 'gpt-5' },
  wikiVersionId: 'v-1',
};
const PAGE_KEY = 'wiki_pages/architecture/router.md';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

let sent: Record<string, unknown>[] = [];
let idCounter = 0;
const newId = () => `id-${String((idCounter += 1))}`;

beforeEach(() => {
  sent = [];
  idCounter = 0;
  window.localStorage.clear();
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.post(`${BASE}/deepwiki/tools/:projectId/:toolkit/:tool/invoke`, async ({ request }) => {
      const body = (await request.json()) as { parameters: Record<string, unknown> };
      sent.push(body.parameters);
      return HttpResponse.json({ invocation_id: 'inv-1' });
    }),
    http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () =>
      HttpResponse.json({ status: 'Completed', result: 'An answer.' }),
    ),
    http.get(`${BASE}/elitea_core/conversations/prompt_lib/:projectId`, () =>
      HttpResponse.json({ total: 1, rows: [{ id: '00000091-0000-4000-8001-000000000000', name: 'Router', meta: { wiki_chat_key: 'key-91' } }] }),
    ),
    http.get(`${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`, () =>
      HttpResponse.json({ message_groups: [] }),
    ),
  );
});
afterEach(() => {
  resetGeneratedClient();
});

function open(overrides: Partial<ComponentProps<typeof WikiChatDrawer>> = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <WikiChatDrawer open onClose={vi.fn()} target={TARGET} newId={newId} {...overrides} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

async function ask(question: string): Promise<Record<string, unknown>> {
  const user = userEvent.setup();
  await user.type(screen.getByLabelText('Question'), question);
  await user.click(screen.getByRole('button', { name: 'Send' }));
  await waitFor(() => {
    expect(sent).toHaveLength(1);
  });
  return sent[0] ?? {};
}

describe('the docked chat scope', () => {
  it('asks about the whole wiki by default: no page attached, and no chip to remove', async () => {
    open();
    const chip = screen.getByTestId('wiki-chat-scope');
    expect(chip).toHaveTextContent('Whole wiki');
    expect(screen.queryByTestId('wiki-chat-scope-clear')).toBeNull();
    const parameters = await ask('How is it built?');
    expect(parameters).not.toHaveProperty('context_paths');
    expect(parameters).not.toHaveProperty('extra_context');
  });

  it('attaches the page for a page scope, pinned to the open version', async () => {
    open({ scope: { kind: 'page', pageKey: PAGE_KEY, page: 'Router' } });
    expect(screen.getByTestId('wiki-chat-scope')).toHaveTextContent('This page');
    const parameters = await ask('What does it route?');
    expect(parameters).toMatchObject({ context_paths: [PAGE_KEY], context_wiki_version_id: 'v-1' });
  });

  it('sends the section text first among the files for a section scope, and the page with it', async () => {
    open({
      scope: { kind: 'section', pageKey: PAGE_KEY, page: 'Router', slug: 'flow', section: 'Request flow', text: 'A request enters…' },
    });
    expect(screen.getByTestId('wiki-chat-scope')).toHaveTextContent('This page › Request flow');
    const parameters = await ask('Explain Request flow');
    expect(parameters['context_paths']).toEqual([PAGE_KEY]);
    expect(parameters['extra_context']).toEqual([{ name: 'Router › Request flow', content: 'A request enters…' }]);
  });

  it('removing the chip falls back to the whole wiki', async () => {
    const onClearScope = vi.fn();
    open({ scope: { kind: 'page', pageKey: PAGE_KEY, page: 'Router' }, onClearScope });
    await userEvent.setup().click(screen.getByTestId('wiki-chat-scope-clear'));
    expect(onClearScope).toHaveBeenCalledTimes(1);
  });
});

describe('the docked chat model', () => {
  it("sends the toolkit's model when none is chosen", async () => {
    open();
    expect(await ask('q')).toMatchObject({ llm_model: 'gpt-5', llm_settings: { model_name: 'gpt-5' } });
  });

  it('sends the chosen model with the question, and shows the picker it was chosen with', async () => {
    open({ model: { llmModel: 'claude-sonnet', picker: <span>Sonnet</span> } });
    expect(screen.getByTestId('wiki-chat-model')).toHaveTextContent('Sonnet');
    expect(await ask('q')).toMatchObject({ llm_model: 'claude-sonnet', llm_settings: { model_name: 'claude-sonnet' } });
  });
});

describe('the docked chat hand-offs', () => {
  it('puts an entry point’s question in the composer', () => {
    open({ prefill: { text: 'Explain Request flow', nonce: 1 } });
    expect(screen.getByTestId('wiki-chat-input')).toHaveValue('Explain Request flow');
  });

  it('opens the conversation on screen at full height', async () => {
    window.localStorage.clear();
    const onExpand = vi.fn();
    open({ onExpand });
    await userEvent.setup().click(screen.getByTestId('wiki-chat-expand'));
    expect(onExpand).toHaveBeenCalledTimes(1);
  });

  it('does not leave the route while a question runs: its answer is filed by that poll', async () => {
    server.use(
      http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () =>
        HttpResponse.json({ status: 'InProgress' }),
      ),
    );
    open({ onExpand: vi.fn() });
    await ask('Still thinking?');
    await waitFor(() => {
      expect(screen.getByTestId('wiki-chat-expand')).toBeDisabled();
    });
  });

  it('stops a running answer: Stop cancels its invocation on the tool it was asked with', async () => {
    const cancelled: string[] = [];
    server.use(
      http.get(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, () =>
        HttpResponse.json({ status: cancelled.length > 0 ? 'Stopped' : 'InProgress', result: 'Stopped by the reader.' }),
      ),
      http.delete(`${BASE}/deepwiki/invocations/:projectId/:toolkit/:tool/:invocation`, ({ params }) => {
        cancelled.push(`${String(params['tool'])}/${String(params['invocation'])}`);
        return new HttpResponse(null, { status: 204 });
      }),
    );
    open();
    await ask('A long one');
    const stop = await screen.findByTestId('wiki-chat-stop');
    await userEvent.setup().click(stop);
    await waitFor(() => {
      expect(cancelled).toEqual(['ask/inv-1']);
    });
    // The run reports itself stopped and the turn settles: Send is back.
    expect(await screen.findByRole('button', { name: 'Send' }, { timeout: 5000 })).toBeInTheDocument();
  });

  it('offers no expand button without a full-height page to go to', () => {
    open();
    expect(screen.queryByTestId('wiki-chat-expand')).toBeNull();
  });
});

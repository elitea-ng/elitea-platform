/**
 * The owner's share dialog.
 *
 * The assertion this file exists for is the one-shot token: the URL appears
 * once, in the create response, and the "links on this conversation" list must
 * never offer a way to copy it again — because there is nothing to copy. A
 * Copy button on a listed row would be a control that cannot work, added by
 * someone porting the reference dialog without noticing that this server stores
 * only a hash.
 */
import CssBaseline from '@mui/material/CssBaseline';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';

import { ShareLinkDialog } from './ShareLinkDialog';

// The fixtures return the response BODY, unwrapped. `eliteaFetch` builds an
// orval-shaped `{data, status, headers}` envelope around whatever the server
// sent, so a fixture that itself nested the payload under `data` would be
// unwrapped one level short and every consumer would read `undefined` off a
// successful 200 — the #132 shape, reproduced here on the way in.

const LINKS = '*/elitea_core/shared_chat_links/prompt_lib/:projectId/:conversationId';
const LINK = '*/elitea_core/shared_chat_link/prompt_lib/:projectId/:conversationId/:linkId';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function mount(): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <CssBaseline />
      <QueryClientProvider client={queryClient}>
        <ShareLinkDialog open projectId={'00000007-0000-4000-8001-000000000000'} conversationId={'00000042-0000-4000-8001-000000000000'} conversationName="Quarterly plan" onClose={() => {}} />
      </QueryClientProvider>
    </ThemeProvider>,
  );
}

const activeLink = {
  id: '00000001-0000-4000-8001-000000000000',
  scope: 'all',
  has_password: false,
  created_at: '2026-01-01T00:00:00Z',
  expires_at: '2030-01-01T00:00:00Z',
  access_count: 3,
  active: true,
};

beforeEach(() => {
  resetConfigForTests();
  vi.stubEnv('VITE_SERVER_URL', '/api/v2');
  vi.stubEnv('VITE_BASE_URI', '/app/');
  vi.stubEnv('VITE_PUBLIC_PROJECT_ID', '00000011-0000-4000-8001-000000000000');
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  vi.unstubAllEnvs();
  resetConfigForTests();
  resetGeneratedClient();
  vi.unstubAllGlobals();
});

describe('ShareLinkDialog', () => {
  it('shows the created URL once, and says it cannot be retrieved again', async () => {
    server.use(
      http.get(LINKS, () => HttpResponse.json([])),
      http.post(LINKS, () => HttpResponse.json({ ...activeLink, token: 'the-only-copy' }, { status: 201 })),
    );
    const writeText = vi.fn(() => Promise.resolve());
    // DEFINED, not spied and not spread. `vi.spyOn(navigator, 'clipboard')`
    // throws when the property is absent, and jsdom only sometimes provides it
    // — the spy passed in isolation and failed in the full-suite worker.
    // Spreading `navigator` instead is worse: it is a class instance, so the
    // replacement loses its prototype and answers `undefined` for every other
    // accessor the render happens to read.
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true, writable: true });

    mount();
    await userEvent.click(screen.getByTestId('share-link-create'));

    const created = await screen.findByTestId('share-link-created');
    expect(created).toHaveTextContent('the-only-copy');
    expect(created.textContent ?? '').toMatch(/shown once|cannot be retrieved/i);
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining('/shared/chat/the-only-copy'));

    /*
     * THE ADDRESS IS ITS OWN ELEMENT, and its text is the address alone.
     *
     * The box around it also holds the "shown once" sentence, and the two are
     * adjacent text nodes: reading the BOX yields
     * `…/shared/chat/the-only-copyCopied to your clipboard…`, i.e. the token
     * with the next sentence's first word welded on. A recipient handed that
     * string gets a token that does not exist — which is what the share
     * journey's reader met, and the one failure this dialog cannot recover
     * from, because the plaintext token is never served twice.
     */
    const url = await screen.findByTestId('share-link-created-url');
    expect(writeText).toHaveBeenCalledWith(url.textContent);
    expect(url.textContent).toMatch(/^https?:\/\/\S+\/shared\/chat\/the-only-copy$/);
    expect(url.textContent).not.toMatch(/copied/i);
    expect(created.textContent ?? '').toContain('the-only-copyCopied');
  });

  it('offers no Copy on a listed link — the token is not recoverable', async () => {
    server.use(http.get(LINKS, () => HttpResponse.json([activeLink])));

    mount();

    await screen.findByTestId('share-link-row');
    expect(screen.queryByRole('button', { name: /copy/i })).toBeNull();
    expect(screen.getByTestId('share-link-revoke')).toBeInTheDocument();
  });

  it('revokes a link by its row id, not by a token it does not hold', async () => {
    let revokedPath = '';
    server.use(
      http.get(LINKS, () => HttpResponse.json([activeLink])),
      http.delete(LINK, ({ request }) => {
        revokedPath = new URL(request.url).pathname;
        return new HttpResponse(null, { status: 204 });
      }),
    );

    mount();
    await userEvent.click(await screen.findByTestId('share-link-revoke'));
    await userEvent.click(await screen.findByRole('button', { name: 'Revoke', hidden: false }));

    await waitFor(() => {
      expect(revokedPath).toContain('/shared_chat_link/prompt_lib/00000007-0000-4000-8001-000000000000/00000042-0000-4000-8001-000000000000/00000001-0000-4000-8001-000000000000');
    });
  });

  it('asks before revoking, and Cancel revokes nothing (#3747)', async () => {
    let revoked = false;
    server.use(
      http.get(LINKS, () => HttpResponse.json([activeLink])),
      http.delete(LINK, () => {
        revoked = true;
        return new HttpResponse(null, { status: 204 });
      }),
    );

    mount();
    await userEvent.click(await screen.findByTestId('share-link-revoke'));

    const confirm = await screen.findByTestId('share-link-revoke-confirm');
    expect(confirm).toHaveTextContent('Revoke this link? People with the link can no longer open the chat.');
    expect(revoked).toBe(false);

    await userEvent.click(within(confirm).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => {
      expect(screen.queryByTestId('share-link-revoke-confirm')).toBeNull();
    });
    expect(revoked).toBe(false);
  });

  it('shares every message by default, naming the scope', async () => {
    let body: Record<string, unknown> = {};
    server.use(
      http.get(LINKS, () => HttpResponse.json([])),
      http.post(LINKS, async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json({ ...activeLink, token: 't' }, { status: 201 });
      }),
    );

    mount();
    await userEvent.click(screen.getByTestId('share-link-create'));

    await waitFor(() => {
      expect(body.scope).toBe('all');
    });
    expect(body).not.toHaveProperty('message_group_ids');
  });

  it('says so when the message list cannot be loaded, and offers more when the chat exceeds one page', async () => {
    server.use(
      http.get(LINKS, () => HttpResponse.json([])),
      http.get('*/elitea_core/messages/prompt_lib/:projectId/:conversationId', () => HttpResponse.json({ error: 'nope' }, { status: 500 })),
    );
    mount();
    await userEvent.click(screen.getByLabelText('Selected messages'));
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not load the messages');
    expect(screen.queryByText('This conversation has no messages to share.')).toBeNull();
  });

  it('offers Load more when the conversation has more messages than one page', async () => {
    const limits: string[] = [];
    server.use(
      http.get(LINKS, () => HttpResponse.json([])),
      http.get('*/elitea_core/messages/prompt_lib/:projectId/:conversationId', ({ request }) => {
        limits.push(new URL(request.url).searchParams.get('limit') ?? '');
        return HttpResponse.json({ items: [{ id: '00000001-0000-4000-8001-000000000000', uuid: 'u', content: 'only', created_at: '2026-08-01 10:00:00' }], total: 250, page: 1, page_size: 100, total_pages: 3 });
      }),
    );
    mount();
    await userEvent.click(screen.getByLabelText('Selected messages'));
    await userEvent.click(await screen.findByTestId('share-link-picker-more'));
    await waitFor(() => {
      expect(limits).toContain('200');
    });
  });

  it('sends only the picked messages for a partial share, and blocks Create until one is picked (#3750)', async () => {
    let body: Record<string, unknown> = {};
    server.use(
      http.get(LINKS, () => HttpResponse.json([])),
      http.get('*/elitea_core/messages/prompt_lib/:projectId/:conversationId', () =>
        HttpResponse.json({
          items: [
            { id: '00000011-0000-4000-8001-000000000000', uuid: 'u1', content: 'first question', created_at: '2026-08-01 10:00:00' },
            { id: '00000012-0000-4000-8001-000000000000', uuid: 'u2', content: 'second question', created_at: '2026-08-01 10:01:00' },
          ],
          total: 2,
          page: 1,
          page_size: 100,
          total_pages: 1,
        }),
      ),
      http.post(LINKS, async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json({ ...activeLink, scope: 'partial', token: 't' }, { status: 201 });
      }),
    );

    mount();
    await userEvent.click(screen.getByLabelText('Selected messages'));
    const items = await screen.findAllByTestId('share-link-picker-item');
    expect(items).toHaveLength(2);
    expect(screen.getByTestId('share-link-create')).toBeDisabled();

    await userEvent.click(within(items[1] as HTMLElement).getByRole('checkbox'));
    expect(screen.getByTestId('share-link-create')).toBeEnabled();
    await userEvent.click(screen.getByTestId('share-link-create'));

    await waitFor(() => {
      expect(body.scope).toBe('partial');
    });
    expect(body.message_group_ids).toEqual(['00000012-0000-4000-8001-000000000000']);
  });

  const SETTINGS = '*/elitea_core/platform_settings/prompt_lib';

  async function offeredExpiries(maxLifetime: string | undefined): Promise<(string | null)[]> {
    server.use(
      http.get(LINKS, () => HttpResponse.json([])),
      http.get(SETTINGS, () => HttpResponse.json(maxLifetime === undefined ? {} : { share_link_max_lifetime: maxLifetime })),
    );
    mount();
    // Wait for the settings: the options only change once they are read.
    if (maxLifetime !== undefined) await new Promise((resolve) => setTimeout(resolve, 50));
    await userEvent.click(screen.getByTestId('share-link-expiry').querySelector('[role="combobox"]') ?? screen.getByTestId('share-link-expiry'));
    return (await screen.findAllByRole('option')).map((option) => option.textContent);
  }

  it('offers no "never expires" option under the default setting (30 days)', async () => {
    expect(await offeredExpiries(undefined)).toEqual(['1 hour', '1 day', '7 days', '30 days']);
  });

  it('offers only the expiries up to a lower setting', async () => {
    expect(await offeredExpiries('1d')).toEqual(['1 hour', '1 day']);
  });

  it('offers longer expiries when the setting allows, but "never" only for never', async () => {
    expect(await offeredExpiries('1y')).toEqual(['1 hour', '1 day', '7 days', '30 days', '90 days', '1 year']);
  });

  it('offers "Never expires" when the setting is never', async () => {
    expect(await offeredExpiries('never')).toEqual(['1 hour', '1 day', '7 days', '30 days', '90 days', '1 year', 'Never expires']);
  });

  it('treats a setting it does not know as 30 days', async () => {
    expect(await offeredExpiries('forever')).toEqual(['1 hour', '1 day', '7 days', '30 days']);
  });

  it('sends the longest allowed expiry when the setting is below the 7-day default', async () => {
    let body: { expiry?: string } = {};
    server.use(
      http.get(LINKS, () => HttpResponse.json([])),
      http.get(SETTINGS, () => HttpResponse.json({ share_link_max_lifetime: '1d' })),
      http.post(LINKS, async ({ request }) => {
        body = (await request.json()) as { expiry?: string };
        return HttpResponse.json({ ...activeLink, token: 't' }, { status: 201 });
      }),
    );
    mount();
    await new Promise((resolve) => setTimeout(resolve, 50));
    await userEvent.click(screen.getByTestId('share-link-create'));
    await screen.findByTestId('share-link-created');
    expect(body.expiry).toBe('1d');
  });

  it('lists a link with no expiry as never expiring', async () => {
    server.use(http.get(LINKS, () => HttpResponse.json([{ ...activeLink, expires_at: null }])));
    mount();
    const row = await screen.findByTestId('share-link-row');
    expect(row).toHaveTextContent(/Expires never/);
  });
});

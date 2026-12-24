/**
 * The frame around a page (issue 3986): the edit action is there on a page
 * with no headings, `e` opens the editor (but not while typing), a save is
 * shown as "Edited …", a chip naming another wiki page opens it in place, and
 * a page the engine failed to write says so.
 */
import { useState } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { RepositoryIdentity, WikiManifest } from '@/entities/wiki';
import type { WikiLink } from '@/features/wiki-browser';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { server } from '@/test/setup';

import { WikiWorkspace } from './WikiWorkspace';

installCodeMirrorTestPolyfills();

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const WIKI_ID = 'acme--plain--main';
const IDENTITY: RepositoryIdentity = { repository: 'acme/plain', branch: null };
const NOTES = `${WIKI_ID}/wiki_pages/notes.md`;
const GUIDE = `${WIKI_ID}/wiki_pages/guide.md`;
const BROKEN = `${WIKI_ID}/wiki_pages/broken.md`;
const FAILED = `${WIKI_ID}/wiki_pages/failed.md`;

const MANIFEST: WikiManifest = {
  wiki_id: WIKI_ID,
  wiki_title: 'Plain Wiki',
  wiki_version_id: 'v1',
  repository: 'acme/plain',
  provider_type: 'github',
  commit_hash: '1a2b3c4d5e6f7a8b',
  pages: [NOTES, GUIDE, BROKEN],
};

/** The same wiki as manifest v3 would write it (issue 3985): page objects, one failed with its error. */
const MANIFEST_V3 = {
  ...MANIFEST,
  pages: [
    { key: NOTES, title: 'Notes' },
    { key: FAILED, title: 'Failed', status: 'failed', error: 'context window exceeded' },
  ],
} as unknown as WikiManifest;

const BODIES: Record<string, string> = {
  // No headings at all: legacy hid its edit action on such a page.
  [NOTES]: 'Only a paragraph, see <wiki_page: guide#setup>.',
  [GUIDE]: '# Guide\n\n## Setup\n\nInstall it.',
  [BROKEN]: '',
};

function serveBucket(manifest: WikiManifest = MANIFEST): void {
  server.use(
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket`, () =>
      HttpResponse.json({
        objects: [
          { key: `${WIKI_ID}/wiki_manifest_v1.json`, size_bytes: 10 },
          ...Object.entries(BODIES).map(([key, body]) => ({ key, size_bytes: body.length })),
        ],
      }),
    ),
    http.get(`${BASE}/artifacts/objects/:projectId/:bucket/*`, ({ params }) => {
      const key = String(params['0']);
      if (key.endsWith('wiki_manifest_v1.json')) return HttpResponse.json(manifest);
      return HttpResponse.text(BODIES[key] ?? '');
    }),
    http.post(`${BASE}/artifacts/objects/:projectId/:bucket`, () => HttpResponse.json({ key: NOTES }, { status: 201 })),
  );
}

function Harness({ onChange }: { readonly onChange: (link: WikiLink) => void }) {
  const [link, setLink] = useState<WikiLink>({ page: null, slug: null });
  return (
    <WikiWorkspace
      projectId={'00000007-0000-4000-8001-000000000000'}
      identity={IDENTITY}
      toolkitId={'00000042-0000-4000-8001-000000000000'}
      link={link}
      onLinkChange={(next) => {
        onChange(next);
        setLink(next);
      }}
    />
  );
}

function show() {
  const onChange = vi.fn<(link: WikiLink) => void>();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <Harness onChange={onChange} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return onChange;
}

beforeEach(() => {
  window.localStorage.clear();
  Element.prototype.scrollIntoView = function scrollIntoView() {
    return undefined;
  };
  configureGeneratedClient({ baseUrl: BASE });
  serveBucket();
});
afterEach(() => {
  resetGeneratedClient();
});

describe('the edit action', () => {
  it('is visible on a page without headings, and e opens the editor', async () => {
    const user = userEvent.setup();
    show();
    await screen.findByText(/Only a paragraph/);
    expect(screen.getByTestId('wiki-page-edit')).toBeVisible();
    expect(screen.getByTestId('wiki-page-edit')).toHaveAttribute('aria-keyshortcuts', 'e');
    await user.keyboard('e');
    expect(await screen.findByTestId('wiki-page-editor')).toBeInTheDocument();
  });

  it('leaves e alone while the user types or holds a modifier', async () => {
    show();
    await screen.findByText(/Only a paragraph/);
    const input = document.createElement('input');
    document.body.append(input);
    fireEvent.keyDown(input, { key: 'e' });
    fireEvent.keyDown(document.body, { key: 'e', ctrlKey: true });
    expect(screen.queryByTestId('wiki-page-editor')).toBeNull();
    input.remove();
  });

  it('leaves e to a menu or drawer outside the reader', async () => {
    show();
    await screen.findByText(/Only a paragraph/);
    const menu = document.createElement('ul');
    menu.setAttribute('role', 'menu');
    menu.tabIndex = -1;
    document.body.append(menu);
    fireEvent.keyDown(menu, { key: 'e' });
    expect(screen.queryByTestId('wiki-page-editor')).toBeNull();
    menu.remove();
  });

  it('shows when the page was edited after a save', async () => {
    const user = userEvent.setup();
    show();
    await screen.findByText(/Only a paragraph/);
    expect(screen.queryByTestId('wiki-page-edited')).toBeNull();
    await user.click(screen.getByTestId('wiki-page-edit'));
    await user.click(await screen.findByTestId('wiki-page-editor-save'));
    expect(await screen.findByTestId('wiki-page-edited')).toHaveTextContent(/Edited/);
  });
});

describe('the page', () => {
  it('opens a wiki page chip in place, at its heading', async () => {
    const onChange = show();
    const chip = await screen.findByText('guide');
    fireEvent.click(chip);
    await waitFor(() => {
      expect(onChange).toHaveBeenLastCalledWith({ page: 'guide', slug: 'setup' });
    });
  });

  it('says a page failed to generate instead of rendering nothing', async () => {
    const user = userEvent.setup();
    show();
    await screen.findByText(/Only a paragraph/);
    // A v2 manifest's empty object is the engine's failed page.
    await user.click(await screen.findByRole('treeitem', { name: /Broken/ }));
    expect(await screen.findByTestId('wiki-page-failed')).toHaveTextContent('This page failed to generate.');
    expect(screen.queryByTestId('wiki-page-failed-error')).toBeNull();
    expect(screen.getByTestId('wiki-page-edit')).toBeVisible();
  });

  it('leaves a modified click on a wiki page chip to the browser', async () => {
    const onChange = show();
    const chip = await screen.findByText('guide');
    const calls = onChange.mock.calls.length;
    const click = new MouseEvent('click', { bubbles: true, cancelable: true, ctrlKey: true });
    chip.dispatchEvent(click);
    expect(click.defaultPrevented).toBe(false);
    expect(onChange.mock.calls.length).toBe(calls);
  });

  it('shows the error a v3 manifest records for a failed page', async () => {
    serveBucket(MANIFEST_V3);
    const user = userEvent.setup();
    show();
    await screen.findByText(/Only a paragraph/);
    await user.click(await screen.findByRole('treeitem', { name: /Failed/ }));
    expect(await screen.findByTestId('wiki-page-failed-error')).toHaveTextContent('context window exceeded');
  });
});

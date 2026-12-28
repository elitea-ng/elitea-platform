/**
 * The chat list takes its spacing from the scale and its colours from the
 * theme roles (ADR-0062 stage 4): the fields that take a name, the search
 * field, a row and its pin, the caption, and the places a dragged chat may
 * drop on.
 */
import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { AppProviders } from '@/app/providers/AppProviders';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import { clearNamespace } from '@/shared/lib/storage';
import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';

import { ChatsSearchField } from '../ui/ChatsSearchField';
import { ChatsSection } from '../ui/ChatsSection';
import { FolderNameField } from '../ui/ChatsSectionParts';
import { PinnedStatus } from '../ui/folderIcons';
import { SectionCaption, ShellRow } from '../ui/rows';

const PAGE = 'background: var(--el-palette-role-bg)';
const TEXT = 'color: var(--el-palette-role-text)';
const ACTION_LINE = '1px solid var(--el-palette-role-primary)';

/** The field around an input: MUI puts the `sx` of `InputBase` on it. */
const fieldOf = (input: HTMLElement): string => rulesOf(input.parentElement as HTMLElement);

describe('the chat list — colour roles and spacing of its parts', () => {
  it('the search field is on the page colour', () => {
    renderWithTheme(<ChatsSearchField filter={{ searchOpen: true, setSearchOpen: vi.fn(), query: '', setQuery: vi.fn(), localWorkOnly: false, setLocalWorkOnly: vi.fn() }} />);
    expect(fieldOf(screen.getByTestId('shell-chats-search-input'))).toContain(PAGE);
  });

  it('the name field of a folder has the action colour around the page colour', () => {
    renderWithTheme(<FolderNameField onDone={vi.fn()} />);
    const field = fieldOf(screen.getByTestId('shell-chats-new-folder-name'));
    expect(field).toContain(`border: ${ACTION_LINE}`);
    expect(field).toContain(PAGE);
  });

  it('the label of a row is in the text role', () => {
    renderWithTheme(<ShellRow label="quick overview" onClick={vi.fn()} />);
    expect(rulesOf(screen.getByText('quick overview'))).toContain(TEXT);
  });

  it('a caption that opens a page takes the text role under the pointer', () => {
    renderWithTheme(<SectionCaption testId="caption" onOpen={vi.fn()}>Chats</SectionCaption>);
    expect(rulesOf(screen.getByTestId('caption'))).toMatch(/:hover span\s*\{[^}]*color:\s*var\(--el-palette-role-text\)/);
  });

  it('the pin keeps half a step before what follows it', () => {
    renderWithTheme(<PinnedStatus pinned />);
    expect(getComputedStyle(screen.getByTestId('shell-pin-mark')).marginRight).toBe(spacingStep(0.5));
  });
});

describe('the chat list — a renamed and a dragged chat', () => {
  const globals = globalThis as unknown as Record<string, unknown>;
  const at = new Date().toISOString();
  const chat = (id: string, name: string) => ({ id: `${id.padStart(8, '0')}-0000-4000-8001-000000000000`, name, author_id: 3, updated_at: at, created_at: at });

  beforeEach(() => {
    resetConfigForTests();
    globals['elitea_ui_config'] = { vite_server_url: 'https://elitea.example', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
    configureGeneratedClient({ baseUrl: '/api/v2' });
    clearNamespace();
    server.use(
      http.get('*/auth/permissions/prompt_lib/:projectId', () => HttpResponse.json([{ name: 'models.chat.folders.get', enabled: true }])),
      http.get('*/social/author', () => HttpResponse.json({ id: 3, name: 'Me' })),
      http.get('*/elitea_core/folder/prompt_lib/:projectId', () =>
        HttpResponse.json({
          pinned: { conversations: [] },
          folders: [
            { id: 'f1', name: 'Alpha', owner_id: 3, conversations: [chat('79', 'release notes')], total: 1, offset: 1 },
            { id: 'f2', name: 'Beta', owner_id: 3, conversations: [], total: 0, offset: 0 },
          ],
          date_groups: [{ name: 'Today', total: 1, offset: 1, conversations: [chat('72', 'quick overview')] }],
          total_folders: 2,
        }),
      ),
    );
  });

  afterEach(() => {
    vi.restoreAllMocks();
    resetGeneratedClient();
    resetConfigForTests();
    delete globals['elitea_ui_config'];
  });

  async function mountList(): Promise<void> {
    const root = createRootRoute({ component: () => <ChatsSection projectId="00000042-0000-4000-8001-000000000000" pathname="/chat" canMoveToFolder /> });
    const router = createRouter({ routeTree: root, history: createMemoryHistory({ initialEntries: ['/'] }) });
    render(
      <AppProviders>
        <RouterProvider router={router} />
      </AppProviders>,
    );
    await screen.findByText('quick overview');
  }

  const folder = (name: string): HTMLElement => screen.getByText(name).closest('[data-testid="shell-chats-folder"]') as HTMLElement;

  it('the name field of a chat has the action colour around the page colour', async () => {
    const user = userEvent.setup();
    await mountList();
    await user.click(within(screen.getByTestId('shell-conversation')).getByTestId('shell-conversation-more'));
    await user.click(await screen.findByRole('menuitem', { name: /^Rename/ }));
    const field = fieldOf(await screen.findByTestId('shell-conversation-rename'));
    expect(field).toContain(`border: ${ACTION_LINE}`);
    expect(field).toContain(PAGE);
  });

  it('draws the action colour around the folder or the recent chats that the dragged chat is over', async () => {
    const user = userEvent.setup();
    await mountList();
    await user.click(within(folder('Alpha')).getByRole('button', { name: /Alpha/, expanded: false }));
    const row = (await screen.findByText('release notes')).closest('[data-conversation-id]') as HTMLElement;
    const recent = screen.getByTestId('shell-chats-recent');
    // jsdom lays nothing out: Beta is at 100–130 px, the recent chats at 200–300 px, the rest is out of reach.
    const boxes = new Map<Element, DOMRect>([
      [folder('Beta').parentElement as HTMLElement, new DOMRect(0, 100, 200, 30)],
      [recent, new DOMRect(0, 200, 200, 100)],
    ]);
    vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function rect(this: Element) {
      return boxes.get(this) ?? new DOMRect(0, 1000, 200, 30);
    });

    fireEvent.pointerDown(row, { isPrimary: true, button: 0, clientX: 10, clientY: 1010 });
    fireEvent.pointerMove(document, { clientX: 10, clientY: 900 });
    expect(rulesOf(await screen.findByTestId('shell-chats-drag-preview'))).toContain(TEXT);
    expect(rulesOf(folder('Beta'))).not.toContain('outline: 1px');

    fireEvent.pointerMove(document, { clientX: 10, clientY: 110 });
    await waitFor(() => expect(rulesOf(folder('Beta'))).toContain(`outline: ${ACTION_LINE}`));
    expect(rulesOf(recent)).not.toContain('outline: 1px');

    fireEvent.pointerMove(document, { clientX: 10, clientY: 250 });
    await waitFor(() => expect(rulesOf(recent)).toContain(`outline: ${ACTION_LINE}`));
    expect(rulesOf(folder('Beta'))).not.toContain('outline: 1px');

    fireEvent.keyDown(document, { code: 'Escape' });
    await waitFor(() => expect(screen.queryByTestId('shell-chats-drag-preview')).not.toBeInTheDocument());
  });
});

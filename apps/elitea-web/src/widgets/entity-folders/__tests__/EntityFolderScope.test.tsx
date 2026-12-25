import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { describe, expect, it, vi } from 'vitest';

import { EntityCard, EntityListTable, type EntityListItem } from '@/shared/ui/EntityCardList';
import { server } from '@/test/setup';

import { EntityFolderScope } from '../ui/EntityFolderScope';

import { BASE, PROJECT, renderInRouter, serveFolders } from './harness';

const UPDATE = 'models.applications.skills.update';
const CREATE = 'models.applications.skills.create';
const FOLDERS_URL = `${BASE}/elitea_core/entity_folders/prompt_lib/${PROJECT}/skill`;
const FOLDERS = [
  { id: '3', name: 'Reviews', position: 2_000_000, item_ids: ['00000011-0000-4000-8001-000000000000'] },
  { id: '1', name: 'Archive', position: 1_000_000, item_ids: [] },
];
const ITEM: EntityListItem = { id: '00000011-0000-4000-8001-000000000000', name: 'Reviewer', onClick: vi.fn() };
const OTHER: EntityListItem = { id: '00000012-0000-4000-8001-000000000000', name: 'Summariser' };
const MOVE_URL = `${BASE}/elitea_core/entity_folders/prompt_lib/${PROJECT}/skill/items/:entityId`;

function scoped(permissions: readonly string[], child: React.ReactElement): React.ReactElement {
  return (
    <EntityFolderScope
      projectId={PROJECT}
      kind="skill"
      permissions={new Set(permissions)}
    >
      {child}
    </EntityFolderScope>
  );
}

describe('EntityFolderScope on cards', () => {
  it('puts "Move to folder" on a card, ticks the current folder and moves the entity on a choice', async () => {
    serveFolders('skill', FOLDERS);
    let seen: { id: string; body: unknown } | undefined;
    server.use(
      http.put(MOVE_URL, async ({ params, request }) => {
        seen = { id: String(params['entityId']), body: await request.json() };
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const user = userEvent.setup();
    renderInRouter(scoped([UPDATE], <EntityCard item={ITEM} />));
    await user.click(await screen.findByRole('button', { name: 'Move Reviewer to a folder' }));
    const options = await screen.findAllByTestId('move-to-folder-option');
    expect(options.map((option) => option.textContent)).toEqual(['Reviews', 'Archive']);
    expect(options[0]).toHaveClass('Mui-selected');
    await user.click(options[1] as HTMLElement);
    await waitFor(() => expect(seen).toEqual({ id: '00000011-0000-4000-8001-000000000000', body: { folder_id: '1' } }));
    // The menu click must not open the card behind it.
    expect(ITEM.onClick).not.toHaveBeenCalled();
    // The move says it worked (issue 3958).
    expect(await screen.findByTestId('entity-folder-notice')).toHaveTextContent('"Reviewer" has been moved to "Archive".');
  });

  it('offers a way back to the root only for an entity that sits in a folder, and sends null', async () => {
    serveFolders('skill', FOLDERS);
    const user = userEvent.setup();
    renderInRouter(scoped([UPDATE], <EntityCard item={OTHER} />));
    await user.click(await screen.findByRole('button', { name: 'Move Summariser to a folder' }));
    await screen.findAllByTestId('move-to-folder-option');
    expect(screen.queryByTestId('move-to-root-option')).not.toBeInTheDocument();
  });

  it('sends folder_id null when an entity leaves its folder', async () => {
    serveFolders('skill', FOLDERS);
    let body: unknown;
    server.use(
      http.put(MOVE_URL, async ({ request }) => {
        body = await request.json();
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const user = userEvent.setup();
    renderInRouter(scoped([UPDATE], <EntityCard item={ITEM} />));
    await user.click(await screen.findByRole('button', { name: 'Move Reviewer to a folder' }));
    await user.click(await screen.findByTestId('move-to-root-option'));
    await waitFor(() => expect(body).toEqual({ folder_id: null }));
    // Leaving a folder names the folder it left (issue 3958).
    expect(await screen.findByTestId('entity-folder-notice')).toHaveTextContent('"Reviewer" has been removed from "Reviews".');
  });

  it('draws no control without the update permission', async () => {
    serveFolders('skill', FOLDERS);
    renderInRouter(scoped([], <EntityCard item={ITEM} />));
    await screen.findByTestId('entity-card');
    expect(screen.queryByTestId('move-to-folder-button')).not.toBeInTheDocument();
  });

  it('draws nothing extra on a card outside any scope', async () => {
    renderInRouter(<EntityCard item={ITEM} />);
    await screen.findByTestId('entity-card');
    expect(screen.queryByTestId('move-to-folder-button')).not.toBeInTheDocument();
  });
});

describe('EntityFolderScope on the table', () => {
  it('adds a Folder column that names the folder and carries the same control', async () => {
    serveFolders('skill', FOLDERS);
    const user = userEvent.setup();
    renderInRouter(scoped([UPDATE], <EntityListTable items={[ITEM, OTHER]} />));
    expect(await screen.findByRole('columnheader', { name: 'Folder' })).toBeInTheDocument();
    await waitFor(() => expect(screen.getByTestId('entity-folder-cell-name')).toHaveTextContent('Reviews'));
    const rows = screen.getAllByTestId('entity-list-row');
    expect(within(rows[1] as HTMLElement).queryByTestId('entity-folder-cell-name')).not.toBeInTheDocument();
    await user.click(within(rows[1] as HTMLElement).getByTestId('move-to-folder-button'));
    expect(await screen.findAllByTestId('move-to-folder-option')).toHaveLength(2);
    // The cell sits inside a clickable row: using it never opens the entity.
    expect(ITEM.onClick).not.toHaveBeenCalled();
  });

  it('shows the folder read-only without the update permission', async () => {
    serveFolders('skill', FOLDERS);
    renderInRouter(scoped([], <EntityListTable items={[ITEM]} />));
    await waitFor(() => expect(screen.getByTestId('entity-folder-cell-name')).toHaveTextContent('Reviews'));
    expect(screen.queryByTestId('move-to-folder-button')).not.toBeInTheDocument();
  });

  it('has no Folder column outside a scope', async () => {
    renderInRouter(<EntityListTable items={[ITEM]} />);
    await screen.findByTestId('entity-list-row');
    expect(screen.queryByRole('columnheader', { name: 'Folder' })).not.toBeInTheDocument();
  });
});

describe('EntityFolderScope when a move fails', () => {
  it('says so, with the server sentence, and the card stays where it was', async () => {
    serveFolders('skill', FOLDERS);
    server.use(http.put(MOVE_URL, () => HttpResponse.json({ error: 'folder not found' }, { status: 404 })));
    const user = userEvent.setup();
    renderInRouter(scoped([UPDATE], <EntityCard item={OTHER} />));
    await user.click(await screen.findByRole('button', { name: 'Move Summariser to a folder' }));
    await user.click((await screen.findAllByTestId('move-to-folder-option'))[0] as HTMLElement);
    expect(await screen.findByTestId('entity-folder-move-error')).toHaveTextContent('folder not found');
    expect(screen.queryByTestId('entity-folder-notice')).not.toBeInTheDocument();
  });
});

describe('EntityFolderScope "Create folder" in the Move to menu', () => {
  const created = { id: '9', name: 'Fresh', kind: 'skill', position: 3_000_000, item_ids: [], created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' };

  it('creates the folder, then moves the item into it, and says both', async () => {
    serveFolders('skill', FOLDERS);
    const calls: string[] = [];
    let moved: unknown;
    server.use(
      http.post(FOLDERS_URL, async ({ request }) => {
        calls.push(`create ${JSON.stringify(await request.json())}`);
        return HttpResponse.json(created, { status: 201 });
      }),
      http.put(MOVE_URL, async ({ params, request }) => {
        calls.push(`move ${String(params['entityId'])}`);
        moved = await request.json();
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const user = userEvent.setup();
    renderInRouter(scoped([UPDATE, CREATE], <EntityCard item={OTHER} />));
    await user.click(await screen.findByRole('button', { name: 'Move Summariser to a folder' }));
    await user.click(await screen.findByTestId('move-to-create-option'));
    await user.type(await screen.findByTestId('entity-folder-name-input'), 'Fresh');
    await user.click(screen.getByRole('button', { name: 'Create and move' }));
    expect(await screen.findByTestId('entity-folder-notice')).toHaveTextContent(
      'Folder "Fresh" has been created and "Summariser" has been moved to it.',
    );
    // Create first, move second, into the id the server gave.
    expect(calls).toEqual(['create {"name":"Fresh"}', 'move 00000012-0000-4000-8001-000000000000']);
    expect(moved).toEqual({ folder_id: '9' });
    expect(screen.queryByTestId('entity-folder-name-dialog')).not.toBeInTheDocument();
  });

  it('says the folder exists but the item did not move when the move is refused', async () => {
    serveFolders('skill', FOLDERS);
    server.use(
      http.post(FOLDERS_URL, () => HttpResponse.json(created, { status: 201 })),
      http.put(MOVE_URL, () => HttpResponse.json({ error: 'nope' }, { status: 403 })),
    );
    const user = userEvent.setup();
    renderInRouter(scoped([UPDATE, CREATE], <EntityCard item={OTHER} />));
    await user.click(await screen.findByRole('button', { name: 'Move Summariser to a folder' }));
    await user.click(await screen.findByTestId('move-to-create-option'));
    await user.type(await screen.findByTestId('entity-folder-name-input'), 'Fresh');
    await user.click(screen.getByRole('button', { name: 'Create and move' }));
    expect(await screen.findByTestId('entity-folder-half-done')).toHaveTextContent(
      'Folder "Fresh" has been created, but "Summariser" has not been moved to it. It is still where it was.',
    );
    // No success notice: the item did not move.
    expect(screen.queryByTestId('entity-folder-notice')).not.toBeInTheDocument();
  });

  it('keeps the dialog open with the refusal when the folder cannot be created, and never moves', async () => {
    serveFolders('skill', FOLDERS);
    let moves = 0;
    server.use(
      http.post(FOLDERS_URL, () => HttpResponse.json({ error: 'folder name already exists' }, { status: 409 })),
      http.put(MOVE_URL, () => {
        moves += 1;
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const user = userEvent.setup();
    renderInRouter(scoped([UPDATE, CREATE], <EntityCard item={OTHER} />));
    await user.click(await screen.findByRole('button', { name: 'Move Summariser to a folder' }));
    await user.click(await screen.findByTestId('move-to-create-option'));
    await user.type(await screen.findByTestId('entity-folder-name-input'), 'Reviews');
    await user.click(screen.getByRole('button', { name: 'Create and move' }));
    expect(await screen.findByText('folder name already exists')).toBeInTheDocument();
    expect(screen.getByTestId('entity-folder-name-dialog')).toBeInTheDocument();
    expect(moves).toBe(0);
  });

  it('offers no entry without the create permission', async () => {
    serveFolders('skill', FOLDERS);
    const user = userEvent.setup();
    renderInRouter(scoped([UPDATE], <EntityCard item={OTHER} />));
    await user.click(await screen.findByRole('button', { name: 'Move Summariser to a folder' }));
    await screen.findAllByTestId('move-to-folder-option');
    expect(screen.queryByTestId('move-to-create-option')).not.toBeInTheDocument();
  });
});

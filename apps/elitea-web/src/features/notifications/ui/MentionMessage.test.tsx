import { describe, expect, it, vi } from 'vitest';

import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from '@tanstack/react-router';
import { fireEvent, screen, waitFor } from '@testing-library/react';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { normalizeNotification, type NormalizedNotification } from '../api/normalize';
import type { NotificationWire } from '../api/notifications';
import { mentionSender } from '../lib/mention';
import { NotificationMessage } from './NotificationMessage';

/** The row exactly as the server writes it (issue 3705): ids and the sender, no `message`. */
const MENTION_WIRE: Record<string, unknown> = {
  id: '00000441-0000-4000-8001-000000000000',
  event_type: 'chat_user_mentioned',
  created_at: '2026-12-14T16:06:00Z',
  is_seen: false,
  project_id: '00000021-0000-4000-8001-000000000000',
  meta: {
    sender: { id: '00000039-0000-4000-8001-000000000000', name: 'Alice Smith' },
    conversation_id: '32b97ce2-0a7d-4c3e-9b1a-2d4e6f8a0b1c',
    message_id: 'e12379d6-1c2f-4e6a-8b9d-0a1b2c3d4e5f',
    project_id: '00000021-0000-4000-8001-000000000000',
    sender_user_id: '00000039-0000-4000-8001-000000000000',
  },
};

/** The server writes numeric ids where the hand-written wire type says string: read as the browser receives it. */
function wire(overrides: Record<string, unknown> = {}): NotificationWire {
  return { ...MENTION_WIRE, ...overrides } as unknown as NotificationWire;
}

function mount(notification: NormalizedNotification, onClose?: () => void) {
  const rootRoute = createRootRoute({
    component: () => (
      <>
        <NotificationMessage notification={notification} onCloseNotificationList={onClose} />
        <Outlet />
      </>
    ),
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([
      createRoute({ getParentRoute: () => rootRoute, path: '/', component: () => null }),
      createRoute({ getParentRoute: () => rootRoute, path: '/$projectId/chat/$conversationId', component: () => null }),
    ]),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  });
  renderWithTheme(<RouterProvider router={router} />);
  return router;
}

describe('the bell row of a chat_user_mentioned notification (issue 3705)', () => {
  it('names the sender and opens the chat at the mentioning message', async () => {
    const close = vi.fn();
    const router = mount(normalizeNotification(wire()), close);

    expect(await screen.findByTestId('mention-message')).toHaveTextContent('Alice Smith mentioned you · Open chat');
    expect(screen.queryByText('Chat user mentioned')).toBeNull();

    // Issue 3934: the sentence itself opens the chat, not only the words "Open chat".
    expect(screen.getByRole('button', { name: 'Alice Smith mentioned you · Open chat' })).toBeInTheDocument();
    fireEvent.click(screen.getByText(/Alice Smith mentioned you/));
    expect(close).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(router.state.location.href).toBe(
      '/00000021-0000-4000-8001-000000000000/chat/32b97ce2-0a7d-4c3e-9b1a-2d4e6f8a0b1c?message_id=e12379d6-1c2f-4e6a-8b9d-0a1b2c3d4e5f',
    ));
  });

  it('reads a pre-Go row: initiator_name and a numeric conversation id', async () => {
    mount(normalizeNotification(wire({ meta: { initiator_name: 'Bob', conversation_id: '00001234-0000-4000-8001-000000000000' } })));
    expect(await screen.findByTestId('mention-message')).toHaveTextContent('Bob mentioned you · Open chat');
  });

  it('says "You were mentioned" with no link when the row has no sender and no conversation', async () => {
    mount(normalizeNotification(wire({ project_id: undefined, meta: { sender: { id: '00000039-0000-4000-8001-000000000000', name: '  ' } } })));
    expect(await screen.findByTestId('mention-message')).toHaveTextContent('You were mentioned');
    expect(screen.queryByRole('button')).toBeNull();
  });
});

describe('mentionSender', () => {
  it('cuts a long name at 80 characters without splitting an emoji', () => {
    const name = `${'a'.repeat(79)}😀tail`;
    expect(mentionSender({ senderName: name })).toBe(`${'a'.repeat(79)}😀`);
  });
});

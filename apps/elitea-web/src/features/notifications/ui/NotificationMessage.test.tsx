import { describe, expect, it, vi } from 'vitest';

import { screen } from '@testing-library/react';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { NormalizedNotification } from '../api/normalize';
import { NotificationMessage } from './NotificationMessage';

function notification(overrides: Partial<NormalizedNotification> = {}): NormalizedNotification {
  return {
    id: '1',
    eventType: 'chat_user_added',
    createdAt: '2026-01-01T00:00:00Z',
    isSeen: false,
    ...overrides,
  };
}

describe('NotificationMessage', () => {
  it('renders plain text when meta.message has no [text]() link segments', () => {
    renderWithTheme(<NotificationMessage notification={notification({ meta: { message: 'plain text here' } })} />);
    expect(screen.getByText('plain text here')).toBeInTheDocument();
  });

  it('renders a link for a [text]() segment when the href resolves', () => {
    renderWithTheme(
      <NotificationMessage
        notification={notification({
          meta: { message: '[Chat]() was updated', conversationId: 'c1' },
          projectId: '00000007-0000-4000-8001-000000000000',
        })}
      />,
    );
    const link = screen.getByRole('link', { name: 'Chat' });
    expect(link).toHaveAttribute('target', '_blank');
    expect(link.getAttribute('href')).toContain('/00000007-0000-4000-8001-000000000000/chat/c1');
  });

  it('renders the server sentence of chat_user_added with the conversation as the link (issue 3706)', () => {
    renderWithTheme(
      <NotificationMessage
        notification={notification({
          meta: {
            message: 'Alice added you to [Release plan]() in the QA TEAM project.',
            conversationId: '11111111-2222-3333-4444-555555555555',
            conversationName: 'Release plan',
            initiatorName: 'Alice',
          },
          projectId: '00000021-0000-4000-8001-000000000000',
        })}
      />,
    );
    expect(screen.getByText(/Alice added you to/)).toHaveTextContent('Alice added you to Release plan in the QA TEAM project.');
    const link = screen.getByRole('link', { name: 'Release plan' });
    expect(link.getAttribute('href')).toContain('/00000021-0000-4000-8001-000000000000/chat/11111111-2222-3333-4444-555555555555');
  });

  it('renders the server sentence of a project invite with the project as the link to its chats (issue 3707)', () => {
    renderWithTheme(
      <NotificationMessage
        notification={notification({
          eventType: 'user_was_added_to_some_project_as_teammate',
          meta: { message: 'You have been added to [QA TEAM]() project.', projectName: 'QA TEAM' },
          projectId: '00000021-0000-4000-8001-000000000000',
        })}
      />,
    );
    expect(screen.getByText(/You have been added to/)).toHaveTextContent('You have been added to QA TEAM project.');
    const link = screen.getByRole('link', { name: 'QA TEAM' });
    expect(link.getAttribute('href')).toMatch(/\/00000021-0000-4000-8001-000000000000\/chat$/);
  });

  it('renders a platform notification (no project) with a link that names no project (issue 2485)', () => {
    renderWithTheme(
      <NotificationMessage
        notification={notification({
          eventType: 'personal_access_token_expiring',
          scope: 'platform',
          meta: { message: 'Token "ci" expires soon. [Manage Personal Access Tokens]()' },
        })}
      />,
    );
    const link = screen.getByRole('link', { name: 'Manage Personal Access Tokens' });
    expect(link.getAttribute('href')).toContain('/settings/tokens');
    expect(link.getAttribute('href')).not.toMatch(/\/(0|undefined)\//);
  });

  it('renders link text as plain text (no anchor) when the href does not resolve', () => {
    renderWithTheme(
      <NotificationMessage notification={notification({ eventType: 'rates', meta: { message: '[link text]()' } })} />,
    );
    expect(screen.queryByRole('link')).toBeNull();
    expect(screen.getByText('link text')).toBeInTheDocument();
  });

  it('falls back to LegacyNotificationMessage when meta.message is absent', () => {
    renderWithTheme(
      <NotificationMessage
        notification={notification({
          eventType: 'private_project_created',
          meta: {},
        })}
      />,
    );
    expect(screen.getByText('Project was successfully created.')).toBeInTheDocument();
  });

  it('renders nothing (LegacyNotificationMessage returns null) when meta itself is absent, per that component\'s deliberate safety guard', () => {
    const { container } = renderWithTheme(
      <NotificationMessage notification={notification({ eventType: 'private_project_created' })} />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it('forwards onCloseNotificationList to the legacy fallback, not to its own [text]() links (NotificationListItemMessage.jsx:17-40 has no onClick on that path — new-tab links leave the popover open)', () => {
    const onClose = vi.fn();
    renderWithTheme(
      <NotificationMessage
        notification={notification({
          meta: { message: '[Chat]() updated', conversationId: 'c1' },
          projectId: '00000007-0000-4000-8001-000000000000',
        })}
        onCloseNotificationList={onClose}
      />,
    );
    const link = screen.getByRole('link', { name: 'Chat' });
    expect(link).not.toHaveAttribute('onclick');
    expect(onClose).not.toHaveBeenCalled();
  });

  it('names an event type the legacy renderer has no text for instead of an empty cell (#1992)', () => {
    renderWithTheme(
      <NotificationMessage
        notification={notification({ eventType: 'agent_approval_required' as NormalizedNotification['eventType'], meta: {} })}
      />,
    );
    expect(screen.getByText('Agent approval required')).toBeInTheDocument();
  });
});

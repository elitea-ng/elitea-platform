/**
 * The Ask panel's session menu (issue 3973): nothing until a conversation is
 * saved; a row resumes; delete asks first and only then deletes.
 */
import { describe, expect, it, vi } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithProviders } from '../__tests__/testUtils';
import type { AskSessionsController } from '../model/useAskSessions';
import { InventoryAskSessions } from './InventoryAskSessions';

const STORED = { id: '100', name: 'Who refunds?', updatedAt: '2026-12-16T10:00:00Z', chatKey: 'key-a', resumable: true };

function sessions(overrides: Partial<AskSessionsController> = {}): AskSessionsController {
  return { conversations: [STORED], currentId: undefined, resume: vi.fn(), remove: vi.fn(), busy: false, ...overrides };
}

describe('InventoryAskSessions', () => {
  it('renders nothing before anything is saved', () => {
    renderWithProviders(<InventoryAskSessions sessions={sessions({ conversations: [] })} />);
    expect(screen.queryByTestId('inventory-ask-sessions-button')).toBeNull();
  });

  it('resumes the picked session', async () => {
    const controller = sessions();
    renderWithProviders(<InventoryAskSessions sessions={controller} />);
    await userEvent.click(screen.getByTestId('inventory-ask-sessions-button'));
    await userEvent.click(screen.getByText('Who refunds?'));
    expect(controller.resume).toHaveBeenCalledWith(STORED);
  });

  it('deletes only after the confirmation, and never resumes the deleted row', async () => {
    const controller = sessions();
    renderWithProviders(<InventoryAskSessions sessions={controller} />);
    await userEvent.click(screen.getByTestId('inventory-ask-sessions-button'));
    await userEvent.click(screen.getByTestId('inventory-ask-session-delete'));
    expect(controller.remove).not.toHaveBeenCalled();

    const dialog = await screen.findByTestId('inventory-ask-session-delete-modal');
    await userEvent.click(within(dialog).getByRole('button', { name: /delete/i }));
    expect(controller.remove).toHaveBeenCalledWith(STORED);
    expect(controller.resume).not.toHaveBeenCalled();
  });

  it('is disabled while a question runs', () => {
    renderWithProviders(<InventoryAskSessions sessions={sessions({ busy: true })} />);
    expect(screen.getByTestId('inventory-ask-sessions-button')).toBeDisabled();
  });
});

/**
 * The notification list and table take their spacing from the scale and
 * their colours from the theme roles (ADR-0062 stage 4): a row of the list,
 * a read and an unread message, the header, the cells and the footer of the
 * table.
 */
import type { ReactElement } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import type { NormalizedNotification } from '../api/normalize';
import { NOTIFICATION_DEFAULT_SORT } from '../lib/table';
import { LegacyNotificationMessage } from './LegacyNotificationMessage';
import { NotificationListItem } from './NotificationListItem';
import { NotificationMessage } from './NotificationMessage';
import { NotificationsTable } from './NotificationsTable';

const PROJECT = '00000007-0000-4000-8001-000000000000';
const TEXT = /[^-]color: var\(--el-palette-role-text\)/;
const MUTED = /[^-]color: var\(--el-palette-role-textMuted\)/;
const LINE = '0.0625rem solid var(--el-palette-role-border)';

function notification(id: string, message: string, isSeen: boolean): NormalizedNotification {
  return {
    id,
    eventType: 'chat_user_added',
    createdAt: '2026-01-01T00:00:00Z',
    isSeen,
    projectId: PROJECT,
    meta: { message, conversationId: 'c1' },
  };
}

function renderWithClient(ui: ReactElement): void {
  renderWithTheme(<QueryClientProvider client={new QueryClient()}>{ui}</QueryClientProvider>);
}

function renderTable(): void {
  renderWithClient(
    <NotificationsTable
      rows={[notification('1', 'new message', false), notification('2', 'read message', true)]}
      total={2}
      page={0}
      pageSize={50}
      sort={NOTIFICATION_DEFAULT_SORT}
      selectedIds={new Set()}
      personalProjectId={PROJECT}
      onSort={vi.fn()}
      onSelectAll={vi.fn()}
      onSelectRow={vi.fn()}
      onPageChange={vi.fn()}
      onPageSizeChange={vi.fn()}
    />,
  );
}

const parentOf = (element: HTMLElement): HTMLElement => element.parentElement as HTMLElement;

describe('a row of the notification list', () => {
  it('has one step above and below, a step and a half beside, and half a step before the time', () => {
    renderWithClient(<NotificationListItem notification={notification('1', 'new message', false)} projectId={PROJECT} />);
    const content = parentOf(parentOf(screen.getByText('new message')));
    expect(getComputedStyle(content).gap).toBe(spacingStep(0.5));
    const row = getComputedStyle(parentOf(content));
    expect([row.paddingTop, row.paddingBottom]).toEqual([spacingStep(1), spacingStep(1)]);
    expect([row.paddingLeft, row.paddingRight]).toEqual([spacingStep(1.5), spacingStep(1.5)]);
  });
});

describe('the message of a notification', () => {
  it('is in the text role with a link in the signal role while it is unread', () => {
    renderWithTheme(<NotificationMessage notification={notification('1', 'Open [the chat]()', false)} />);
    expect(rulesOf(screen.getByText(/^Open/))).toMatch(TEXT);
    expect(rulesOf(screen.getByRole('link', { name: 'the chat' }))).toContain('color: var(--el-palette-role-signal)');
  });

  it('is in the muted role after it is read', () => {
    renderWithTheme(<NotificationMessage notification={notification('1', 'read message', true)} />);
    expect(rulesOf(screen.getByText('read message'))).toMatch(MUTED);
  });

  it('has the link to an unpublished agent version in the text role', () => {
    renderWithTheme(
      <LegacyNotificationMessage
        eventType="agent_unpublished"
        meta={{ sourceApplicationId: 'a1', sourceVersionId: 'v1' }}
        projectId={PROJECT}
        textVariant="bodySmall"
        textColor="inherit"
      />,
    );
    expect(rulesOf(screen.getByRole('link', { name: 'v1' }))).toMatch(TEXT);
  });
});

describe('the notification table', () => {
  it('draws the header in the border and the muted roles, half a step around its parts', () => {
    renderTable();
    const [head] = screen.getAllByRole('row') as [HTMLElement];
    expect(rulesOf(head)).toContain(`border: ${LINE}`);
    const [all, , title] = within(head).getAllByRole('columnheader') as [HTMLElement, HTMLElement, HTMLElement];
    expect(rulesOf(all)).toContain(`padding: ${spacingStep(0.5)}`);
    expect(getComputedStyle(title).gap).toBe(spacingStep(0.5));
    expect(rulesOf(within(title).getByText('Notification'))).toMatch(MUTED);
    expect(rulesOf(within(head).getByRole('button', { name: 'Type' }))).toMatch(MUTED);
  });

  it('keeps one step beside the type icon and no space around the message inside its cell', () => {
    renderTable();
    const [row] = screen.getAllByTestId('notifications-table-row') as [HTMLElement];
    const [, type] = within(row).getAllByRole('cell') as [HTMLElement, HTMLElement];
    const icon = getComputedStyle(type);
    expect([icon.paddingLeft, icon.paddingRight]).toEqual([spacingStep(1), spacingStep(1)]);
    const item = getComputedStyle(parentOf(parentOf(parentOf(screen.getByText('new message')))));
    expect([item.paddingTop, item.paddingRight, item.paddingBottom, item.paddingLeft]).toEqual(['0px', '0px', '0px', '0px']);
  });

  it('shows the date of an unread row in the text role and of a read row in the muted role', () => {
    renderTable();
    const [unread, read] = screen.getAllByTestId('notifications-table-row').map((row) => {
      const cell = within(row).getAllByRole('cell').at(-1) as HTMLElement;
      return rulesOf(cell.firstElementChild as HTMLElement);
    }) as [string, string];
    expect(unread).toMatch(TEXT);
    expect(read).toMatch(MUTED);
  });

  it('spaces the footer on the scale, under a line in the border role', () => {
    renderTable();
    const label = screen.getByText('Rows per page:', { selector: 'span, p' });
    expect(rulesOf(label)).toMatch(MUTED);
    expect(rulesOf(screen.getByText('1 - 2 of 2'))).toMatch(TEXT);
    const left = parentOf(label);
    expect(getComputedStyle(left).gap).toBe(spacingStep(1));
    expect(getComputedStyle(parentOf(left)).paddingLeft).toBe(spacingStep(2));
    const footer = parentOf(parentOf(left));
    expect(getComputedStyle(footer).paddingTop).toBe(spacingStep(2));
    expect(rulesOf(footer)).toContain(`border-top: ${LINE}`);
  });
});

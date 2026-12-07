import { describe, expect, it, vi } from 'vitest';

import { fireEvent, screen } from '@testing-library/react';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { NormalizedNotification } from '../api/normalize';
import { normalizeNotification } from '../api/normalize';
import { NotificationMessage } from './NotificationMessage';

const SIGNAL = '0b6f3c1e-2a4d-4e8f-9c10-7d5a3b2e1f00';

function row(meta: Record<string, unknown>, projectId?: number): NormalizedNotification {
  return normalizeNotification({
    id: 1,
    event_type: 'security_signal',
    created_at: '2026-12-07T10:00:00Z',
    is_seen: false,
    meta,
    ...(projectId === undefined ? {} : { project_id: projectId }),
  });
}

describe('the bell row of a security_signal notification', () => {
  it('links a central viewer to the signal in the admin console', () => {
    const close = vi.fn();
    renderWithTheme(
      <NotificationMessage
        notification={row(
          {
            kind: 'signal', signal_id: SIGNAL, signal_type: 'content.prompt_injection', severity: 'high', confidence: 'medium',
            category: 'content', project_id: 7, scope: 'central', link: `/security/signals/${SIGNAL}?scope=central`,
            message: 'High security signal content.prompt_injection in project 7.',
          },
          7,
        )}
        onCloseNotificationList={close}
      />,
    );
    expect(screen.getByTestId('security-signal-message')).toHaveTextContent('High security signal High security signal content.prompt_injection in project 7.');
    const link = screen.getByRole('link', { name: 'Open the signal' });
    expect(link).toHaveAttribute('href', `/admin/app/security/signals/${SIGNAL}`);
    fireEvent.click(link);
    expect(close).toHaveBeenCalledTimes(1);
  });

  it('links a platform signal (no project) to the console too', () => {
    renderWithTheme(
      <NotificationMessage
        notification={row({
          kind: 'signal', signal_id: SIGNAL, signal_type: 'platform.control_disabled', severity: 'critical', confidence: null,
          category: 'platform', project_id: null, scope: 'central', link: `/security/signals/${SIGNAL}?scope=central`,
          message: 'Critical security signal platform.control_disabled on the platform.',
        })}
      />,
    );
    expect(screen.getByTestId('security-signal-message')).toHaveTextContent('Critical security signal');
    expect(screen.getByRole('link', { name: 'Open the signal' })).toHaveAttribute('href', `/admin/app/security/signals/${SIGNAL}`);
  });

  it('gives a project user no console link', () => {
    renderWithTheme(
      <NotificationMessage
        notification={row(
          {
            kind: 'signal', signal_id: SIGNAL, signal_type: 'content.prompt_injection', severity: 'high', confidence: 'high',
            category: 'content', project_id: 9, scope: 'project', link: `/security/signals/${SIGNAL}?scope=project&project=9`,
            message: 'High security signal content.prompt_injection in project 9.',
          },
          9,
        )}
      />,
    );
    expect(screen.getByTestId('security-signal-message')).toHaveTextContent('in project 9.');
    expect(screen.queryByRole('link')).toBeNull();
  });

  it('never follows a signal id that is not one', () => {
    renderWithTheme(
      <NotificationMessage
        notification={row({ kind: 'signal', signal_id: '../../evil', severity: 'high', scope: 'central', link: '/x', message: 'm' })}
      />,
    );
    expect(screen.queryByRole('link')).toBeNull();
  });

  it('opens the signal list from the "more signals" notice', () => {
    renderWithTheme(
      <NotificationMessage
        notification={row({ kind: 'more_signals', scope: 'central', link: '/security/signals?scope=central', message: 'More security signals arrived this hour.' })}
      />,
    );
    expect(screen.getByTestId('security-signal-message')).toHaveTextContent('More security signals');
    expect(screen.getByRole('link', { name: 'Open the signals' })).toHaveAttribute('href', '/admin/app/security/signals');
  });
});

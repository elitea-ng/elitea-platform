import { describe, expect, it, vi } from 'vitest';

import { fireEvent, screen } from '@testing-library/react';

import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { NormalizedNotification } from '../api/normalize';
import { normalizeNotification } from '../api/normalize';
import { NotificationMessage } from './NotificationMessage';

const SIGNAL = '0b6f3c1e-2a4d-4e8f-9c10-7d5a3b2e1f00';

function row(meta: Record<string, unknown>, projectId?: string): NormalizedNotification {
  return normalizeNotification({
    id: '00000001-0000-4000-8001-000000000000',
    event_type: 'security_signal',
    created_at: '2026-12-07T10:00:00Z',
    is_seen: false,
    meta,
    ...(projectId === undefined ? {} : { project_id: projectId }),
  });
}

const centralRow = row(
  {
    kind: 'signal', signal_id: SIGNAL, signal_type: 'content.prompt_injection', severity: 'high', confidence: 'medium',
    category: 'content', project_id: '00000007-0000-4000-8001-000000000000', scope: 'central', link: `/security/signals/${SIGNAL}?scope=central`,
    message: 'High security signal content.prompt_injection in project 7.',
  },
  '00000007-0000-4000-8001-000000000000',
);

// The console link follows the switch the console's nav item reads; the
// routed case of the target itself is in `../lib/securitySignal.test.ts`.
describe('the bell row of a security_signal notification', () => {
  it('shows the severity title and the server sentence', () => {
    renderWithTheme(<NotificationMessage notification={centralRow} />);
    expect(screen.getByTestId('security-signal-message')).toHaveTextContent('High security signal High security signal content.prompt_injection in project 7.');
  });

  it('links a central viewer to the console only once the console page is routed', () => {
    const close = vi.fn();
    renderWithTheme(
      <NotificationMessage
        notification={centralRow}
        onCloseNotificationList={close}
      />,
    );
    if (!SECURITY_SIGNALS_CONSOLE.available) {
      expect(screen.queryByRole('link')).toBeNull();
      return;
    }
    const link = screen.getByRole('link', { name: 'Open the signal' });
    // One signal's page is routed (E5.4a, issue 2406).
    expect(SECURITY_SIGNALS_CONSOLE.detail).toBe(true);
    expect(link).toHaveAttribute('href', `/admin/app/security/signals/${SIGNAL}`);
    fireEvent.click(link);
    expect(close).toHaveBeenCalledTimes(1);
  });

  it('reads a platform signal (no project) as critical', () => {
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
  });

  it('gives a project user no console link', () => {
    renderWithTheme(
      <NotificationMessage
        notification={row(
          {
            kind: 'signal', signal_id: SIGNAL, signal_type: 'content.prompt_injection', severity: 'high', confidence: 'high',
            category: 'content', project_id: '00000009-0000-4000-8001-000000000000', scope: 'project', link: `/security/signals/${SIGNAL}?scope=project&project=9`,
            message: 'High security signal content.prompt_injection in project 9.',
          },
          '00000009-0000-4000-8001-000000000000',
        )}
      />,
    );
    expect(screen.getByTestId('security-signal-message')).toHaveTextContent('in project 9.');
    expect(screen.queryByRole('link')).toBeNull();
  });

  it('reads the "more signals" notice', () => {
    renderWithTheme(
      <NotificationMessage
        notification={row({ kind: 'more_signals', scope: 'central', link: '/security/signals?scope=central', message: 'More security signals arrived this hour.' })}
      />,
    );
    expect(screen.getByTestId('security-signal-message')).toHaveTextContent('More security signals More security signals arrived this hour.');
  });

  it('shows a named person beside the sentence, and nothing for "a person"', () => {
    const { unmount } = renderWithTheme(
      <NotificationMessage
        notification={row({ kind: 'signal', signal_id: SIGNAL, severity: 'high', scope: 'central', subject: 'Jane Doe', subject_ref: 'ref', message: 'High security signal x in project 7, involving a person.' })}
      />,
    );
    expect(screen.getByTestId('security-signal-message')).toHaveTextContent('involving a person. (Jane Doe)');
    unmount();
    renderWithTheme(
      <NotificationMessage
        notification={row({ kind: 'signal', signal_id: SIGNAL, severity: 'high', scope: 'project', subject: 'a person', subject_ref: 'ref', message: 'High security signal x in project 7, involving a person.' })}
      />,
    );
    expect(screen.getByTestId('security-signal-message')).not.toHaveTextContent('(');
  });
});

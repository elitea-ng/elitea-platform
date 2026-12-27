/**
 * The access posture list (R2.14c, issue 2608) against MSW: the list from
 * the contract example (the generated mock serves the v2.yaml example), the
 * failure count that counts `fail` only, the error state with its retry, and
 * a check this build does not know.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { fireEvent, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { HttpResponse, http } from 'msw';

import {
  getGetAccessPostureMockHandler,
  getGetAccessPostureResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { AccessPosture, AccessPostureCheck } from '@/shared/api/generated/model';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { AdminAccessPosture } from './AdminAccessPosture';

const POSTURE_PATH = '*/console/access/posture';

function renderPosture(): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  renderWithTheme(
    <QueryClientProvider client={queryClient}>
      <AdminAccessPosture />
    </QueryClientProvider>,
  );
}

const NO_FACTS: AccessPostureCheck['facts'] = { count: 0, roles: [], people: [], credentials: [], elevations: [] };

function check(id: string, severity: string, state: string, text: string): AccessPostureCheck {
  return { id, severity, state, text_key: `admin.access.posture.${id}`, text, facts: NO_FACTS };
}

function posture(checks: AccessPostureCheck[]): AccessPosture {
  return { checks, failures: 0, warnings: 0, notices: 0, checked_at: '2026-12-01T12:00:00Z' };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('AdminAccessPosture', () => {
  it('renders the list from the contract example, grouped by severity', async () => {
    server.use(getGetAccessPostureMockHandler());
    renderPosture();

    const list = await screen.findByTestId('admin-access-posture-list');
    const example = getGetAccessPostureResponseMock();
    for (const entry of example.checks) {
      const row = within(list).getByTestId(`admin-access-posture-check-${entry.id}`);
      expect(row).toHaveAttribute('data-state', entry.state);
      const group = screen.getByTestId(`admin-access-posture-group-${entry.severity}`);
      expect(group).toContainElement(row);
    }
    expect(screen.getByTestId('admin-access-posture-failures')).toHaveAttribute('data-count', String(example.failures));

    // The reset command of the drifted built-in role is copyable code.
    const drift = screen.getByTestId('admin-access-posture-check-builtin_set_drift');
    expect(within(drift).getByTestId('admin-access-posture-command')).toHaveTextContent('elitea-main admin-role reset admin');
    expect(within(drift).getByRole('button', { name: 'Copy the command' })).toBeInTheDocument();
    expect(within(drift).getByTestId('admin-access-posture-roles')).toHaveTextContent('admin');

    // A sealed credential is named by its label, never by a selector.
    const expiring = screen.getByTestId('admin-access-posture-check-sealed_credential_expiring');
    const credentials = within(expiring).getByTestId('admin-access-posture-credentials');
    expect(credentials).toHaveTextContent('envelope A, safe 2');
    // The id is always shown: the operator commands take it.
    expect(credentials).toHaveTextContent('6f1c2a4e-8b3d-4e5f-9a7b-1c2d3e4f5a6b');
  });

  it('counts one failure for one fail, one warn and one info that need attention', async () => {
    server.use(
      http.get(POSTURE_PATH, () =>
        HttpResponse.json(
          posture([
            check('no_notice_channel', 'fail', 'attention', 'No mailer and no notice webhook are configured.'),
            check('inherit_tokens', 'warn', 'attention', '1 personal access token has inherit administration access.'),
            check('super_admin_holders', 'info', 'attention', '1 person holds super_admin as a standing role.'),
          ]),
        ),
      ),
    );
    renderPosture();

    const failures = await screen.findByTestId('admin-access-posture-failures');
    expect(failures).toHaveAttribute('data-count', '1');
    expect(failures).toHaveTextContent('Failing checks: 1');
    // Only the fail check is drawn as a failure.
    expect(within(screen.getByTestId('admin-access-posture-check-no_notice_channel')).getByText('Fails')).toBeInTheDocument();
    expect(within(screen.getByTestId('admin-access-posture-check-inherit_tokens')).queryByText('Fails')).toBeNull();
    expect(within(screen.getByTestId('admin-access-posture-check-super_admin_holders')).queryByText('Fails')).toBeNull();
  });

  it('shows the error state with a retry and no list when the read fails', async () => {
    server.use(http.get(POSTURE_PATH, () => HttpResponse.json({ error: 'boom' }, { status: 500 })));
    renderPosture();

    const error = await screen.findByTestId('admin-access-posture-error');
    expect(screen.queryByTestId('admin-access-posture-list')).toBeNull();
    expect(screen.queryByTestId('admin-access-posture-failures')).toBeNull();

    server.use(getGetAccessPostureMockHandler());
    fireEvent.click(within(error).getByRole('button', { name: 'Retry' }));
    expect(await screen.findByTestId('admin-access-posture-list')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-access-posture-error')).toBeNull();
  });

  it('offers no copy button for a command with a placeholder', async () => {
    server.use(
      http.get(POSTURE_PATH, () =>
        HttpResponse.json(
          posture([
            check('sealed_credential_expired', 'fail', 'attention', 'Run `elitea-main break-glass revoke <id>` or `elitea-main break-glass revoke 42`.'),
          ]),
        ),
      ),
    );
    renderPosture();

    const row = await screen.findByTestId('admin-access-posture-check-sealed_credential_expired');
    const commands = within(row).getAllByTestId('admin-access-posture-command');
    expect(commands).toHaveLength(1);
    expect(commands[0]).toHaveTextContent('elitea-main break-glass revoke 42');
    expect(within(row).getByText('elitea-main break-glass revoke <id>')).toBeInTheDocument();
    expect(within(row).getAllByRole('button', { name: 'Copy the command' })).toHaveLength(1);
  });

  it('renders a check this build does not know by its id and severity', async () => {
    server.use(
      http.get(POSTURE_PATH, () =>
        HttpResponse.json(posture([check('a_future_check', 'warn', 'attention', 'Something new is wrong.')])),
      ),
    );
    renderPosture();

    const row = await screen.findByTestId('admin-access-posture-check-a_future_check');
    expect(row).toHaveTextContent('a_future_check (warn)');
    expect(row).toHaveTextContent('Something new is wrong.');
    expect(screen.getByTestId('admin-access-posture-failures')).toHaveAttribute('data-count', '0');
  });
});

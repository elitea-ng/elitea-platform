/**
 * The administrator sink form on Console › Security signals › Export
 * (ADR-0058 section 6 and decision 7, E4.17 issue 2666), through the REAL
 * admin router with the generated mocks of the v2.yaml examples:
 *
 *  1. The identity mode is always on the form, with the deployment default.
 *  2. The mixed-mode warning appears when the platform sinks would hold both.
 *  3. A stored secret shows "Set" and a Replace action, never a value.
 *  4. With administrator sinks switched off by the operator, the form is
 *     disabled with the reason.
 *  5. A route refusal (reidentify permission, target not allowed, backfill
 *     bound) is shown with its stable code.
 *  6. Create sends what was typed, the identity mode included; delete calls
 *     its route.
 */
import { HttpResponse, http } from 'msw';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getGetAuditExportSinkResponseMock,
  getGetAuditExportSinkSettingsResponseMock,
  getGetSecuritySignalPostureMockHandler,
} from '@/shared/api/generated/admin/admin.msw';
import type { AuditExportSink, AuditExportSinkSettings } from '@/shared/api/generated/model';
import { resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { mountAdmin, setUpAccess } from './__tests__/accessHarness';

const SINKS = '*/console/audit_export/sinks';
const SETTINGS = '*/console/audit_export/settings';

/** The v2.yaml AuditExportSink example: an identified administrator sink with its HMAC key set. */
const STORED: AuditExportSink = {
  ...getGetAuditExportSinkResponseMock(),
  health: 'ok',
  paused_reason: null,
  paused_since: null,
};
const SECRET_SENT = 'typed-hmac-secret-value-of-32-bytes-or-more';

function serve(sinks: readonly AuditExportSink[], settings: Partial<AuditExportSinkSettings> = {}): void {
  server.use(
    http.get(SINKS, () => HttpResponse.json({ sinks, total: sinks.length })),
    http.get(SETTINGS, () => HttpResponse.json({ ...getGetAuditExportSinkSettingsResponseMock(), ...settings })),
  );
}

async function openExport(): Promise<void> {
  await mountAdmin('/security/signals/export');
  await screen.findByTestId('security-export', undefined, { timeout: 15_000 });
}

async function openCreate(): Promise<HTMLElement> {
  fireEvent.click(await screen.findByTestId('security-export-add'));
  return screen
    .findByTestId('sink-identity-mode', undefined, { timeout: 10_000 })
    .then(() => screen.getByTestId('sink-dialog'));
}

async function fillWebhook(dialog: HTMLElement): Promise<void> {
  const user = userEvent.setup();
  await user.type(within(dialog).getByTestId('sink-name'), 'new_siem');
  await user.type(within(dialog).getByTestId('sink-target'), 'https://siem.acme.example/in');
  await user.type(within(dialog).getByTestId('sink-secret-hmac_keys-input'), SECRET_SENT);
}

beforeEach(() => {
  setUpAccess();
  server.use(getGetSecuritySignalPostureMockHandler({ entries: [] }));
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
});

describe('the administrator sink form', () => {
  it(
    'always shows the identity mode, with the deployment default chosen',
    async () => {
      serve([], { deployment_identity_mode: 'pseudonymous' });
      await openExport();
      const dialog = await openCreate();
      const mode = within(dialog).getByTestId('sink-identity-mode');
      expect(mode).toHaveAttribute('data-mode', 'pseudonymous');
      expect(within(mode).getByRole('radio', { name: 'Pseudonymous' })).toBeChecked();
      expect(within(mode).getByRole('radio', { name: 'Identified' })).not.toBeChecked();
      expect(within(dialog).getByTestId('sink-identity-default')).toHaveTextContent(
        'The deployment default is: Pseudonymous.',
      );
      // Identified under a pseudonymous default asks for a reason and names the permission.
      fireEvent.click(within(mode).getByRole('radio', { name: 'Identified' }));
      expect(within(dialog).getByTestId('sink-identity-reidentify')).toHaveTextContent('security.signals.reidentify');
      expect(within(dialog).getByTestId('sink-reason')).toBeInTheDocument();
    },
    testTimeout(30_000),
  );

  it(
    'warns when the platform sinks would hold both identity modes',
    async () => {
      serve([STORED]);
      await openExport();
      const dialog = await openCreate();
      expect(within(dialog).queryByTestId('sink-identity-mixed')).toBeNull();
      fireEvent.click(within(dialog).getByRole('radio', { name: 'Pseudonymous' }));
      expect(within(dialog).getByTestId('sink-identity-mixed')).toHaveTextContent('event_id, chain.hash');
    },
    testTimeout(30_000),
  );

  it(
    'shows a stored secret as set, never its value, and opens a field only on Replace',
    async () => {
      serve([STORED]);
      await openExport();
      const row = await screen.findByTestId(`security-export-sink-${STORED.name}`);
      fireEvent.click(within(row).getByTestId('security-export-edit'));
      await screen.findByTestId('sink-identity-mode', undefined, { timeout: 10_000 });
      const dialog = screen.getByTestId('sink-dialog');
      expect(within(dialog).getByTestId('sink-secret-hmac_keys-state')).toHaveTextContent('Set');
      expect(within(dialog).queryByTestId('sink-secret-hmac_keys-input')).toBeNull();
      fireEvent.click(within(dialog).getByTestId('sink-secret-hmac_keys-replace'));
      const input = within(dialog).getByTestId('sink-secret-hmac_keys-input');
      expect(input).toHaveValue('');
      expect(input).toHaveAttribute('type', 'password');
    },
    testTimeout(30_000),
  );

  it(
    'disables the form with the reason when the operator switched administrator sinks off',
    async () => {
      serve([], { administrator_sinks_enabled: false });
      await openExport();
      const dialog = await openCreate();
      expect(within(dialog).getByTestId('sink-form-disabled')).toHaveTextContent(
        'main.auditExport.administratorSinks.enabled',
      );
      expect(within(dialog).getByTestId('sink-name')).toBeDisabled();
      expect(within(dialog).getByRole('button', { name: 'Save' })).toBeDisabled();
    },
    testTimeout(30_000),
  );

  it(
    'creates a sink with the identity mode it shows',
    async () => {
      serve([]);
      let sent: Record<string, unknown> | undefined;
      server.use(
        http.post(SINKS, async ({ request }) => {
          sent = (await request.json()) as Record<string, unknown>;
          return HttpResponse.json(STORED, { status: 201 });
        }),
      );
      await openExport();
      const dialog = await openCreate();
      await fillWebhook(dialog);
      fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
      await waitFor(() => expect(sent).toBeDefined());
      expect(sent).toMatchObject({ name: 'new_siem', type: 'webhook', identity_mode: 'identified', auth_mode: 'hmac' });
      await waitFor(() => expect(screen.queryByTestId('sink-dialog')).toBeNull());
    },
    testTimeout(30_000),
  );

  it.each([
    ['reidentify_forbidden', 403, 'security.signals.reidentify'],
    ['sink_target_not_allowed', 403, 'main.auditExport.allowedTargets'],
  ])(
    'shows the %s refusal with its code',
    async (code, status, words) => {
      serve([]);
      server.use(http.post(SINKS, () => HttpResponse.json({ error: 'refused', code }, { status })));
      await openExport();
      const dialog = await openCreate();
      await fillWebhook(dialog);
      fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
      const refusal = await within(dialog).findByTestId('sink-dialog-refusal');
      expect(refusal).toHaveTextContent(words);
      expect(refusal).toHaveTextContent(`(${code})`);
    },
    testTimeout(30_000),
  );

  it(
    'shows the backfill bound refusal of the route with its code',
    async () => {
      serve([STORED]);
      server.use(
        http.post(`${SINKS}/:sinkId/backfill`, () =>
          HttpResponse.json({ error: 'too old', code: 'backfill_start_too_old' }, { status: 400 }),
        ),
      );
      await openExport();
      const row = await screen.findByTestId(`security-export-sink-${STORED.name}`);
      fireEvent.click(within(row).getByTestId('security-export-backfill'));
      const dialog = await screen.findByTestId('sink-backfill-dialog');
      // Without a reason nothing is sent.
      fireEvent.click(within(dialog).getByRole('button', { name: 'Backfill' }));
      expect(await within(dialog).findByText(/A backfill needs a reason/)).toBeInTheDocument();
      const recent = new Date(Date.now() - 3600_000);
      const local = new Date(recent.getTime() - recent.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
      fireEvent.change(within(dialog).getByTestId('sink-backfill-from'), { target: { value: local } });
      fireEvent.change(within(dialog).getByTestId('sink-backfill-reason'), { target: { value: 'Incident 42' } });
      fireEvent.click(within(dialog).getByRole('button', { name: 'Backfill' }));
      const refusal = await within(dialog).findByTestId('sink-backfill-refusal');
      expect(refusal).toHaveTextContent('backfill bound');
      expect(refusal).toHaveTextContent('(backfill_start_too_old)');
    },
    testTimeout(30_000),
  );

  it(
    'deletes an administrator sink, and offers no write action on an operator sink',
    async () => {
      const operator: AuditExportSink = {
        ...STORED,
        id: '3c1e5f70-2a4b-4d6e-8f01-9a2b3c4d5e6f',
        name: 'webhook',
        origin: 'operator',
      };
      serve([STORED, operator]);
      let deleted = '';
      server.use(
        http.delete(`${SINKS}/:sinkId`, ({ params }) => {
          deleted = String(params.sinkId);
          return new HttpResponse(null, { status: 204 });
        }),
      );
      await openExport();
      const operatorRow = await screen.findByTestId('security-export-sink-webhook');
      expect(within(operatorRow).queryByTestId('security-export-edit')).toBeNull();
      fireEvent.click(
        within(screen.getByTestId(`security-export-sink-${STORED.name}`)).getByTestId('security-export-delete'),
      );
      const dialog = await screen.findByTestId('sink-delete-dialog');
      fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
      await waitFor(() => expect(deleted).toBe(STORED.id));
    },
    testTimeout(30_000),
  );
});

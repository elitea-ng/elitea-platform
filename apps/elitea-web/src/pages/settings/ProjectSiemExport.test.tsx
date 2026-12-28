/**
 * Settings › General › SIEM export (ADR-0058 section 6, E4.13b issue 2664):
 * the project admin's own export sinks, against responses built from the
 * v2.yaml examples of E4.13a (the generated mocks).
 *
 *  1. Hidden, with no request, without `models.project_settings.edit`; with
 *     it but the platform setting off, hidden and the sinks never read.
 *  2. Create, edit, delete and Send test event call their routes; the
 *     secret field is never prefilled.
 *  3. The identity mode is always shown, starts pseudonymous, and the mode
 *     above the ceiling is not offered.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import {
  getGetProjectAuditExportSettingsResponseMock,
  getGetProjectAuditExportSinkResponseMock,
  getTestProjectAuditExportSinkResponseMock,
} from '@/shared/api/generated/settings/settings.msw';
import type { ProjectAuditExportSettings } from '@/shared/api/generated/model';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { ProjectGeneral } from './ProjectGeneral';
import {
  PROJECT_SIEM_SETTINGS_EXAMPLE,
  PROJECT_SIEM_SINK_EXAMPLE,
} from '../../../e2e/fixtures/projectSiemExportExample';

const BASE = '/api/v2';
const SINKS = `${BASE}/projects/:projectId/audit_export/sinks`;
const EDIT_PERMISSION = 'models.project_settings.edit';

/** The v2.yaml ProjectAuditExportSink example: `team_siem`, pseudonymous, its HMAC key set. */
const SINK = getGetProjectAuditExportSinkResponseMock();

let requested: string[];
let writes: { method: string; path: string; body: unknown }[];

function grant(permissions: readonly string[]): void {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () =>
      HttpResponse.json(permissions.map((name) => ({ name, enabled: true }))),
    ),
  );
}

function serveSettings(patch: Partial<ProjectAuditExportSettings> = {}): void {
  server.use(
    http.get(`${BASE}/projects/:projectId/audit_export/settings`, () =>
      HttpResponse.json({ ...getGetProjectAuditExportSettingsResponseMock(), ...patch }),
    ),
  );
}

function record(method: string) {
  return async ({ request }: { request: Request }) => {
    const body: unknown = method === 'DELETE' ? undefined : await request.json().catch(() => undefined);
    writes.push({ method, path: new URL(request.url).pathname, body });
  };
}

function mount(): void {
  renderWithTheme(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ProjectGeneral projectId={'00000007-0000-4000-8001-000000000000'} projectName="Team Alpha" />
    </QueryClientProvider>,
  );
}

const onRequest = ({ request }: { request: Request }) => {
  requested.push(new URL(request.url).pathname);
};

beforeEach(() => {
  requested = [];
  writes = [];
  configureGeneratedClient({ baseUrl: BASE });
  server.events.on('request:start', onRequest);
  server.use(
    http.get(`${BASE}/elitea_core/project_info/prompt_lib/:projectId/project-info`, () =>
      HttpResponse.json({ name: 'Demo', icon_meta: null, teammates_count: 3 }),
    ),
    http.get(SINKS, () => HttpResponse.json({ sinks: [SINK], total: 1 })),
    http.post(SINKS, async (info) => {
      await record('POST')(info);
      return HttpResponse.json(SINK, { status: 201 });
    }),
    http.put(`${SINKS}/:sinkId`, async (info) => {
      await record('PUT')(info);
      return HttpResponse.json(SINK);
    }),
    http.delete(`${SINKS}/:sinkId`, async (info) => {
      await record('DELETE')(info);
      return new HttpResponse(null, { status: 204 });
    }),
    http.post(`${SINKS}/:sinkId/test`, async (info) => {
      await record('POST')(info);
      return HttpResponse.json(getTestProjectAuditExportSinkResponseMock());
    }),
  );
});

afterEach(() => {
  server.events.removeListener('request:start', onRequest);
  resetGeneratedClient();
});

const auditExportRequests = () => requested.filter((path) => path.includes('/audit_export/'));

async function openSection(): Promise<HTMLElement> {
  return screen.findByTestId('project-siem-export', undefined, { timeout: 15_000 });
}

describe('the SIEM export section', () => {
  it(
    'is hidden and sends no request without models.project_settings.edit',
    async () => {
      grant(['models.project_context.edit']);
      serveSettings();
      mount();
      await screen.findByTestId('project-general-body');
      await screen.findByText(/Teammates:/, undefined, { timeout: 15_000 });
      expect(screen.queryByTestId('siem-export-section')).toBeNull();
      expect(auditExportRequests()).toEqual([]);
    },
    testTimeout(30_000),
  );

  it(
    'is hidden, and never reads the sinks, while the platform setting is off',
    async () => {
      grant([EDIT_PERMISSION]);
      serveSettings({ project_sinks_enabled: false });
      mount();
      await waitFor(() => expect(auditExportRequests()).toContain(`${BASE}/projects/00000007-0000-4000-8001-000000000000/audit_export/settings`));
      expect(screen.queryByTestId('siem-export-section')).toBeNull();
      expect(auditExportRequests().filter((path) => path.endsWith('/audit_export/sinks'))).toEqual([]);
    },
    testTimeout(30_000),
  );

  it(
    'lists the sinks with the receiver notice, and sends a test event',
    async () => {
      grant([EDIT_PERMISSION]);
      serveSettings();
      mount();
      const section = await openSection();
      expect(within(section).getByTestId('project-siem-notice')).toHaveTextContent(
        'Pseudonymous data is still personal data',
      );
      const row = await within(section).findByTestId(`project-siem-sink-${SINK.name}`);
      expect(within(row).getByTestId('project-siem-format')).toHaveTextContent('elitea · Pseudonymous');
      fireEvent.click(within(row).getByTestId('project-siem-test'));
      expect(await within(row).findByTestId('project-siem-test-result')).toHaveAttribute('data-outcome', 'delivered');
      expect(writes).toContainEqual({
        method: 'POST',
        path: `${BASE}/projects/00000007-0000-4000-8001-000000000000/audit_export/sinks/${SINK.id}/test`,
        body: undefined,
      });
    },
    testTimeout(30_000),
  );

  it(
    'creates a sink starting pseudonymous, never offering the mode above the ceiling',
    async () => {
      grant([EDIT_PERMISSION]);
      serveSettings({ identity_ceiling: 'pseudonymous', content_ceiling: 'metadata' });
      mount();
      const section = await openSection();
      fireEvent.click(within(section).getByTestId('project-siem-add'));
      const dialog = await screen.findByTestId('sink-dialog');
      const mode = within(dialog).getByTestId('sink-identity-mode');
      expect(within(mode).getByRole('radio', { name: 'Pseudonymous' })).toBeChecked();
      expect(within(mode).queryByRole('radio', { name: 'Identified' })).toBeNull();
      expect(within(dialog).queryByTestId('sink-type')).toBeNull();
      const user = userEvent.setup();
      await user.type(within(dialog).getByTestId('sink-name'), 'team_receiver');
      await user.type(within(dialog).getByTestId('sink-target'), 'https://siem.team.example/in');
      await user.type(
        within(dialog).getByTestId('sink-secret-hmac_keys-input'),
        'project-hmac-secret-of-at-least-32-bytes',
      );
      fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
      await waitFor(() => expect(writes.some((write) => write.method === 'POST')).toBe(true));
      const created = writes.find((write) => write.method === 'POST')!.body as Record<string, unknown>;
      expect(created).toMatchObject({
        name: 'team_receiver',
        identity_mode: 'pseudonymous',
        content_level: 'metadata',
        format: 'elitea',
      });
      expect(created.filter).not.toHaveProperty('projects');
    },
    testTimeout(30_000),
  );

  it(
    'offers identified under an identified ceiling, still starting pseudonymous',
    async () => {
      grant([EDIT_PERMISSION]);
      serveSettings({ identity_ceiling: 'identified' });
      mount();
      const section = await openSection();
      fireEvent.click(within(section).getByTestId('project-siem-add'));
      const mode = within(await screen.findByTestId('sink-dialog')).getByTestId('sink-identity-mode');
      expect(within(mode).getByRole('radio', { name: 'Pseudonymous' })).toBeChecked();
      expect(within(mode).getByRole('radio', { name: 'Identified' })).not.toBeChecked();
    },
    testTimeout(30_000),
  );

  it(
    'edits a sink without prefilling its secret, and deletes it',
    async () => {
      grant([EDIT_PERMISSION]);
      serveSettings();
      mount();
      const section = await openSection();
      const row = await within(section).findByTestId(`project-siem-sink-${SINK.name}`);
      fireEvent.click(within(row).getByTestId('project-siem-edit'));
      const dialog = await screen.findByTestId('sink-dialog');
      expect(within(dialog).getByTestId('sink-secret-hmac_keys-state')).toHaveTextContent('Set');
      expect(within(dialog).queryByTestId('sink-secret-hmac_keys-input')).toBeNull();
      fireEvent.click(within(dialog).getByTestId('sink-secret-hmac_keys-replace'));
      expect(within(dialog).getByTestId('sink-secret-hmac_keys-input')).toHaveValue('');
      fireEvent.change(within(dialog).getByTestId('sink-filter-sources'), { target: { value: 'security_audit' } });
      fireEvent.click(within(dialog).getByTestId('sink-secret-hmac_keys-input'));
      fireEvent.change(within(dialog).getByTestId('sink-secret-hmac_keys-input'), {
        target: { value: 'rotated-secret-of-at-least-32-bytes-long' },
      });
      fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
      await waitFor(() => expect(writes.some((write) => write.method === 'PUT')).toBe(true));
      const changed = writes.find((write) => write.method === 'PUT')!;
      expect(changed.path).toBe(`${BASE}/projects/00000007-0000-4000-8001-000000000000/audit_export/sinks/${SINK.id}`);
      expect(changed.body).toMatchObject({ filter: { sources: ['security_audit'] } });
      expect(changed.body).not.toHaveProperty('identity_mode');

      fireEvent.click(within(row).getByTestId('project-siem-delete'));
      const confirm = await screen.findByTestId('project-siem-delete-dialog');
      fireEvent.click(within(confirm).getByRole('button', { name: 'Delete' }));
      await waitFor(() => expect(writes.some((write) => write.method === 'DELETE')).toBe(true));
    },
    testTimeout(30_000),
  );
});

describe('the visual case fixture', () => {
  it('still matches the v2.yaml examples it was copied from', () => {
    expect(PROJECT_SIEM_SETTINGS_EXAMPLE).toEqual(getGetProjectAuditExportSettingsResponseMock());
    expect(PROJECT_SIEM_SINK_EXAMPLE).toEqual(getGetProjectAuditExportSinkResponseMock());
  });
});

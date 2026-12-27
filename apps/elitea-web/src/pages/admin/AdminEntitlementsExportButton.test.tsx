/**
 * "Export entitlements" (ADR-0044 decision 5, #1501): the CSV the server
 * streams is handed to the browser as is, and the control is offered only to
 * an operator whose capability document holds `entitlements_export`, and
 * never while the document is unknown.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AdminEntitlementsExportButton } from './AdminEntitlementsExportButton';
import { serveConsoleActions } from './__tests__/consoleActions';
import { renderAdminRoute } from './__tests__/testRouter';

const CSV =
  'user_id,user_name,display_name,user_active,scope_type,scope_id,scope_name,project_id,scope_active,role,capability,permissions,granted_via\r\n' +
  '7,a@x.io,"Smith, J",true,project,3,Alpha,3,true,admin,publish_agents,models.applications.publish.post,role\r\n';

let downloads: { blob: Blob; filename: string }[];
let queries: URLSearchParams[];
let status: number;

beforeEach(() => {
  downloads = [];
  queries = [];
  status = 200;
  let pending: Blob | undefined;
  vi.spyOn(URL, 'createObjectURL').mockImplementation((blob) => {
    pending = blob as Blob;
    return 'blob:entitlements';
  });
  vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
    if (pending !== undefined) downloads.push({ blob: pending, filename: this.download });
  });
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/api/v2/console/entitlements', ({ request }) => {
      queries.push(new URL(request.url).searchParams);
      if (status !== 200) return HttpResponse.json({ error: 'refused' }, { status });
      return new HttpResponse(CSV, {
        headers: { 'content-type': 'text/csv; charset=utf-8', 'content-disposition': 'attachment; filename="entitlements.csv"' },
      });
    }),
  );
  serveConsoleActions(['entitlements_export']);
});

afterEach(() => {
  resetGeneratedClient();
  vi.restoreAllMocks();
});

describe('AdminEntitlementsExportButton', () => {
  it('downloads the CSV the server renders', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminEntitlementsExportButton />);
    await user.click(await screen.findByTestId('admin-entitlements-export'));
    await waitFor(() => expect(downloads).toHaveLength(1));
    expect(queries.at(-1)?.get('format')).toBe('csv');
    expect(downloads[0]?.filename).toBe('entitlements.csv');
    expect(await downloads[0]?.blob.text()).toBe(CSV);
  });

  it('says so when the export is refused', async () => {
    status = 503;
    const user = userEvent.setup();
    renderAdminRoute(<AdminEntitlementsExportButton />);
    await user.click(await screen.findByTestId('admin-entitlements-export'));
    expect(await screen.findByText('Failed to export entitlements.')).toBeInTheDocument();
    expect(downloads).toHaveLength(0);
  });

  it('is not offered without the entitlements_export action', async () => {
    serveConsoleActions(['users_manage']);
    const { queryClient } = renderAdminRoute(<AdminEntitlementsExportButton />);
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(screen.queryByTestId('admin-entitlements-export')).toBeNull();
  });

  it('is not offered while the document is unknown', () => {
    server.use(http.get('*/console/capabilities', () => new Promise<never>(() => undefined)));
    renderAdminRoute(<AdminEntitlementsExportButton />);
    expect(screen.queryByTestId('admin-entitlements-export')).toBeNull();
  });
});

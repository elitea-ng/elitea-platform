/**
 * The target report on `Console › Toolkits`, driven against the real
 * generated-client mutator and MSW: the wire is the point (the envelope, the
 * scope in force, and what an unreadable report says).
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { fireEvent, screen, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { ToolkitTargetReportPanel } from './ToolkitTargetReportPanel';
import { renderAdminRoute } from './__tests__/testRouter';

/** The report is read on a click, not when the page opens. */
function showReport() {
  fireEvent.click(screen.getByTestId('toolkit-targets-show'));
}

const REPORT_PATTERN = '*/console/toolkit_target_report';

const REPORT = {
  stored_scope: 'open',
  effective_scope: 'open',
  governed_profile: false,
  generated_at: '2026-12-26T10:00:00Z',
  since: '2026-11-26T10:00:00Z',
  window_days: 30,
  toolkits: [
    {
      project_id: '00000007-0000-4000-8001-000000000000',
      toolkit_id: '00000012-0000-4000-8001-000000000000',
      name: 'Release repo',
      type: 'github',
      calls: 42,
      targets: [{ value: 'acme/widgets', source: 'index_registry', last_seen: '2026-12-20T10:00:00Z' }],
      calls_without_recorded_target: 42,
    },
  ],
  notes: ['A call does not record its target.'],
};

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('ToolkitTargetReportPanel', () => {
  it('lists the toolkits the setting would refuse, with their calls and the targets seen', async () => {
    server.use(http.get(REPORT_PATTERN, () => HttpResponse.json(REPORT)));
    renderAdminRoute(<ToolkitTargetReportPanel />);
    showReport();

    const row = await screen.findByTestId('toolkit-targets-row-00000012-0000-4000-8001-000000000000');
    expect(within(row).getByText('Release repo')).toBeVisible();
    expect(within(row).getByText('42')).toBeVisible();
    expect(within(row).getByText('acme/widgets')).toBeVisible();
    expect(screen.getByTestId('toolkit-targets-scope')).toHaveTextContent('A list is optional');
    expect(screen.getByText('A call does not record its target.')).toBeVisible();
  });

  it('says that the governed profile requires a list', async () => {
    server.use(http.get(REPORT_PATTERN, () => HttpResponse.json({ ...REPORT, effective_scope: 'required', governed_profile: true })));
    renderAdminRoute(<ToolkitTargetReportPanel />);
    showReport();

    const scope = await screen.findByTestId('toolkit-targets-scope');
    expect(scope).toHaveTextContent('A list is required');
    expect(scope).toHaveTextContent('The governed profile requires a list for every toolkit that can write.');
  });

  it('says that no toolkit is affected only when the report is empty and readable', async () => {
    server.use(http.get(REPORT_PATTERN, () => HttpResponse.json({ ...REPORT, toolkits: [] })));
    renderAdminRoute(<ToolkitTargetReportPanel />);
    showReport();

    expect(await screen.findByTestId('toolkit-targets-empty')).toBeVisible();
    expect(screen.queryByTestId('toolkit-targets-table')).toBeNull();
  });

  it('says the report could not be read, and never shows an empty one, when the server answers 503', async () => {
    server.use(http.get(REPORT_PATTERN, () => new HttpResponse(null, { status: 503 })));
    renderAdminRoute(<ToolkitTargetReportPanel />);
    showReport();

    expect(await screen.findByTestId('toolkit-targets-error')).toBeVisible();
    expect(screen.queryByTestId('toolkit-targets-empty')).toBeNull();
  });

  it('asks for nothing until the button is pressed', async () => {
    let asked = 0;
    server.use(
      http.get(REPORT_PATTERN, () => {
        asked += 1;
        return HttpResponse.json(REPORT);
      }),
    );
    renderAdminRoute(<ToolkitTargetReportPanel />);

    expect(screen.getByTestId('toolkit-targets-show')).toBeVisible();
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(asked).toBe(0);
    showReport();
    expect(await screen.findByTestId('toolkit-targets-scope')).toBeVisible();
    expect(asked).toBe(1);
  });
});

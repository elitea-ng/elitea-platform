import { describe, expect, it } from 'vitest';

import { screen } from '@testing-library/react';

import { AdminBudgetsTable } from './AdminBudgetsTable';
import { renderAdminRoute } from './__tests__/testRouter';
import type { ProjectBudgetRow } from './api/adminBudgetsApi';

const BASE: ProjectBudgetRow = {
  project_id: '00000021-0000-4000-8001-000000000000',
  name: 'alpha-team',
  display_name: 'alpha-team',
  owner_name: 'Ada',
  owner_email: 'ada@example.com',
  is_personal: false,
  currency: 'USD',
  warning_pct: 80,
  spend: 12.5,
  spend_available: true,
  percent_used: 6.25,
};

function renderRows(rows: readonly ProjectBudgetRow[]): void {
  renderAdminRoute(
    <AdminBudgetsTable
      rows={rows}
      isLoading={false}
      onEdit={() => {}}
      onClear={() => {}}
      onOpenMembers={() => {}}
      error={undefined}
    />,
  );
}

describe('the Limit column of Admin Budgets', () => {
  it('shows the platform default as the limit of a project that has none of its own', async () => {
    renderRows([
      {
        ...BASE,
        monthly_limit: null,
        effective_limit: 200,
        limit_source: 'governance_default',
        enabled: false,
      },
    ]);

    expect(await screen.findByText(/^\D*200\.00$/)).toBeInTheDocument();
    expect(screen.getByText('Platform default')).toBeInTheDocument();
    // It is enforced, so it must not read as an exemption.
    expect(screen.queryByText('Not enforced')).not.toBeInTheDocument();
    expect(screen.queryByText('Unlimited')).not.toBeInTheDocument();
  });

  it('shows the own limit of a project as before, with no source chip', async () => {
    renderRows([{ ...BASE, monthly_limit: 100, effective_limit: 100, limit_source: 'explicit', enabled: true }]);

    expect(await screen.findByText(/^\D*100\.00$/)).toBeInTheDocument();
    expect(screen.queryByText('Platform default')).not.toBeInTheDocument();
    expect(screen.queryByText('Not enforced')).not.toBeInTheDocument();
  });

  it('keeps a row from an older server, with no source at all, as unlimited', async () => {
    renderRows([{ ...BASE, monthly_limit: null, effective_limit: null }]);

    expect(await screen.findByText('Unlimited')).toBeInTheDocument();
    expect(screen.queryByText('Platform default')).not.toBeInTheDocument();
  });
});

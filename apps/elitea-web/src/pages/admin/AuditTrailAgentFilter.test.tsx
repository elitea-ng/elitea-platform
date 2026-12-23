/**
 * The work of an agent on the Audit Trail (ADR-0064 sections 5 and 8, issue
 * 3818): the "Made by" filter goes to the server as `via`, an applied one is a
 * removable chip, and a row shows what the agent's step recorded.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import {
  getGetAuditSpanHeatmapMockHandler,
  getGetAuditTraceHeatmapMockHandler,
  getListAuditEventTypesMockHandler,
  getListAuditSpansMockHandler,
  getListAuditSpansResponseMock,
  getListAuditTracesMockHandler,
  getListAuditTracesResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AuditAgentDetails } from './AuditAgentDetails';
import { AdminAuditTrail } from './AuditTrail';
import { auditLinkFilters } from './auditLinkFilters';
import { renderAdminRoute } from './__tests__/testRouter';

const AGENT = {
  via: 'mcp',
  mcp_client: 'Example Agent',
  tool: 'plan_set_budget',
  plan_id: 'plan-1',
  approval_id: null,
  critical_apply: 'console',
} as const;

let traceRequests: URL[] = [];

beforeEach(() => {
  traceRequests = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    getListAuditEventTypesMockHandler(),
    getListAuditTracesMockHandler(({ request }) => {
      traceRequests.push(new URL(request.url));
      return getListAuditTracesResponseMock();
    }),
    getListAuditSpansMockHandler(() => {
      const listing = getListAuditSpansResponseMock();
      return { ...listing, rows: listing.rows.map((row, index) => (index === 0 ? { ...row, ...AGENT } : row)) };
    }),
    getGetAuditSpanHeatmapMockHandler(),
    getGetAuditTraceHeatmapMockHandler(),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('Admin › Audit Trail › the work of an agent', () => {
  it('sends the filter on Apply, shows it as a chip, and drops it with the chip', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');
    expect(traceRequests.at(-1)?.searchParams.get('via')).toBeNull();

    await user.click(screen.getByRole('combobox', { name: 'Made by' }));
    await user.click(await screen.findByRole('option', { name: 'Any agent' }));
    expect(screen.queryByTestId('audit-via-chip')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Apply' }));
    await waitFor(() => expect(traceRequests.at(-1)?.searchParams.get('via')).toBe('any_agent'));

    const chip = screen.getByTestId('audit-via-chip');
    expect(chip).toHaveTextContent('Any agent');
    await user.click(within(chip).getByTestId('CancelIcon'));
    await waitFor(() => expect(traceRequests.at(-1)?.searchParams.get('via')).toBeNull());
    expect(screen.queryByTestId('audit-via-chip')).not.toBeInTheDocument();
  });

  it('shows the recorded fields on the row of an agent, and on no other row', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await user.click(await screen.findByRole('tab', { name: 'Spans' }));
    const details = await screen.findByTestId('audit-agent-details');
    for (const text of [
      'Agent: MCP client',
      'Client: Example Agent',
      'Tool: plan_set_budget',
      'Plan: plan-1',
      'Critical plan applied in the console',
    ]) {
      expect(details).toHaveTextContent(text);
    }
    expect(details).not.toHaveTextContent('Approval');
    expect(within(details).getByTestId('audit-agent-plan')).toHaveAttribute('href', '/admin/app/plans/plan-1');
  });

  it('names an approval and a way in it does not know', () => {
    render(<AuditAgentDetails row={{ ...AGENT, via: 'other', approval_id: 'a-1', critical_apply: 'client' }} />);
    const details = screen.getByTestId('audit-agent-details');
    expect(details).toHaveTextContent('other');
    expect(details).toHaveTextContent('Approval: a-1');
    expect(details).toHaveTextContent('Critical plan applied from the client');
  });

  it('takes the filter from a link and ignores an unknown value', () => {
    expect(auditLinkFilters('?via=any_agent').via).toBe('any_agent');
    expect(auditLinkFilters('?via=robot').via).toBe('');
  });
});

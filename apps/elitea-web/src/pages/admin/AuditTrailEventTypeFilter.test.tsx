/**
 * The Audit Trail's event-type filter (ADR-0058 E10.8, issue 3646).
 *
 * The filter's options are the server's answer to `listAuditEventTypes`, read
 * through the generated hook: the types of the current tab, legacy types last
 * and marked. It used to be a JSON copy of the server list. The chosen type
 * goes to the server as `event_type`, beside the tab.
 *
 * Every handler and body is the generated contract mock (`admin.msw.ts`, from
 * the `v2.yaml` examples); auditContractMocks.test.ts fails this file if it
 * imports none or writes an audit row inline.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import {
  getGetAuditSpanHeatmapMockHandler,
  getGetAuditTraceHeatmapMockHandler,
  getListAuditEventTypesMockHandler,
  getListAuditEventTypesResponseMock,
  getListAuditSpansMockHandler,
  getListAuditTracesMockHandler,
  getListAuditTracesResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import type { AuditEventTypeEntry } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import auditPalette from './auditPalette.json';
import { AdminAuditTrail } from './AuditTrail';
import { eventTypeLabel } from './AuditTrailFilters';
import { eventTypesOfTab } from './api/auditEventTypesApi';
import { renderAdminRoute } from './__tests__/testRouter';

/** The contract example of the event-type read. */
const VOCABULARY = getListAuditEventTypesResponseMock().event_types;

/** The server's answer to a read that failed (ErrorResponse). */
const FAILED_READ: { readonly error: string } = { error: 'failed to read the event types' };

let traceRequests: URL[] = [];
let vocabularyReads = 0;

function optionText(entry: AuditEventTypeEntry): string {
  const label = eventTypeLabel(entry.event_type);
  return entry.legacy ? `${label} (legacy)` : label;
}

function expectedOptions(tab: 'user' | 'system'): string[] {
  return ['All', ...VOCABULARY.filter((entry) => entry.tab === tab).map(optionText)];
}

async function typeOptions(user: ReturnType<typeof userEvent.setup>): Promise<string[]> {
  await user.click(screen.getByRole('combobox', { name: 'Type' }));
  const listbox = await screen.findByRole('listbox');
  const options = within(listbox)
    .getAllByRole('option')
    .map((option) => option.textContent ?? '');
  await user.keyboard('{Escape}');
  return options;
}

beforeEach(() => {
  traceRequests = [];
  vocabularyReads = 0;
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    getListAuditEventTypesMockHandler(() => {
      vocabularyReads += 1;
      return getListAuditEventTypesResponseMock();
    }),
    getListAuditTracesMockHandler(({ request }) => {
      traceRequests.push(new URL(request.url));
      return getListAuditTracesResponseMock();
    }),
    getListAuditSpansMockHandler(),
    getGetAuditSpanHeatmapMockHandler(),
    getGetAuditTraceHeatmapMockHandler(),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('Console › Audit Trail › event-type filter', () => {
  it('the contract example is the whole vocabulary, legacy types marked, each with a colour', () => {
    const names = VOCABULARY.map((entry) => entry.event_type);
    for (const name of ['api', 'agent', 'tool', 'chat', 'session', 'retention', 'legal_hold', 'schedule', 'admin_task']) {
      expect(names).toContain(name);
    }
    expect(VOCABULARY.filter((entry) => entry.legacy).map((entry) => entry.event_type)).toEqual([
      'socketio',
      'rpc',
      'llm',
    ]);
    expect(VOCABULARY.filter((entry) => entry.tab === 'system').map((entry) => entry.event_type)).toEqual([
      'schedule',
      'admin_task',
    ]);
    const colors: Record<string, string> = auditPalette.eventTypeColors;
    for (const name of names) {
      expect(colors[name], `no palette colour for ${name}`).toMatch(/^#[0-9A-F]{6}$/i);
    }
  });

  it("lists the server's types for the current tab", async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');
    await waitFor(() => expect(vocabularyReads).toBeGreaterThan(0));

    expect(await typeOptions(user)).toEqual(expectedOptions('user'));

    await user.click(screen.getByRole('tab', { name: 'System' }));
    expect(await typeOptions(user)).toEqual(expectedOptions('system'));
  });

  it('sends the chosen type as event_type, beside the tab', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');
    expect(traceRequests.at(-1)?.searchParams.get('event_type')).toBeNull();

    await user.click(screen.getByRole('combobox', { name: 'Type' }));
    await user.click(await screen.findByRole('option', { name: eventTypeLabel('retention') }));
    await user.click(screen.getByRole('button', { name: 'Apply' }));

    await waitFor(() => expect(traceRequests.at(-1)?.searchParams.get('event_type')).toBe('retention'));
    expect(traceRequests.at(-1)?.searchParams.get('tab')).toBe('user');
  });

  it('keeps a chosen type an option while the list does not hold it', () => {
    const system = eventTypesOfTab(VOCABULARY, 'system', 'schedule');
    expect(system.map((entry) => entry.event_type)).toEqual(['schedule', 'admin_task']);
    const loading = eventTypesOfTab([], 'user', 'retention');
    expect(loading.map((entry) => entry.event_type)).toEqual(['retention']);
    expect(eventTypesOfTab([], 'user')).toEqual([]);
  });

  it('says so under the field when the type list cannot be read, and still offers All', async () => {
    server.use(http.get('*/console/audit/event_types', () => HttpResponse.json(FAILED_READ, { status: 500 })));
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    expect(await screen.findByText('The type list could not be loaded.')).toBeInTheDocument();
    expect(await typeOptions(user)).toEqual(['All']);
  });
});

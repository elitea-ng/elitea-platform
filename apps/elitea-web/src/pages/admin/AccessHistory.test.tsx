/**
 * Console › Security › Access history (ADR-0059 R3.17, issue 2621). The history
 * rendered is the contract's own example (`v2.yaml`, served by the generated
 * mock): one central override, one elevation, one role change and one access
 * review export (issue 3188). The filter
 * tests read what the page asks the server for.
 */
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { shortId } from '@/shared/ui/IdText';
import {
  getListAdministrationRoleHistoryResponseMock,
  getListAdministrationRoleHoldersMockHandler,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { AdministrationRoleHistory } from '@/shared/api/generated/model';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { AdminAccessHistory } from './AccessHistory';
import { accessHistoryParams, NO_ACCESS_HISTORY_FILTERS } from './api/adminAccessHistoryApi';
import { enabledWriteControls } from './__tests__/viewOnly';
import { renderAdminRoute } from './__tests__/testRouter';

const EXAMPLE = getListAdministrationRoleHistoryResponseMock();
const GRANT_ROW = `role_grant-${EXAMPLE.rows[2]!.id}`;

/** Serves the history from `answer` and records the query of every read. */
function serveHistory(
  answer: (query: URLSearchParams) => AdministrationRoleHistory = () => EXAMPLE,
): URLSearchParams[] {
  const queries: URLSearchParams[] = [];
  server.use(
    http.get('*/console/access/history', ({ request }) => {
      const query = new URL(request.url).searchParams;
      queries.push(query);
      return HttpResponse.json(answer(query));
    }),
  );
  return queries;
}

function row(key: string): HTMLElement {
  return screen.getByTestId(`access-history-row-${key}`);
}

async function choose(user: ReturnType<typeof userEvent.setup>, label: string, option: string): Promise<void> {
  await user.click(screen.getByRole('combobox', { name: label }));
  await user.click(await screen.findByRole('option', { name: option }));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  server.use(
    getListAdministrationRoleHoldersMockHandler({
      total: 1,
      rows: [{ user_id: '00000023-0000-4000-8001-000000000000', name: 'Hana Holder', email: 'hana@example.com', suspended: false, roles: [] }],
    }),
  );
});

afterEach(() => resetGeneratedClient());

describe('Access history', () => {
  it(
    'renders the four kinds of entry of the contract example, newest first',
    async () => {
      serveHistory();
      renderAdminRoute(<AdminAccessHistory />);
      await screen.findByTestId('access-history-table');
      const kinds = screen.getAllByTestId(/^access-history-row-/).map((element) => element.getAttribute('data-kind'));
      expect(kinds).toEqual(['central_override', 'elevation', 'role_grant', 'access_review_export']);

      const override = row('central_override-9051');
      expect(override).toHaveTextContent('Central override');
      expect(override).toHaveTextContent('Project a5d409dc…');
      expect(override).toHaveTextContent('Changed a project they are not a member of');
      expect(override).toHaveTextContent('Ada Admin');
      expect(override).toHaveTextContent('Console');
      expect(override).toHaveTextContent('Recovery');

      const elevation = row('elevation-6f1c2a3e-8b4d-4f5a-9c6b-7d8e9f0a1b2c');
      expect(elevation).toHaveTextContent('Break-glass elevation to Platform administrator: awaiting review');
      expect(elevation).toHaveTextContent('Answered by Root');
      expect(elevation).toHaveTextContent(/Requested /);
      expect(elevation).toHaveTextContent(/Started /);
      expect(elevation).toHaveTextContent(/Ended .*by the holder/);
      expect(elevation).toHaveTextContent('Review: awaiting review');
      expect(elevation).toHaveTextContent('Approval by a second person');
      expect(elevation).toHaveTextContent('Incident');
      // The example is a caller without access.breakglass.review: no text.
      expect(elevation).toHaveTextContent('The text is shown to a break-glass reviewer.');

      const grant = row(GRANT_ROW);
      expect(grant).toHaveTextContent('Role change');
      expect(grant).toHaveTextContent('Assigned the role llm_manager');
      expect(grant).toHaveTextContent('Ada Admin');
      expect(grant).toHaveTextContent('Root');
      expect(grant).toHaveTextContent('Console');
      const exported = row('access_review_export-9012');
      expect(exported).toHaveTextContent('Access review export');
      expect(exported).toHaveTextContent('Exported the access review as CSV');
      expect(exported).toHaveTextContent('Role holders: 12 rows');
      expect(exported).toHaveTextContent('Elevations: 2 rows');
      expect(exported).toHaveTextContent(/Period: .+ to .+/);
      expect(exported).toHaveTextContent('Sam Auditor');
      expect(exported).toHaveTextContent('Console');
      expect(screen.getByTestId('access-history-count')).toHaveTextContent('4 of 4 entries');
      expect(screen.queryByTestId('access-history-more')).not.toBeInTheDocument();
      // A read-only page: no control writes, whatever a person is called.
      expect(enabledWriteControls()).toEqual([]);
    },
    testTimeout(20_000),
  );

  it(
    'shows an elevation reason text the server sent, and a removal with no actor',
    async () => {
      const [, elevation, grant] = EXAMPLE.rows;
      serveHistory(() => ({
        total: 2,
        next_cursor: null,
        rows: [
          { ...elevation!, reason: 'The provider is down' } as AdministrationRoleHistory['rows'][number],
          {
            ...grant!,
            action: 'revoked',
            source: 'migration',
            actor_user_id: null,
            actor_name: null,
            actor_email: null,
            user_name: null,
            user_email: null,
          } as AdministrationRoleHistory['rows'][number],
        ],
      }));
      renderAdminRoute(<AdminAccessHistory />);
      await screen.findByText('The provider is down');
      expect(screen.queryByText('The text is shown to a break-glass reviewer.')).not.toBeInTheDocument();
      const removal = row(GRANT_ROW);
      expect(removal).toHaveTextContent('Removed the role llm_manager');
      // A deleted account keeps its id.
      expect(removal).toHaveTextContent(`User #${shortId('00000000-0000-4000-8000-001000000011')}`);
      expect(removal).toHaveTextContent('Migration');
    },
    testTimeout(20_000),
  );

  it(
    'asks for every filter and clears them by keyboard with focus on Person',
    async () => {
      const user = userEvent.setup();
      const queries = serveHistory();
      renderAdminRoute(<AdminAccessHistory />);
      await screen.findByTestId('access-history-table');
      expect(Object.fromEntries(queries.at(-1)!)).toEqual({ limit: '50' });
      expect(screen.getByRole('group', { name: 'Access history filters' })).toBe(
        screen.getByTestId('access-history-filters'),
      );
      expect(screen.queryByRole('button', { name: 'Show all entries' })).not.toBeInTheDocument();

      // A holder who is in no loaded entry is a choice too.
      await choose(user, 'Person', 'Hana Holder');
      await waitFor(() => expect(queries.at(-1)!.get('user_id')).toBe('00000023-0000-4000-8001-000000000000'));
      expect(screen.getByRole('button', { name: 'Show all entries' })).toBe(
        screen.getByTestId('access-history-show-all'),
      );
      await choose(user, 'Kind', 'Access review export');
      await waitFor(() => expect(queries.at(-1)!.get('kind')).toBe('access_review_export'));
      await choose(user, 'Kind', 'Elevation');
      await waitFor(() => expect(queries.at(-1)!.get('kind')).toBe('elevation'));
      fireEvent.change(screen.getByTestId('access-history-from'), { target: { value: '2026-11-20' } });
      fireEvent.change(screen.getByTestId('access-history-to'), { target: { value: '2026-11-24' } });
      await waitFor(() => expect(queries.at(-1)!.get('to')).not.toBeNull());
      const last = queries.at(-1)!;
      // Whole days in the viewer's time zone; `to` is the day after the last one.
      expect(last.get('from')).toBe(new Date(2026, 10, 20).toISOString());
      expect(last.get('to')).toBe(new Date(2026, 10, 25).toISOString());
      expect(last.get('user_id')).toBe('00000023-0000-4000-8001-000000000000');

      const showAll = screen.getByRole('button', { name: 'Show all entries' });
      showAll.focus();
      expect(showAll).toHaveFocus();
      await user.keyboard('{Enter}');
      expect(screen.getByTestId('access-history-person')).toHaveValue('');
      expect(screen.getByTestId('access-history-kind')).toHaveValue('');
      expect(screen.getByTestId('access-history-from')).toHaveValue('');
      expect(screen.getByTestId('access-history-to')).toHaveValue('');
      expect(screen.queryByTestId('access-history-show-all')).not.toBeInTheDocument();
      expect(screen.getByRole('combobox', { name: 'Person' })).toHaveFocus();
      expect(document.body).not.toHaveFocus();
      await waitFor(() => expect(Object.fromEntries(queries.at(-1)!)).toEqual({ limit: '50' }));
    },
    testTimeout(20_000),
  );

  it(
    'clears the filters by pointer without moving focus into Person',
    async () => {
      const user = userEvent.setup();
      const queries = serveHistory();
      renderAdminRoute(<AdminAccessHistory />);
      await screen.findByTestId('access-history-table');
      await choose(user, 'Kind', 'Elevation');
      await waitFor(() => expect(queries.at(-1)!.get('kind')).toBe('elevation'));
      await user.click(screen.getByRole('button', { name: 'Show all entries' }));
      expect(screen.queryByTestId('access-history-show-all')).not.toBeInTheDocument();
      expect(screen.getByRole('combobox', { name: 'Person' })).not.toHaveFocus();
      await waitFor(() => expect(Object.fromEntries(queries.at(-1)!)).toEqual({ limit: '50' }));
    },
    testTimeout(20_000),
  );

  it(
    'filters to a person picked in the table, and keeps their rows',
    async () => {
      const user = userEvent.setup();
      const queries = serveHistory();
      renderAdminRoute(<AdminAccessHistory />);
      await screen.findByTestId('access-history-table');
      await user.click(within(row(GRANT_ROW)).getByRole('button', { name: 'Show only entries about Ada Admin' }));
      await waitFor(() => expect(queries.at(-1)!.get('user_id')).toBe('00000000-0000-4000-8000-001000000011'));
      expect(screen.getByRole('combobox', { name: 'Person' })).toHaveTextContent('Ada Admin');
    },
    testTimeout(20_000),
  );

  // The server's person filter is whom an entry is about. A name it would not
  // keep the row for is text: filtering by it would take the row away.
  it(
    'offers a filter only on a name the filter keeps the row for',
    async () => {
      const user = userEvent.setup();
      serveHistory();
      renderAdminRoute(<AdminAccessHistory />);
      await screen.findByTestId('access-history-table');
      const grant = within(row(GRANT_ROW));
      expect(grant.getByText('Root')).toBeInTheDocument();
      expect(grant.getAllByRole('button')).toHaveLength(1);
      // The writer of a central override is whom it is filtered by.
      expect(
        within(row('central_override-9051')).getByRole('button', { name: 'Show only entries about Ada Admin' }),
      ).toBeInTheDocument();
      // The choices are the same people: the grant's actor, who is the subject
      // of no entry, is not one.
      await user.click(screen.getByRole('combobox', { name: 'Person' }));
      const options = (await screen.findAllByRole('option')).map((option) => option.textContent);
      expect(options).toEqual(['Everyone', 'Ada Admin', 'Eli Operator', 'Hana Holder', 'Sam Auditor']);
    },
    testTimeout(20_000),
  );

  it(
    'keeps a row for a kind this build does not know, and the way to older entries',
    async () => {
      const later = { kind: 'access_review', id: '00000007-0000-4000-8001-000000000000', occurred_at: '2026-11-25T10:00:00Z' };
      serveHistory(() => ({
        total: 2,
        next_cursor: 'next-1',
        rows: [later as unknown as AdministrationRoleHistory['rows'][number]],
      }));
      renderAdminRoute(<AdminAccessHistory />);
      await screen.findByTestId('access-history-table');
      expect(row('access_review-00000007-0000-4000-8001-000000000000')).toHaveTextContent('access_review');
      expect(row('access_review-00000007-0000-4000-8001-000000000000')).toHaveTextContent('This version of the console cannot show this entry.');
      expect(screen.getByTestId('access-history-more')).toBeInTheDocument();
      expect(screen.queryByTestId('access-history-empty')).not.toBeInTheDocument();
    },
    testTimeout(20_000),
  );

  it(
    'shows a reason text that reads like its code, and marks every time for the screenshot',
    async () => {
      const errors = vi.spyOn(console, 'error');
      const [, elevation] = EXAMPLE.rows;
      serveHistory(() => ({
        total: 1,
        next_cursor: null,
        rows: [{ ...elevation!, reason: 'Incident' } as AdministrationRoleHistory['rows'][number]],
      }));
      renderAdminRoute(<AdminAccessHistory />);
      await screen.findByTestId('access-history-table');
      expect(screen.getAllByText('Incident')).toHaveLength(2);
      expect(errors.mock.calls.flat().join(' ')).not.toContain('same key');
      // When, Requested, Started and Ended.
      expect(screen.getAllByTestId('admin-access-history-time')).toHaveLength(4);
      errors.mockRestore();
    },
    testTimeout(20_000),
  );

  it(
    'does not ask for a period that ends before it starts',
    async () => {
      const queries = serveHistory();
      renderAdminRoute(<AdminAccessHistory />);
      await screen.findByTestId('access-history-table');
      fireEvent.change(screen.getByTestId('access-history-to'), { target: { value: '2026-11-01' } });
      await waitFor(() => expect(queries.at(-1)!.get('to')).not.toBeNull());
      const before = queries.length;
      fireEvent.change(screen.getByTestId('access-history-from'), { target: { value: '2026-11-09' } });
      expect(await screen.findByTestId('access-history-reversed')).toBeInTheDocument();
      expect(screen.queryByTestId('access-history-table')).not.toBeInTheDocument();
      expect(queries).toHaveLength(before);
    },
    testTimeout(20_000),
  );

  it(
    'reads the older entries with the cursor of the page before',
    async () => {
      const user = userEvent.setup();
      const [newest, , oldest] = EXAMPLE.rows;
      const queries = serveHistory((query) =>
        query.get('cursor') === 'next-1'
          ? { total: 2, next_cursor: null, rows: [oldest!] }
          : { total: 2, next_cursor: 'next-1', rows: [newest!] },
      );
      renderAdminRoute(<AdminAccessHistory />);
      await user.click(await screen.findByTestId('access-history-more'));
      await waitFor(() => expect(screen.getAllByTestId(/^access-history-row-/)).toHaveLength(2));
      expect(queries.at(-1)!.get('cursor')).toBe('next-1');
      expect(screen.getByTestId('access-history-count')).toHaveTextContent('2 of 2 entries');
      expect(screen.queryByTestId('access-history-more')).not.toBeInTheDocument();
    },
    testTimeout(20_000),
  );

  it(
    'says an empty history is empty, and an empty answer under a filter matches nothing',
    async () => {
      serveHistory(() => ({ total: 0, next_cursor: null, rows: [] }));
      renderAdminRoute(<AdminAccessHistory />);
      expect(await screen.findByTestId('access-history-empty')).toHaveTextContent('The history holds no entry yet.');
      fireEvent.change(screen.getByTestId('access-history-from'), { target: { value: '2026-11-20' } });
      await waitFor(() =>
        expect(screen.getByTestId('access-history-empty')).toHaveTextContent('No entry matches these filters.'),
      );
    },
    testTimeout(20_000),
  );

  it(
    'says a failed read failed, never that there is nothing, and retries',
    async () => {
      const user = userEvent.setup();
      server.use(http.get('*/console/access/history', () => HttpResponse.json({ error: 'down' }, { status: 500 })));
      renderAdminRoute(<AdminAccessHistory />);
      expect(await screen.findByTestId('access-history-error', undefined, { timeout: 10_000 })).toBeInTheDocument();
      expect(screen.queryByTestId('access-history-empty')).not.toBeInTheDocument();
      serveHistory();
      await user.click(screen.getByRole('button', { name: 'Retry' }));
      expect(await screen.findByTestId('access-history-table', undefined, { timeout: 10_000 })).toBeInTheDocument();
    },
    testTimeout(30_000),
  );
});

describe('accessHistoryParams', () => {
  it('sends nothing for an empty filter and takes the last day of a month', () => {
    expect(accessHistoryParams(NO_ACCESS_HISTORY_FILTERS, undefined)).toEqual({ limit: 50 });
    expect(accessHistoryParams({ ...NO_ACCESS_HISTORY_FILTERS, to: '2026-12-31' }, 'c')).toEqual({
      limit: 50,
      to: new Date(2027, 0, 1).toISOString(),
      cursor: 'c',
    });
  });
});

/** The picker of the governed agent forms (issue 4133): by name, searched on the server, a page at a time. */
import { useState, type ReactNode } from 'react';

import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { GovernanceChoicePicker } from './GovernanceChoicePicker';
import type { ChoiceSource, GovernanceChoice } from './api/governanceChoicesApi';
import { pick, serveChoices, type ChoiceRow } from './__tests__/agentGovernance';
import { renderAdminRoute } from './__tests__/testRouter';

const CHOICES = '*/console/agent_identities/choices';
const ID = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

/** Holds the chosen row, so the test sees what the form would send. */
function Harness({ source, onChosen }: { readonly source: ChoiceSource; readonly onChosen: (choice: GovernanceChoice | null) => void }): ReactNode {
  const [value, setValue] = useState<GovernanceChoice | null>(null);
  return (
    <GovernanceChoicePicker
      source={source}
      value={value}
      label="Project"
      testId="picker"
      waitingFor="Choose the project first."
      onChange={(next) => {
        setValue(next);
        onChosen(next);
      }}
    />
  );
}

beforeEach(() => configureGeneratedClient({ baseUrl: 'https://elitea.example/api/v2' }));
afterEach(() => resetGeneratedClient());

describe('GovernanceChoicePicker', () => {
  it('lists rows by name, hands back the id of the chosen one, and never shows an id', async () => {
    serveChoices(CHOICES, [{ id: ID(7), name: 'Alpha' }, { id: ID(8), name: 'Beta', detail: 'draft' }]);
    const chosen: (GovernanceChoice | null)[] = [];
    renderAdminRoute(<Harness source={{ kind: 'project' }} onChosen={(c) => chosen.push(c)} />);
    await userEvent.click(screen.getByTestId('picker'));
    expect(await screen.findByRole('option', { name: 'Alpha' })).toBeInTheDocument();
    expect(screen.queryByText(ID(7))).toBeNull();
    await userEvent.click(screen.getByRole('option', { name: 'Beta (draft)' }));
    expect(chosen).toEqual([{ id: ID(8), name: 'Beta', detail: 'draft' }]);
    expect(screen.getByTestId('picker')).toHaveValue('Beta');
  });

  it('asks the server to search, once the typing stops, and shows only what it returns', async () => {
    const reads = serveChoices(CHOICES, [{ id: ID(7), name: 'Alpha' }, { id: ID(8), name: 'Beta' }]);
    renderAdminRoute(<Harness source={{ kind: 'project' }} onChosen={() => undefined} />);
    await userEvent.click(screen.getByTestId('picker'));
    await screen.findByRole('option', { name: 'Alpha' });
    await userEvent.type(screen.getByTestId('picker'), 'bet');
    await waitFor(() => expect(reads.at(-1)?.get('q')).toBe('bet'));
    await waitFor(() => expect(screen.queryByRole('option', { name: 'Alpha' })).toBeNull());
    expect(screen.getByRole('option', { name: 'Beta' })).toBeInTheDocument();
    // One read for the empty text, one for the finished word: not one per key.
    expect(reads.filter((read) => (read.get('q') ?? '') !== '').length).toBe(1);
    expect(reads.every((read) => read.get('limit') === '25')).toBe(true);
  });

  it('loads the next page on Show more, with the offset of the rows it has', async () => {
    const rows: ChoiceRow[] = Array.from({ length: 30 }, (_, index) => ({ id: ID(index + 1), name: `Project ${String(index + 1).padStart(2, '0')}` }));
    const reads = serveChoices(CHOICES, rows);
    renderAdminRoute(<Harness source={{ kind: 'project' }} onChosen={() => undefined} />);
    await userEvent.click(screen.getByTestId('picker'));
    await screen.findByRole('option', { name: 'Project 25' });
    expect(screen.queryByRole('option', { name: 'Project 26' })).toBeNull();
    await userEvent.click(screen.getByTestId('picker-more'));
    expect(await screen.findByRole('option', { name: 'Project 30' })).toBeInTheDocument();
    expect(reads.at(-1)?.get('offset')).toBe('25');
    // The last page has no Show more.
    expect(screen.queryByTestId('picker-more')).toBeNull();
  });

  it('waits, disabled and without a read, for the choice it depends on', async () => {
    const reads = serveChoices(CHOICES, [{ id: ID(7), name: 'Alpha' }]);
    renderAdminRoute(<Harness source={{ kind: 'agent', projectId: undefined }} onChosen={() => undefined} />);
    expect(screen.getByTestId('picker')).toBeDisabled();
    expect(screen.getByText('Choose the project first.')).toBeInTheDocument();
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(reads).toEqual([]);
  });

  it('says when the list cannot be read, and when nothing matches', async () => {
    server.use(http.get(CHOICES, () => HttpResponse.json({ error: 'permission denied' }, { status: 403 })));
    renderAdminRoute(<Harness source={{ kind: 'project' }} onChosen={() => undefined} />);
    expect(await screen.findByText(/could not be loaded/)).toBeInTheDocument();
  });

  it('shows an empty list as empty', async () => {
    serveChoices(CHOICES, []);
    renderAdminRoute(<Harness source={{ kind: 'project' }} onChosen={() => undefined} />);
    expect(await screen.findByText('Nothing matches. Type a part of the name.')).toBeInTheDocument();
  });

  it('reads the toolkits of the project of the path', async () => {
    const paths: string[] = [];
    server.use(
      http.get('*/projects/:id/credential_grants/toolkits', ({ request }) => {
        paths.push(new URL(request.url).pathname);
        return HttpResponse.json({ rows: [{ id: ID(55), name: 'Jira prod', detail: 'jira' }], has_more: false });
      }),
    );
    renderAdminRoute(<Harness source={{ kind: 'toolkit', projectId: ID(7) }} onChosen={() => undefined} />);
    await pick('picker', 'Jira prod (jira)');
    expect(paths).toEqual([`/api/v2/projects/${ID(7)}/credential_grants/toolkits`]);
  });
});

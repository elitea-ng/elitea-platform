/**
 * #1846: the team editor's agent picker searches the project's agents on the
 * server, so an agent past the first page can still be found and added.
 */
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';

import { draftOf } from '../lib/teamDraft';
import { TeamAgentPicker } from './TeamAgentPicker';

const BASE = '/api/v2';
const APPLICATIONS = `${BASE}/elitea_core/applications/prompt_lib/:projectId`;

const guid = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;
const agent = (id: string, name: string) => ({ id: guid(id), project_id: '00000001-0000-4000-8001-000000000000', name });

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('TeamAgentPicker', () => {
  it('searches past the first page and adds the match', async () => {
    const queries: (string | null)[] = [];
    server.use(
      http.get(APPLICATIONS, ({ request }) => {
        const query = new URL(request.url).searchParams.get('query');
        queries.push(query);
        if (query === 'Zed') return HttpResponse.json({ rows: [agent('00000250-0000-4000-8001-000000000000', 'Zed')], total: 1 });
        return HttpResponse.json({ rows: [agent('00000001-0000-4000-8001-000000000000', 'Alpha'), agent('00000002-0000-4000-8001-000000000000', 'Beta')], total: 250 });
      }),
    );
    const onPick = vi.fn();
    renderWithQueryAndTheme(<TeamAgentPicker projectId={'00000001-0000-4000-8001-000000000000'} draft={draftOf(undefined)} disabled={false} onPick={onPick} />);
    expect(await screen.findByText('More agents match. Type to narrow the list.')).toBeInTheDocument();
    await userEvent.type(screen.getByTestId('agent-team-edit-add'), 'Zed');
    await userEvent.click(await screen.findByTestId(`agent-team-edit-add-${guid(250)}`));
    expect(onPick).toHaveBeenCalledWith(expect.objectContaining({ id: guid(250), name: 'Zed' }));
    expect(queries).toContain('Zed');
    await waitFor(() => expect(screen.getByTestId('agent-team-edit-add')).toHaveValue(''));
  });

  it('leaves out an agent already on the team', async () => {
    server.use(http.get(APPLICATIONS, () => HttpResponse.json({ rows: [agent('00000001-0000-4000-8001-000000000000', 'Alpha'), agent('00000002-0000-4000-8001-000000000000', 'Beta')], total: 2 })));
    const draft = { ...draftOf(undefined), members: [{ application_id: '00000001-0000-4000-8001-000000000000', project_id: '00000001-0000-4000-8001-000000000000', version_id: '00000005-0000-4000-8001-000000000000', name: 'Alpha' }] };
    renderWithQueryAndTheme(<TeamAgentPicker projectId={'00000001-0000-4000-8001-000000000000'} draft={draft} disabled={false} onPick={vi.fn()} />);
    await userEvent.click(screen.getByTestId('agent-team-edit-add'));
    expect(await screen.findByTestId(`agent-team-edit-add-${guid(2)}`)).toBeInTheDocument();
    expect(screen.queryByTestId(`agent-team-edit-add-${guid(1)}`)).not.toBeInTheDocument();
    expect(screen.queryByText(/Type to narrow the list/)).not.toBeInTheDocument();
  });

  it('lists two agents of the same name as two rows', async () => {
    server.use(http.get(APPLICATIONS, () => HttpResponse.json({ rows: [agent('00000001-0000-4000-8001-000000000000', 'Reviewer'), agent('00000002-0000-4000-8001-000000000000', 'Reviewer')], total: 2 })));
    renderWithQueryAndTheme(<TeamAgentPicker projectId={'00000001-0000-4000-8001-000000000000'} draft={draftOf(undefined)} disabled={false} onPick={vi.fn()} />);
    await userEvent.click(screen.getByTestId('agent-team-edit-add'));
    expect(await screen.findByTestId(`agent-team-edit-add-${guid(1)}`)).toHaveTextContent('Reviewer');
    expect(screen.getByTestId(`agent-team-edit-add-${guid(2)}`)).toHaveTextContent('Reviewer');
  });

  it('asks for room for the members it leaves out', async () => {
    const limits: (string | null)[] = [];
    server.use(http.get(APPLICATIONS, ({ request }) => { limits.push(new URL(request.url).searchParams.get('limit')); return HttpResponse.json({ rows: [], total: 0 }); }));
    renderWithQueryAndTheme(<TeamAgentPicker projectId={'00000001-0000-4000-8001-000000000000'} draft={draftOf(undefined)} disabled={false} onPick={vi.fn()} />);
    await waitFor(() => expect(limits).toEqual(['66']));
  });
});

/**
 * #4029: a toolkit participant whose credential was deleted looked exactly
 * like a working one in the chat's Participants panel. Nothing ever lit the
 * misconfiguration warning: `getParticipantStatus` answered `EMPTY_STATUS`
 * for every participant. The toolkit row now says which credential is gone
 * and links to the toolkit; a toolkit whose credential exists stays plain.
 *
 * Served at the network boundary (MSW) as the server serves it: the
 * toolkit's own record (its settings name the credential by title) and the
 * project's credential list.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { server } from '../../../test/setup';

import { ParticipantDetailsProvider } from '../lib/context/ParticipantDetailsContext';
import { credentialChecks } from '../lib/hooks/useToolkitCredentialIssues';

import { Participants } from './Participants';
import { guid } from '@/test/guid';

const BASE = '/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function toolkitRow(id: string, name: string): Record<string, unknown> {
  return {
    id: id.replace(/^0/, '1'),
    entity_name: 'toolkit',
    entity_meta: { id, project_id: '00000001-0000-4000-8001-000000000000', name },
    entity_settings: { toolkit_type: 'github' },
    meta: { name },
  };
}

function toolkitRecord(id: string, name: string, credentialTitle: string): Record<string, unknown> {
  return {
    id,
    name,
    type: 'github',
    settings: { github_configuration: { elitea_title: credentialTitle, private: false }, repository: 'o/r' },
  };
}

function serve(credentialTitles: readonly string[]): void {
  server.use(
    http.get(`${BASE}/social/author`, () => HttpResponse.json({ id: '1', name: 'Reader', personal_project_id: '00000009-0000-4000-8001-000000000000' })),
    http.get(`${BASE}/elitea_core/toolkits/prompt_lib/00000001-0000-4000-8001-000000000000`, () => HttpResponse.json({ github: { metadata: { label: 'GitHub' } } })),
    http.get(`${BASE}/elitea_core/tools/prompt_lib/00000001-0000-4000-8001-000000000000`, () =>
      HttpResponse.json({
        rows: [toolkitRecord('00000003-0000-4000-8001-000000000000', 'broken-github', 'qa_gone'), toolkitRecord('00000004-0000-4000-8001-000000000000', 'working-github', 'qa_kept')],
        total: 2,
      }),
    ),
    http.get(`${BASE}/configurations/configurations/00000001-0000-4000-8001-000000000000`, () =>
      HttpResponse.json({
        items: credentialTitles.map((title, index) => ({ id: guid(index + 1), type: 'github', elitea_title: title })),
        total: credentialTitles.length,
        shared: { items: [], total: 0 },
      }),
    ),
  );
}

function renderPanel(rows: readonly Record<string, unknown>[]): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <ParticipantDetailsProvider participants={rows as never}>
          <Participants participants={rows as never} onEditParticipant={() => {}} />
        </ParticipantDetailsProvider>
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

describe('Participants panel — a toolkit whose credential was deleted (#4029)', () => {
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: BASE });
  });

  afterEach(() => {
    resetGeneratedClient();
  });

  it('names the missing credential on the broken toolkit only, with a link to the toolkit', async () => {
    serve(['qa_kept']);
    renderPanel([toolkitRow('00000003-0000-4000-8001-000000000000', 'broken-github'), toolkitRow('00000004-0000-4000-8001-000000000000', 'working-github')]);

    expect(await screen.findByText(/Credential qa_gone is not found\./)).toBeInTheDocument();
    expect(screen.getByText(/Check the toolkit/)).toBeInTheDocument();
    expect(screen.queryByText(/Credential qa_kept is not found/)).not.toBeInTheDocument();
  });

  it('shows no warning once the credential exists', async () => {
    serve(['qa_kept', 'qa_gone']);
    renderPanel([toolkitRow('00000003-0000-4000-8001-000000000000', 'broken-github')]);

    expect(await screen.findByText('broken-github')).toBeInTheDocument();
    // Let the credential read settle before asserting the absence.
    await new Promise((resolve) => {
      setTimeout(resolve, 50);
    });
    expect(screen.queryByText(/is not found/)).not.toBeInTheDocument();
  });
});

describe('Participants panel — an agent whose own toolkit lost its credential (#4044)', () => {
  const AGENT = '00000005-0000-4000-8001-000000000000';
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: BASE });
  });

  afterEach(() => {
    resetGeneratedClient();
  });

  const agentRow = { id: '00000015-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: AGENT, project_id: '00000001-0000-4000-8001-000000000000', name: 'coder-agent' }, entity_settings: {}, meta: { name: 'coder-agent' } };

  function serveAgent(credentialTitles: readonly string[]): void {
    serve(credentialTitles);
    server.use(
      http.get(`${BASE}/elitea_core/application/prompt_lib/00000001-0000-4000-8001-000000000000/${AGENT}`, () =>
        HttpResponse.json({
          id: AGENT,
          name: 'coder-agent',
          version_details: { id: '00000006-0000-4000-8001-000000000000', tools: [{ type: 'github', name: 'gh', settings: { github_configuration: { elitea_title: 'qa_gone', private: false } } }] },
        }),
      ),
    );
  }

  it('marks the agent row with the missing credential of its toolkit', async () => {
    serveAgent(['qa_kept']);
    renderPanel([agentRow]);

    expect(await screen.findByText(/Credential qa_gone is not found\./)).toBeInTheDocument();
  });

  it('shows no warning while the credential of the agent toolkit exists', async () => {
    serveAgent(['qa_gone']);
    renderPanel([agentRow]);

    expect(await screen.findByText('coder-agent')).toBeInTheDocument();
    await new Promise((resolve) => {
      setTimeout(resolve, 50);
    });
    expect(screen.queryByText(/is not found/)).not.toBeInTheDocument();
  });
});

describe('Participants panel — a project with more credentials than one page (issue 4029 review)', () => {
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: BASE });
  });

  afterEach(() => {
    resetGeneratedClient();
  });

  it('reads every page before calling a credential missing', async () => {
    serve([]);
    const filler = Array.from({ length: 500 }, (_, index) => ({ id: guid(index + 1), type: 'github', elitea_title: `filler_${index}` }));
    const offsets: string[] = [];
    server.use(
      http.get(`${BASE}/configurations/configurations/00000001-0000-4000-8001-000000000000`, ({ request }) => {
        const offset = new URL(request.url).searchParams.get('offset') ?? '0';
        offsets.push(offset);
        const items = offset === '0' ? filler : [{ id: '00000501-0000-4000-8001-000000000000', type: 'github', elitea_title: 'qa_gone' }];
        return HttpResponse.json({ items, total: 501, shared: { items: [], total: 0 } });
      }),
    );
    renderPanel([toolkitRow('00000003-0000-4000-8001-000000000000', 'broken-github')]);

    expect(await screen.findByText('broken-github')).toBeInTheDocument();
    await new Promise((resolve) => {
      setTimeout(resolve, 100);
    });
    expect(offsets).toEqual(['0', '500']);
    expect(screen.queryByText(/is not found/)).not.toBeInTheDocument();
  });
});

describe('credentialChecks', () => {
  const participant = (settings: unknown, entityName = 'toolkit') => ({
    key: 'toolkit::3::1',
    projectId: '00000001-0000-4000-8001-000000000000',
    details: { settings } as Record<string, unknown>,
    entityName,
  });

  it('asks the toolkit project for a project credential and the personal project for a private one', () => {
    expect(credentialChecks([participant({ github_configuration: { elitea_title: 'a', private: false } })], '9')[0]?.lookupProjectId).toBe('00000001-0000-4000-8001-000000000000');
    expect(credentialChecks([participant({ github_configuration: { elitea_title: 'a', private: true } })], '9')[0]?.lookupProjectId).toBe('9');
  });

  it('checks nothing it cannot ask about: no reference, no personal project, not a toolkit', () => {
    expect(credentialChecks([participant({ repository: 'o/r' })], '9')).toEqual([]);
    expect(credentialChecks([participant({ github_configuration: { elitea_title: 'a', private: true } })], undefined)).toEqual([]);
    expect(credentialChecks([participant({ github_configuration: { elitea_title: 'a' } }, 'application')], '9')).toEqual([]);
  });

  it('reads the attached toolkits of an agent or a pipeline, one check each (#4044)', () => {
    const agent = (entityName: string) => ({
      key: 'agent::5::1',
      projectId: '00000001-0000-4000-8001-000000000000',
      details: {
        version_details: {
          tools: [
            { type: 'github', settings: { github_configuration: { elitea_title: 'a', private: false } } },
            { type: 'application', settings: {} },
            { type: 'jira', settings: { jira_configuration: { elitea_title: 'b', private: true } } },
          ],
        },
      } as Record<string, unknown>,
      entityName,
    });
    for (const entityName of ['application', 'pipeline']) {
      const checks = credentialChecks([agent(entityName)], '9');
      expect(checks.map((check) => [check.reference.eliteaTitle, check.lookupProjectId])).toEqual([['a', '00000001-0000-4000-8001-000000000000'], ['b', '9']]);
    }
  });
});

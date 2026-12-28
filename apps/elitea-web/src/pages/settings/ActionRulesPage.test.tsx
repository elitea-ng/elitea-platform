/**
 * `ActionRulesPage`: the two parts are offered by what the person may read.
 * The permission list is the one the browser already holds; until it arrives
 * both parts are offered.
 */
import { render, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { AppProviders } from '@/app/providers/AppProviders';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { useSelectedProjectStore } from '@/widgets/app-shell';
import { server } from '@/test/setup';

import { ActionRulesPage } from './ActionRulesPage';

const BASE = '/api/v2';

function answer(...names: string[]) {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () => HttpResponse.json(names.map((name) => ({ name, enabled: true })))),
    http.get(`${BASE}/httpactions/prompt_lib/:projectID/rules`, () => HttpResponse.json({ items: [], total: 0 })),
    http.get(`${BASE}/httpactions/prompt_lib/:projectID/rule-names`, () => HttpResponse.json({ items: [], total: 0 })),
    http.get(`${BASE}/dbactions/prompt_lib/:projectID/rules`, () => HttpResponse.json({ items: [], total: 0 })),
    http.get(`${BASE}/dbactions/prompt_lib/:projectID/rule-names`, () => HttpResponse.json({ items: [], total: 0 })),
    http.get(`${BASE}/configurations/configurations/:project_id`, () => HttpResponse.json({ items: [], total: 0 })),
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  useSelectedProjectStore.setState({ project: { id: 'proj-1', name: 'Acme' } });
});

afterEach(() => {
  resetGeneratedClient();
  useSelectedProjectStore.setState({ project: null });
});

function mount(tab = '') {
  return render(
    <AppProviders>
      <ActionRulesPage tab={tab} onSelect={() => undefined} />
    </AppProviders>,
  );
}

describe('ActionRulesPage', () => {
  it('offers both parts to a person who may read both', async () => {
    answer('models.http_action_rules.list', 'models.db_action_rules.manage');
    mount();

    expect(await screen.findByRole('tab', { name: 'HTTP' })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Database' })).toBeInTheDocument();
  });

  it('offers no part, and no strip, for the one the person may neither read nor list', async () => {
    answer('models.db_action_rules.list');
    mount();

    // Both are offered until the answer is in, then the strip goes: one part is left.
    await waitFor(() => expect(screen.queryByRole('tablist')).not.toBeInTheDocument());
    expect(screen.queryByRole('tab', { name: 'HTTP' })).not.toBeInTheDocument();
  });

  it('still opens a part a link names, though it is not offered', async () => {
    answer('models.db_action_rules.list');
    mount('http');

    expect(await screen.findByText('You do not have permission to view this setting.')).toBeInTheDocument();
  });
});

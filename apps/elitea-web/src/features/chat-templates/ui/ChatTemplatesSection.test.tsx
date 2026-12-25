/**
 * Settings › General › Chat templates (issue 4237): the count out of five, the default marked, the controls only for
 * the project admin, and the server's refusals said in words (the sixth template, a taken name).
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { server } from '@/test/setup';

import { ChatTemplatesSection } from './ChatTemplatesSection';
import { guid } from '@/test/guid';

const BASE = '/api/v2';
const LIST = `${BASE}/elitea_core/chat_templates/prompt_lib/7/templates`;

function template(id: string, name: string, isDefault = false) {
  return {
    id,
    name,
    is_default: isDefault,
    participants: [{ kind: 'agent', id: '0000000b-0000-4000-8001-000000000000', project_id: '00000007-0000-4000-8001-000000000000', name: 'Triage' }],
    created_at: '2026-12-22T10:00:00Z',
    updated_at: '2026-12-22T10:00:00Z',
  };
}

let held: ReturnType<typeof template>[];

function mount(canEdit: boolean) {
  renderWithTheme(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>
      <ChatTemplatesSection projectId="7" canEdit={canEdit} />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  held = [template('00000001-0000-4000-8001-000000000000', 'Support', true), template('00000002-0000-4000-8001-000000000000', 'Release')];
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(LIST, () => HttpResponse.json({ items: held, total: held.length, limit: 5 })),
    // The picker's candidate reads: nothing to pick in these tests.
    http.get(`${BASE}/elitea_core/applications/prompt_lib/7`, () => HttpResponse.json({ rows: [], total: 0 })),
    http.get(`${BASE}/elitea_core/tools/prompt_lib/7`, () => HttpResponse.json({ rows: [], total: 0 })),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('Settings › General — Chat templates', () => {
  it('shows each template with its participants, marks the default and counts them out of five', async () => {
    mount(false);
    expect(await screen.findByTestId('chat-templates-count')).toHaveTextContent('2 of 5 templates');
    const rows = screen.getAllByTestId('chat-template-row');
    expect(rows).toHaveLength(2);
    expect(within(rows[0]!).getByTestId('chat-template-default-chip')).toBeInTheDocument();
    expect(within(rows[1]!).queryByTestId('chat-template-default-chip')).not.toBeInTheDocument();
    expect(within(rows[0]!).getByText('Triage')).toBeInTheDocument();
  });

  it('offers no write control to a member without the settings permission', async () => {
    mount(false);
    await screen.findByTestId('chat-templates-count');
    expect(screen.queryByTestId('chat-template-add')).not.toBeInTheDocument();
    expect(screen.queryByTestId('chat-template-edit')).not.toBeInTheDocument();
    expect(screen.queryByTestId('chat-template-delete')).not.toBeInTheDocument();
  });

  it('turns "+ Template" off at five', async () => {
    held = [1, 2, 3, 4, 5].map((id) => template(guid(id), `T${String(id)}`, id === 1));
    mount(true);
    await screen.findByTestId('chat-templates-count');
    expect(screen.getByTestId('chat-template-add')).toBeDisabled();
  });

  it('creates a template and says the server\'s refusal when the name is taken', async () => {
    const bodies: unknown[] = [];
    server.use(
      http.post(LIST, async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json({ error: 'name taken', code: 'chat_template_name_taken' }, { status: 409 });
      }),
    );
    const user = userEvent.setup();
    mount(true);
    await user.click(await screen.findByTestId('chat-template-add'));
    const dialog = await screen.findByTestId('chat-template-dialog');
    await user.type(within(dialog).getByTestId('chat-template-name'), 'Support');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await within(dialog).findByTestId('chat-template-error')).toHaveTextContent('already has that name');
    await waitFor(() => {
      expect(bodies).toEqual([{ name: 'Support', is_default: false, participants: [] }]);
    });
  });

  it('deletes a template through the server', async () => {
    let deleted = '';
    server.use(
      http.delete(`${LIST}/:id`, ({ params }) => {
        deleted = String(params['id']);
        held = held.filter((entry) => String(entry.id) !== deleted);
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const user = userEvent.setup();
    mount(true);
    await screen.findByTestId('chat-templates-count');
    await user.click(screen.getAllByTestId('chat-template-delete')[1]!);
    await waitFor(() => expect(screen.getByTestId('chat-templates-count')).toHaveTextContent('1 of 5 templates'));
    expect(deleted).toBe('00000002-0000-4000-8001-000000000000');
  });
});

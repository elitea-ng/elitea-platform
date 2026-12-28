import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from '@tanstack/react-router';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { server } from '../../test/setup';

import { ConversationSkillsSection, type ConversationSkillsSectionProps } from './ConversationSkillsSection';
import { guid } from '@/test/guid';

interface Pin {
  id: string;
  kind: 'project' | 'listing';
  skill_id?: string | undefined;
  listing_id?: string | undefined;
  listing_version_id?: string | undefined;
  name: string;
  description: string;
  version_name?: string;
  trust: { state: 'trusted' | 'untrusted' };
  available: boolean;
  pinned_by: string;
  pinned_at: string;
}

const skillGuid = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

function pin(id: string, name: string, overrides: Partial<Pin> = {}): Pin {
  return {
    id,
    kind: 'project',
    skill_id: skillGuid(Number(id.slice(0, 8)) + 100),
    name,
    description: '',
    trust: { state: 'trusted' },
    available: true,
    pinned_by: '00000007-0000-4000-8001-000000000000',
    pinned_at: '2026-11-16T10:00:00Z',
    ...overrides,
  };
}

const LIST = '/api/v2/elitea_core/conversation_skills/prompt_lib/:projectId/:conversationId';

interface Backend {
  pins: Pin[];
  posted: unknown[];
  deleted: string[];
  pinStatus: number;
  modelSkills: boolean;
  settings: unknown[];
}

function mockBackend(initial: Pin[], overrides: Partial<Backend> = {}): Backend {
  const backend: Backend = { pins: [...initial], posted: [], deleted: [], pinStatus: 201, modelSkills: true, settings: [], ...overrides };
  server.use(
    http.get('/api/v2/social/author', () => HttpResponse.json({ id: '00000007-0000-4000-8001-000000000000', name: 'Dana' })),
    http.get(LIST, () => HttpResponse.json({ rows: backend.pins, total: backend.pins.length, max: 5, model_skills: backend.modelSkills })),
    http.put('/api/v2/elitea_core/conversation_skill_settings/prompt_lib/:projectId/:conversationId', async ({ request }) => {
      const body = (await request.json()) as { model_skills: boolean };
      backend.settings.push(body);
      backend.modelSkills = body.model_skills;
      return HttpResponse.json({ model_skills: body.model_skills });
    }),
    http.post(LIST, async ({ request }) => {
      const body = (await request.json()) as { skill_id: string };
      backend.posted.push(body);
      if (backend.pinStatus !== 201) return HttpResponse.json({ error: 'nope' }, { status: backend.pinStatus });
      const created = pin(guid(backend.pins.length + 20), `Skill ${body.skill_id}`, { skill_id: body.skill_id });
      backend.pins.push(created);
      return HttpResponse.json(created, { status: 201 });
    }),
    http.delete('/api/v2/elitea_core/conversation_skill/prompt_lib/:projectId/:conversationId/:pinId', ({ params }) => {
      backend.deleted.push(String(params['pinId']));
      backend.pins = backend.pins.filter((entry) => String(entry.id) !== params['pinId']);
      return new HttpResponse(null, { status: 204 });
    }),
    http.get('/api/v2/elitea_core/skills/prompt_lib/:projectId', () =>
      HttpResponse.json({
        rows: [
          { id: skillGuid(101), name: 'Triage' },
          { id: '00000200-0000-4000-8001-000000000000', name: 'Release notes' },
          { id: skillGuid(201), name: 'Changelog' },
        ],
        total: 3,
      }),
    ),
  );
  return backend;
}

function mount(props: Partial<ConversationSkillsSectionProps> = {}): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const section = (): ReactNode => (
    <ConversationSkillsSection projectId={'00000005-0000-4000-8001-000000000000'} conversationId="conv-1" {...props} />
  );
  const rootRoute = createRootRoute({ component: section });
  const router = createRouter({
    routeTree: rootRoute.addChildren([
      createRoute({ getParentRoute: () => rootRoute, path: '/marketplace', component: () => null }),
    ]),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  });
  renderWithTheme(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

describe('ConversationSkillsSection', () => {
  afterEach(() => {
    resetGeneratedClient();
  });

  it('lists the pins apart from the participants, with who pinned them, a Marketplace label and an untrusted badge', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    mockBackend([
      pin('00000001-0000-4000-8001-000000000000', 'Triage'),
      pin('00000002-0000-4000-8001-000000000000', 'Forked', { trust: { state: 'untrusted' }, pinned_by: '00000009-0000-4000-8001-000000000000' }),
      pin('00000003-0000-4000-8001-000000000000', 'Reviewer', { kind: 'listing', skill_id: undefined, listing_id: '00000004-0000-4000-8001-000000000000', listing_version_id: '00000006-0000-4000-8001-000000000000', version_name: 'v1.2', trust: { state: 'untrusted' } }),
    ]);
    mount({ personName: (id) => (id === '00000009-0000-4000-8001-000000000000' ? 'Alex' : undefined) });

    const section = await screen.findByTestId('conversation-skills');
    expect(await within(section).findByText('Triage')).toBeInTheDocument();
    expect(within(section).getByText('Skills (3)')).toBeInTheDocument();
    expect(within(section).getByTestId('conversation-skill-pinned-by-00000001-0000-4000-8001-000000000000')).toHaveTextContent('Pinned by you');
    expect(within(section).getByTestId('conversation-skill-pinned-by-00000002-0000-4000-8001-000000000000')).toHaveTextContent('Pinned by Alex');
    expect(within(section).getByTestId('conversation-skill-untrusted-00000002-0000-4000-8001-000000000000')).toHaveTextContent('Untrusted');
    expect(within(section).getByTestId('conversation-skill-untrusted-00000003-0000-4000-8001-000000000000')).toBeInTheDocument();
    expect(within(section).queryByTestId('conversation-skill-untrusted-00000001-0000-4000-8001-000000000000')).not.toBeInTheDocument();
    expect(within(section).getByText('Marketplace v1.2')).toBeInTheDocument();
  });

  // issue 3397: Try it and Use in a chat pin a listing, which is untrusted by
  // design even when it is your own (ADR-0051 A1.6). The badge said "written
  // in another project", which is wrong for your own listing.
  it('explains a listing pin is always untrusted, and keeps the other-project text for a project skill', async () => {
    const user = userEvent.setup();
    configureGeneratedClient({ baseUrl: '/api/v2' });
    mockBackend([
      pin('00000002-0000-4000-8001-000000000000', 'Forked', { trust: { state: 'untrusted' } }),
      pin('00000003-0000-4000-8001-000000000000', 'Reviewer', { kind: 'listing', skill_id: undefined, listing_id: '00000004-0000-4000-8001-000000000000', listing_version_id: '00000006-0000-4000-8001-000000000000', version_name: 'v1.2', trust: { state: 'untrusted' } }),
    ]);
    mount();

    const section = await screen.findByTestId('conversation-skills');
    await user.hover(await within(section).findByTestId('conversation-skill-untrusted-00000003-0000-4000-8001-000000000000'));
    expect(await screen.findByRole('tooltip')).toHaveTextContent('A Marketplace listing always runs untrusted in a chat, your own listing too.');
    await user.unhover(within(section).getByTestId('conversation-skill-untrusted-00000003-0000-4000-8001-000000000000'));
    await waitFor(() => expect(screen.queryByRole('tooltip')).not.toBeInTheDocument());

    await user.hover(within(section).getByTestId('conversation-skill-untrusted-00000002-0000-4000-8001-000000000000'));
    expect(await screen.findByRole('tooltip')).toHaveTextContent('Written in another project.');
  });

  it('says a pin is not applied for the caller when they cannot read the skill', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    mockBackend([pin('00000001-0000-4000-8001-000000000000', 'Triage'), pin('00000002-0000-4000-8001-000000000000', 'Hidden', { available: false })]);
    mount();
    expect(await screen.findByTestId('conversation-skill-unavailable-00000002-0000-4000-8001-000000000000')).toHaveTextContent('Not applied for you');
    expect(screen.queryByTestId('conversation-skill-unavailable-00000001-0000-4000-8001-000000000000')).not.toBeInTheDocument();
  });

  it('shows no section for a conversation that is not saved yet', () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    mockBackend([]);
    mount({ conversationId: undefined });
    expect(screen.queryByTestId('conversation-skills')).not.toBeInTheDocument();
  });

  it('says so when there are no pins', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    mockBackend([]);
    mount();
    expect(await screen.findByTestId('conversation-skills-empty')).toHaveTextContent('No skills pinned.');
  });

  it('adds a project skill that is not pinned yet and shows the new list', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const backend = mockBackend([pin('00000001-0000-4000-8001-000000000000', 'Triage')]);
    mount();
    const user = userEvent.setup();

    await user.click(await screen.findByTestId('conversation-skills-add'));
    const menu = await screen.findByTestId('conversation-skills-menu');
    // Triage (id 101) is pinned already, so it is not offered again.
    expect(await within(menu).findByText('Changelog')).toBeInTheDocument();
    expect(within(menu).queryByText('Triage')).not.toBeInTheDocument();
    await user.click(within(menu).getByTestId('conversation-skills-option-00000200-0000-4000-8001-000000000000'));

    await waitFor(() => expect(backend.posted).toEqual([{ skill_id: '00000200-0000-4000-8001-000000000000' }]));
    expect(await screen.findByText('Skills (2)')).toBeInTheDocument();
  });

  it('removes a pin', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const backend = mockBackend([pin('00000001-0000-4000-8001-000000000000', 'Triage'), pin('00000002-0000-4000-8001-000000000000', 'Release notes')]);
    mount();
    const user = userEvent.setup();

    await user.click(await screen.findByRole('button', { name: 'Remove Triage from this conversation' }));
    await waitFor(() => expect(backend.deleted).toEqual(['00000001-0000-4000-8001-000000000000']));
    expect(await screen.findByText('Skills (1)')).toBeInTheDocument();
    expect(screen.queryByText('Triage')).not.toBeInTheDocument();
  });

  it('stops offering Add at five skills', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    mockBackend([pin('00000001-0000-4000-8001-000000000000', 'A'), pin('00000002-0000-4000-8001-000000000000', 'B'), pin('00000003-0000-4000-8001-000000000000', 'C'), pin('00000004-0000-4000-8001-000000000000', 'D'), pin('00000005-0000-4000-8001-000000000000', 'E')]);
    mount();
    await screen.findByText('Skills (5)');
    expect(screen.getByTestId('conversation-skills-add')).toBeDisabled();
  });

  it('gives the server\'s refusal in words: five skills, or a skill the caller cannot use', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const backend = mockBackend([pin('00000001-0000-4000-8001-000000000000', 'Triage')], { pinStatus: 409 });
    mount();
    const user = userEvent.setup();
    await user.click(await screen.findByTestId('conversation-skills-add'));
    await user.click(await screen.findByTestId('conversation-skills-option-00000200-0000-4000-8001-000000000000'));
    expect(await screen.findByTestId('conversation-skills-refusal')).toHaveTextContent('A conversation holds at most five skills.');

    backend.pinStatus = 404;
    await user.click(screen.getByTestId('conversation-skills-add'));
    await user.click(await screen.findByTestId('conversation-skills-option-00000201-0000-4000-8001-000000000000'));
    await waitFor(() =>
      expect(screen.getByTestId('conversation-skills-refusal')).toHaveTextContent('That skill is not available to you.'),
    );
  });

  it('only lists for a reader who may not write to the conversation', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    mockBackend([pin('00000001-0000-4000-8001-000000000000', 'Triage')]);
    mount({ readOnly: true });
    await screen.findByText('Triage');
    expect(screen.queryByTestId('conversation-skills-add')).not.toBeInTheDocument();
    expect(screen.queryByTestId('conversation-skill-remove-00000001-0000-4000-8001-000000000000')).not.toBeInTheDocument();
  });

  // ADR-0050 amendment 3, decision 3: the conversation's "Let the model use project skills", on by default.
  it('shows "Let the model use project skills" on by default and turns it off', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const backend = mockBackend([]);
    mount();
    const toggle = await screen.findByRole('switch', { name: 'Let the model use project skills' });
    expect(toggle).toBeChecked();

    await userEvent.click(toggle);

    await waitFor(() => expect(backend.settings).toEqual([{ model_skills: false }]));
    await waitFor(() => expect(screen.getByRole('switch', { name: 'Let the model use project skills' })).not.toBeChecked());
  });

  it('shows the setting as the server holds it and lets a reader who may not write only see it', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    mockBackend([], { modelSkills: false });
    mount({ readOnly: true });
    const toggle = await screen.findByRole('switch', { name: 'Let the model use project skills' });
    expect(toggle).not.toBeChecked();
    expect(toggle).toBeDisabled();
  });

  it('shows no section on a server that has no conversation skills', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    let asked = false;
    server.use(
      http.get('/api/v2/social/author', () => HttpResponse.json({ id: '00000007-0000-4000-8001-000000000000' })),
      http.get(LIST, () => {
        asked = true;
        return HttpResponse.json({ error: 'not found' }, { status: 404 });
      }),
    );
    mount();
    await waitFor(() => expect(asked).toBe(true));
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByTestId('conversation-skills')).not.toBeInTheDocument();
  });

  it('says so when the list cannot be read', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    server.use(
      http.get('/api/v2/social/author', () => HttpResponse.json({ id: '00000007-0000-4000-8001-000000000000' })),
      http.get(LIST, () => HttpResponse.json({ error: 'boom' }, { status: 500 })),
    );
    mount();
    expect(await screen.findByTestId('conversation-skills-error')).toHaveTextContent('could not be loaded');
  });
});

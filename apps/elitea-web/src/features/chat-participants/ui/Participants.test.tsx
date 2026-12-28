/**
 * DEFECT: the participants rail could never render its "Users" row.
 *
 * `Participants` filtered the user group through `entities/participant`'s
 * `isParticipantStillActive` before handing it to the layout. That predicate
 * keys off the camelCase DOMAIN shape (`entityName`), while every row here is
 * the raw snake_case wire row (`entity_name`) `GET /elitea_core/conversation/
 * prompt_lib/{p}/{c}` returns — so it matched nothing and answered falsy for
 * all of them. And on the right shape it answers `false` for `user` anyway,
 * deliberately: the baseline's only caller is the last-message Regenerate
 * gate (`ChatMessageWrapper.jsx:148`), where a user is correctly "not
 * something a turn can be re-addressed to".
 *
 * The baseline rail (`ExpandedParticipantsList.jsx:50-56`) applies no
 * liveness check at all — user rows render there, filtered by `entity_name`
 * and sorted. These tests use the wire rows verbatim, `meta.user_name`
 * (overlaid server-side by `ListParticipants`) included, because a
 * camelCase-shaped fixture is exactly what hid the defect from the unit
 * suite in the first place.
 *
 * `useGetCurrentAuthor` (read by `ParticipantItemRow` for the self-exclusion
 * rule) is substituted at the network boundary per R-M1, the same wiring
 * `ExpandedParticipants/ParticipantItemRow.test.tsx` established.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ThemeProvider } from '@mui/material/styles';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import type { ComponentType } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { McpConnectionContext, type McpConnectionProps } from '@/entities/mcp';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { server } from '../../../test/setup';

import { ParticipantDetailsProvider } from '../lib/context/ParticipantDetailsContext';

import { Participants } from './Participants';
import { guid } from '@/test/guid';

const BASE = '/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

afterEach(() => {
  resetGeneratedClient();
});

/** One user participant exactly as the conversation payload states it. */
function userRow(id: string, userName: string): Record<string, unknown> {
  return { id: guid(Number(id) + 100), entity_name: 'user', entity_meta: { id }, meta: { user_name: userName } };
}

function renderRail(participants: readonly Record<string, unknown>[], inspector = false, onAddParticipants?: () => void): void {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(http.get(`${BASE}/social/author`, () => HttpResponse.json({ id: '1', name: 'Reader' })));

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <Participants participants={participants as never} inspector={inspector} {...(onAddParticipants ? { onAddParticipants } : {})} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

describe('Participants — the users row', () => {
  it('renders a user participant carried on the raw snake_case wire shape', async () => {
    renderRail([userRow('3', 'Bob Builder')]);

    await waitFor(() => {
      expect(screen.getByTestId('users-section')).toBeTruthy();
    });
    expect(screen.getByText('Bob Builder')).toBeTruthy();
  });

  it('renders the enriched name from meta.user_name, which only the wire shape spells', async () => {
    renderRail([userRow('3', 'Bob Builder'), userRow('00000004-0000-4000-8001-000000000000', 'Ada Lovelace')]);

    await waitFor(() => {
      expect(screen.getByTestId('users-section')).toBeTruthy();
    });
    expect(screen.getByText('Bob Builder')).toBeTruthy();
    expect(screen.getByText('Ada Lovelace')).toBeTruthy();
  });

  it('lists one user once when two participant rows name the same user', async () => {
    renderRail([userRow('3', 'Bob Builder'), { ...userRow('3', 'Bob Builder'), id: '00000999-0000-4000-8001-000000000000' }]);

    await waitFor(() => expect(screen.getByTestId('users-section')).toBeTruthy());
    expect(screen.getAllByText('Bob Builder')).toHaveLength(1);
  });

  it('stacks the users one per line in the desktop inspector', async () => {
    renderRail([userRow('3', 'Bob Builder'), userRow('00000004-0000-4000-8001-000000000000', 'Ada Lovelace')], true);

    const section = await screen.findByTestId('users-section');
    expect(getComputedStyle(section.firstElementChild as HTMLElement).flexDirection).toBe('column');
  });

  /** No user participants must still mean no row — the fix must not produce an empty one. */
  it('renders no users row when the conversation has no user participants', () => {
    renderRail([]);

    expect(screen.queryByTestId('users-section')).toBeNull();
    expect(screen.getByTestId('participants-container')).toBeTruthy();
  });
});

describe('Participants — the "+N" overflow (#1964)', () => {
  const EIGHT = ['A', 'B', 'C', 'D', 'E', 'F', 'G', 'H'].map((initial, index) => userRow(String(index + 1), `${initial} Person`));

  it('expands to list the hidden participants and collapses again', async () => {
    renderRail(EIGHT, true);

    const toggle = await screen.findByTestId('users-overflow-toggle');
    expect(toggle.textContent).toBe('+3');
    expect(screen.queryByTestId('users-overflow-list')).toBeNull();
    expect(screen.queryByText('F Person')).toBeNull();

    fireEvent.click(toggle);

    const list = await screen.findByTestId('users-overflow-list');
    expect(list.textContent).toContain('F Person');
    expect(list.textContent).toContain('H Person');
    expect(screen.getByTestId('users-overflow-toggle').getAttribute('aria-expanded')).toBe('true');

    fireEvent.click(screen.getByTestId('users-overflow-toggle'));
    expect(screen.queryByTestId('users-overflow-list')).toBeNull();
  });

  it('offers the remove action on a hidden participant', async () => {
    const onDelete = vi.fn();
    configureGeneratedClient({ baseUrl: BASE });
    server.use(http.get(`${BASE}/social/author`, () => HttpResponse.json({ id: '1', name: 'Reader' })));
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <Participants participants={EIGHT as never} inspector onDeleteParticipant={onDelete} />
        </ThemeProvider>
      </QueryClientProvider>,
    );

    fireEvent.click(await screen.findByTestId('users-overflow-toggle'));
    const hidden = (await screen.findByTestId('users-overflow-list')).firstElementChild as HTMLElement;
    fireEvent.mouseEnter(hidden);
    expect(await within(hidden).findByTestId('DeleteIcon')).toBeTruthy();
  });
});

describe('Participants — the header', () => {
  /**
   * Issue 1620 once put a second person-plus icon ("Save as team") beside the
   * add button and the owner read it as a double add button; the header
   * carries exactly one add control. Save as team lives in the Chats list's
   * row menu.
   */
  it('renders exactly one add button', async () => {
    renderRail([userRow('3', 'Bob Builder')], false, () => {});

    await waitFor(() => expect(screen.getByTestId('participants-add-button')).toBeTruthy());
    const header = screen.getByTestId('participants-add-button').parentElement as HTMLElement;
    expect(header.querySelectorAll('[data-testid="participants-add-button"]')).toHaveLength(1);
    expect(header.querySelectorAll('svg[data-testid$="AddAltOutlinedIcon"], svg[data-testid^="GroupAdd"]')).toHaveLength(1);
  });
});

describe('Participants — a Local work thread (issue 3055)', () => {
  const rows = [
    { id: '00000021-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000005-0000-4000-8001-000000000000', name: 'Coder' }, entity_settings: {} },
    { id: '00000022-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000007-0000-4000-8001-000000000000', name: 'Flow' }, entity_settings: { agent_type: 'pipeline' } },
    { id: '00000023-0000-4000-8001-000000000000', entity_name: 'toolkit', entity_meta: { id: '00000004-0000-4000-8001-000000000000', name: 'Jira' }, entity_settings: { toolkit_type: 'jira' } },
  ];

  const sections = (): string[] => [...document.querySelectorAll('[data-testid^="participants-section-"]')].map((node) => node.getAttribute('data-testid') ?? '');

  function renderContext(context: 'chat' | 'local_work'): void {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(`${BASE}/social/author`, () => HttpResponse.json({ id: '1', name: 'Reader' })),
      http.get(`${BASE}/elitea_core/application/prompt_lib/:project/:id`, ({ params }) => HttpResponse.json({ id: params['id'], name: 'Agent', versions: [] })),
      http.get(`${BASE}/elitea_core/tool/prompt_lib/:project/:id`, ({ params }) => HttpResponse.json({ id: params['id'], name: 'Jira', type: 'jira', settings: {} })),
    );
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <ParticipantDetailsProvider participants={rows as never}>
            <Participants participants={rows as never} inspector context={context} />
          </ParticipantDetailsProvider>
        </ThemeProvider>
      </QueryClientProvider>,
    );
  }

  it('lists the agents only: no toolkit or pipeline section', () => {
    renderContext('local_work');
    expect(sections()).toEqual(['participants-section-Agents']);
  });

  it('keeps every section in the chat', () => {
    renderContext('chat');
    expect(sections()).toEqual(['participants-section-Agents', 'participants-section-Pipelines', 'participants-section-Toolkits']);
  });
});

// Issue 3536: a toolkit created from the chat's "+" > Create MCP was stored with empty `entity_settings` (no
// `toolkit_type`). The grouping called `type.startsWith` on the missing type and the chat page crashed on every open.
describe('Participants — a toolkit row with no toolkit_type (issue 3536)', () => {
  const sections = (): string[] => [...document.querySelectorAll('[data-testid^="participants-section-"]')].map((node) => node.getAttribute('data-testid') ?? '');

  function renderRows(rows: readonly Record<string, unknown>[]): void {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(`${BASE}/social/author`, () => HttpResponse.json({ id: '1', name: 'Reader' })),
      http.get(`${BASE}/elitea_core/tool/prompt_lib/:project/:id`, ({ params }) => HttpResponse.json({ id: params['id'], name: 'Wiki', type: 'mcp', settings: {} })),
    );
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <ParticipantDetailsProvider participants={rows as never}>
            <Participants participants={rows as never} inspector isMcpVisible />
          </ParticipantDetailsProvider>
        </ThemeProvider>
      </QueryClientProvider>,
    );
  }

  it('renders the row under Toolkits instead of throwing', () => {
    renderRows([{ id: '00000031-0000-4000-8001-000000000000', entity_name: 'toolkit', entity_meta: { id: '00000028-0000-4000-8001-000000000000', project_id: '00000019-0000-4000-8001-000000000000', name: 'qa5-wiki' }, entity_settings: {} }]);
    expect(sections()).toEqual(['participants-section-Toolkits']);
  });

  it('renders the row under MCPs when its meta marks it as one', () => {
    renderRows([{ id: '00000031-0000-4000-8001-000000000000', entity_name: 'toolkit', entity_meta: { id: '00000028-0000-4000-8001-000000000000', project_id: '00000019-0000-4000-8001-000000000000', name: 'qa5-wiki' }, entity_settings: {}, meta: { mcp: true } }]);
    expect(sections()).toEqual(['participants-section-MCPs']);
  });
});

/**
 * Issue 3959: Chat > Participants > MCPs showed only the MCP's name: no
 * status, no Log in, no Log out. The row now reads the MCP's connection state
 * from `entities/mcp`'s slot (the app fills it from `features/mcps`).
 */
describe('Participants — an MCP row\'s connection state (issue 3959)', () => {
  const MCP_ROW = {
    id: '00000041-0000-4000-8001-000000000000',
    entity_name: 'toolkit',
    entity_meta: { id: '00000007-0000-4000-8001-000000000000', project_id: '00000005-0000-4000-8001-000000000000', name: 'Context7' },
    entity_settings: { toolkit_type: 'mcp', mcp_server_url: 'https://mcp.example.com/mcp' },
    meta: { mcp: true },
  };

  function gateSaying(isConnected: boolean, seen: { url?: string | undefined; projectId?: unknown } = {}): ComponentType<McpConnectionProps> {
    return function FakeGate({ mcp, projectId, children }: McpConnectionProps) {
      seen.url = mcp.settings?.url;
      seen.projectId = projectId;
      return children({
        isConnected,
        loginAction: isConnected ? null : <button type="button">Fake log in</button>,
        logoutAction: isConnected ? <button type="button">Fake log out</button> : null,
      });
    };
  }

  function renderMcpRow(gate: ComponentType<McpConnectionProps>): void {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(`${BASE}/social/author`, () => HttpResponse.json({ id: '1', name: 'Reader' })),
      http.get(`${BASE}/elitea_core/tool/prompt_lib/:project/:id`, ({ params }) =>
        HttpResponse.json({ id: params['id'], name: 'Context7', type: 'mcp', meta: { mcp: true }, settings: { url: 'https://mcp.example.com/mcp' } })),
    );
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <McpConnectionContext.Provider value={gate}>
            <ParticipantDetailsProvider participants={[MCP_ROW] as never}>
              <Participants participants={[MCP_ROW] as never} isMcpVisible />
            </ParticipantDetailsProvider>
          </McpConnectionContext.Provider>
        </ThemeProvider>
      </QueryClientProvider>,
    );
  }

  it('says a not-connected MCP is disconnected, with a Log in link', async () => {
    const seen: { url?: string | undefined; projectId?: unknown } = {};
    renderMcpRow(gateSaying(false, seen));

    expect(await screen.findByText(/The Context7 mcp server is disconnected\. Reconnect it to use\./)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Fake log in' })).toBeInTheDocument();
    expect(seen.url).toBe('https://mcp.example.com/mcp');
    expect(seen.projectId).toBe('00000005-0000-4000-8001-000000000000');
  });

  it('shows no warning and no Log in for a connected MCP', async () => {
    renderMcpRow(gateSaying(true));

    expect(await screen.findByText('Context7')).toBeInTheDocument();
    // Settled: the details fetch (which names the MCP's URL) has to land before an absence means anything.
    await waitFor(() => expect(screen.queryByText(/mcp server is disconnected/)).not.toBeInTheDocument());
    expect(screen.queryByRole('button', { name: 'Fake log in' })).not.toBeInTheDocument();
  });
});

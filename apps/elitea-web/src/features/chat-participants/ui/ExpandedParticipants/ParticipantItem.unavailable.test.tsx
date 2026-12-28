/**
 * #3982: a toolkit participant whose TYPE the agent worker cannot run shows the
 * type catalogue's reason in the chat participant list instead of looking
 * healthy; a toolkit the catalogue offers shows no warning. The catalogue is
 * answered at the network boundary (MSW), as the server serves it.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ThemeProvider } from '@mui/material/styles';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { fireEvent, render, screen } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { server } from '../../../../test/setup';

import CollapsedParticipantsList from '../CollapsedParticipants/CollapsedParticipantsList';

import ParticipantItem from './ParticipantItem';
import ParticipantWarning from './ParticipantWarning';

const BASE = '/api/v2';
const REASON = "Agents, chats and pipelines can't use this toolkit yet: this deployment's agent worker does not run toolkits from the inventory provider.";
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function toolkitParticipant(id: string, name: string, toolkitType: string): Record<string, unknown> {
  return {
    entity_name: 'toolkit',
    entity_meta: { id, project_id: '00000001-0000-4000-8001-000000000000', name },
    entity_settings: { toolkit_type: toolkitType },
    meta: { name },
  };
}

function renderItem(participant: Record<string, unknown>, onDelete?: () => void): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function Root() {
    return (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider
          theme={theme}
          defaultMode={DEFAULT_COLOR_SCHEME}
        >
          <ParticipantItem
            participant={participant}
            {...(onDelete === undefined ? {} : { onDelete })}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
  }
  const router = createRouter({
    routeTree: createRootRoute({ component: Root }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => '1' } },
  });
  render(<RouterProvider router={router} />);
}

describe('chat participant list — toolkits the agent worker cannot run (#3982)', () => {
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(`${BASE}/elitea_core/toolkits/prompt_lib/00000001-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({
          inventory_search: { metadata: { hidden: true, unavailable: true, unavailable_reason: REASON } },
          github: { metadata: { label: 'GitHub' } },
        }),
      ),
    );
  });

  afterEach(() => {
    resetGeneratedClient();
  });

  it('shows the reason on an attached inventory_search toolkit', async () => {
    renderItem(toolkitParticipant('00000003-0000-4000-8001-000000000000', 'Code graph', 'inventory_search'));
    expect(await screen.findByText(REASON)).toBeInTheDocument();
  });

  it('shows no warning on a toolkit the catalogue offers', async () => {
    renderItem(toolkitParticipant('00000004-0000-4000-8001-000000000000', 'Repo', 'github'));
    expect(await screen.findByText('Repo')).toBeInTheDocument();
    expect(screen.queryByText(REASON)).not.toBeInTheDocument();
  });
  it('keeps an attached unavailable toolkit removable', async () => {
    renderItem(toolkitParticipant('00000003-0000-4000-8001-000000000000', 'Code graph', 'inventory_search'), () => {});
    const reason = await screen.findByText(REASON);
    fireEvent.mouseEnter(reason.closest('[class*="MuiBox-root"]')!.parentElement!);
    expect(await screen.findByRole('button', { name: /remove/i })).toBeInTheDocument();
  });

  it('shows the reason in the collapsed list too', async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <ThemeProvider
          theme={theme}
          defaultMode={DEFAULT_COLOR_SCHEME}
        >
          <CollapsedParticipantsList participants={[toolkitParticipant('00000003-0000-4000-8001-000000000000', 'Code graph', 'inventory_search')]} />
        </ThemeProvider>
      </QueryClientProvider>,
    );
    expect(await screen.findByText(REASON)).toBeInTheDocument();
  });

  it('lets an actionable warning keep its place ahead of the reason', () => {
    render(
      <ThemeProvider
        theme={theme}
        defaultMode={DEFAULT_COLOR_SCHEME}
      >
        <ParticipantWarning
          blockedToolkitNames={['Wikis']}
          unavailableToolkitReason={REASON}
        />
      </ThemeProvider>,
    );
    expect(screen.getByText(/blocked by your organization/i)).toBeInTheDocument();
    expect(screen.queryByText(REASON)).not.toBeInTheDocument();
  });
});

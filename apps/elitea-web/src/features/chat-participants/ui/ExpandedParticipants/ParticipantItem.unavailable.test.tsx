/**
 * #3982: a toolkit participant whose TYPE the agent worker cannot run shows the
 * type catalogue's reason in the chat participant list instead of looking
 * healthy; a toolkit the catalogue offers shows no warning. The catalogue is
 * answered at the network boundary (MSW), as the server serves it.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { server } from '../../../../test/setup';

import ParticipantItem from './ParticipantItem';

const BASE = '/api/v2';
const REASON = "Agents and chats cannot use this toolkit yet: this deployment's agent worker does not run toolkits from the inventory provider.";
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function toolkitParticipant(id: number, name: string, toolkitType: string): Record<string, unknown> {
  return {
    entity_name: 'toolkit',
    entity_meta: { id, project_id: 1, name },
    entity_settings: { toolkit_type: toolkitType },
    meta: { name },
  };
}

function renderItem(participant: Record<string, unknown>): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider
        theme={theme}
        defaultMode={DEFAULT_COLOR_SCHEME}
      >
        <ParticipantItem participant={participant} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

describe('chat participant list — toolkits the agent worker cannot run (#3982)', () => {
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(`${BASE}/elitea_core/toolkits/prompt_lib/1`, () =>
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
    renderItem(toolkitParticipant(3, 'Code graph', 'inventory_search'));
    expect(await screen.findByText(REASON)).toBeInTheDocument();
  });

  it('shows no warning on a toolkit the catalogue offers', async () => {
    renderItem(toolkitParticipant(4, 'Repo', 'github'));
    expect(await screen.findByText('Repo')).toBeInTheDocument();
    expect(screen.queryByText(REASON)).not.toBeInTheDocument();
  });
});

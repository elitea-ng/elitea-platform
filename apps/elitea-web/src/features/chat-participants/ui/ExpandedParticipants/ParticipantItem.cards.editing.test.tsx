/**
 * The "Viewing..." / "Editing..." label of an open participant compares the entity's project with the PUBLIC project
 * as the server names it (a number), not with the word 'public' (issue 3962).
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { renderAttentionCard, type AttentionCardProps } from './ParticipantItem.cards';
import { participantItemStyles } from './ParticipantItem.styles';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function card(projectId: string): AttentionCardProps {
  return {
    isActive: true, collapsed: false, displayName: 'Agent', iconNode: null, isBeingEdited: true,
    s: participantItemStyles(theme as never), onClickHandler: () => undefined, onMouseEnter: () => undefined, onMouseLeave: () => undefined,
    containerInfoRow: null, participant: {}, showEditButton: false, isHovering: false,
    entityMeta: { id: '00000007-0000-4000-8001-000000000000', project_id: projectId }, shouldDisableThisItem: false, hasMisconfigurationErrors: false, mcpIsDisconnected: false,
    someToolsAreUnavailable: false, blockedToolkitNames: undefined, isVersionUnavailable: false, isPublishedAgentGone: false,
    remoteMcpLoggedOut: false, spOAuthLoggedOut: false, spConfig: undefined, handleEditClick: () => undefined, isToolkitParticipant: false,
  };
}

function show(projectId: string): void {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>{renderAttentionCard(card(projectId))}</ThemeProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(http.get('*/elitea_core/platform_settings/prompt_lib', () => HttpResponse.json({ public_project_id: '00000001-0000-4000-8001-000000000000' })));
});
afterEach(() => {
  resetGeneratedClient();
});

describe('the open participant\'s label', () => {
  it('says Viewing for an entity of the public project (project id 1, a number)', async () => {
    show('00000001-0000-4000-8001-000000000000');
    expect(await screen.findByText('Viewing...')).toBeInTheDocument();
  });

  it('says Editing for an entity of another project', async () => {
    show('00000005-0000-4000-8001-000000000000');
    expect(await screen.findByText('Editing...')).toBeInTheDocument();
  });
});

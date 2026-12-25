/**
 * #6774: typing "#" in the composer opened a picker mode with no picker on
 * screen. These tests pin the picker itself: it searches with the text after
 * the "#", it says so when nothing matches, and a pick hands the "+" menu's
 * selection shape (with a pipeline marked as one) to the attach handler.
 */
import type { ReactNode } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { participantsState } from './__mocks__/HashParticipantPopup.mock';
import { HashParticipantPopup, toHashSelection } from './HashParticipantPopup';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

function wrap(node: ReactNode): ReactNode {
  return (
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>{node}</ThemeProvider>
    </QueryClientProvider>
  );
}

beforeEach(() => {
  participantsState.lastParams = undefined;
  participantsState.result = { participants: [], total: 0, isLoading: false, isFetching: false, isError: false, error: undefined };
});

describe('HashParticipantPopup (#6774)', () => {
  it('shows an empty state when the project has no agents or pipelines', () => {
    render(wrap(<HashParticipantPopup query="#" projectId={'00000007-0000-4000-8001-000000000000'} onSelect={vi.fn()} onClose={vi.fn()} />));
    expect(screen.getByTestId('chat-hash-participant-popup')).toBeInTheDocument();
    expect(screen.getByText('No matching results')).toBeInTheDocument();
  });

  it('searches agents and pipelines with the text after the "#"', () => {
    render(wrap(<HashParticipantPopup query="#rev" projectId={'00000007-0000-4000-8001-000000000000'} onSelect={vi.fn()} onClose={vi.fn()} />));
    expect(participantsState.lastParams).toMatchObject({ projectId: '00000007-0000-4000-8001-000000000000', query: 'rev', types: ['application'] });
  });

  it('stays open after a space while a name matches, and closes when none does (issue 4079)', () => {
    const onClose = vi.fn();
    participantsState.result = { ...participantsState.result, participants: [{ label: 'Case Converter', participantType: 'application', isPublic: false, data: { id: '00000011-0000-4000-8001-000000000000', name: 'Case Converter' } }] };
    const { rerender } = render(wrap(<HashParticipantPopup query="#case " projectId={'00000007-0000-4000-8001-000000000000'} onSelect={vi.fn()} onClose={onClose} />));
    expect(participantsState.lastParams).toMatchObject({ query: 'case ' });
    expect(screen.getByText('Case Converter')).toBeInTheDocument();
    participantsState.result = { ...participantsState.result, participants: [], isFetching: true };
    rerender(wrap(<HashParticipantPopup query="#12 is" projectId={'00000007-0000-4000-8001-000000000000'} onSelect={vi.fn()} onClose={onClose} />));
    expect(onClose).not.toHaveBeenCalled();
    participantsState.result = { ...participantsState.result, isFetching: false };
    rerender(wrap(<HashParticipantPopup query="#12 is " projectId={'00000007-0000-4000-8001-000000000000'} onSelect={vi.fn()} onClose={onClose} />));
    expect(onClose).toHaveBeenCalledOnce();
  });

  it('hands a picked pipeline to the attach handler as a pipeline', async () => {
    participantsState.result = {
      ...participantsState.result,
      participants: [
        { label: 'Reviewer', participantType: 'application', isPublic: false, data: { id: '00000011-0000-4000-8001-000000000000', name: 'Reviewer', project_id: '00000007-0000-4000-8001-000000000000' } },
        { label: 'Release flow', participantType: 'pipeline', isPublic: false, data: { id: '00000012-0000-4000-8001-000000000000', name: 'Release flow', project_id: '00000007-0000-4000-8001-000000000000' } },
      ],
    };
    const onSelect = vi.fn();
    render(wrap(<HashParticipantPopup query="#re" projectId={'00000007-0000-4000-8001-000000000000'} onSelect={onSelect} onClose={vi.fn()} />));

    await userEvent.click(screen.getByText('Release flow'));

    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({
      id: '00000012-0000-4000-8001-000000000000', name: 'Release flow', participantType: 'pipeline', agent_type: 'pipeline', project_id: '00000007-0000-4000-8001-000000000000',
    }));
  });
});

describe('toHashSelection', () => {
  it('keeps an agent an agent and falls back to the chat project', () => {
    expect(toHashSelection({ label: 'A', participantType: 'application', isPublic: false, data: { id: '3' } }, '00000009-0000-4000-8001-000000000000'))
      .toStrictEqual({ id: '3', name: 'A', participantType: 'application', project_id: '00000009-0000-4000-8001-000000000000' });
  });
});

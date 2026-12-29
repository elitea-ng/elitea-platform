/** The choice of what a schedule or a webhook runs takes its spacing from the scale (ADR-0062 stage 4). */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getListConversationsMockHandler } from '@/shared/api/generated/chat/chat.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { ThreadGrantFieldContext } from './threadGrantSlot';
import { ThreadTargetSection } from './ThreadTargetSection';

const gapOf = (element: Element | null): string => getComputedStyle(element as Element).gap;

function GrantField(): React.JSX.Element {
  return <div data-testid="grant" />;
}

describe('ThreadTargetSection', () => {
  beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
  afterEach(() => resetGeneratedClient());

  it('has the scale between its parts, between the fields of a thread and under the name of the grant', () => {
    server.use(getListConversationsMockHandler({ total: 0, rows: [] }));
    renderWithTheme(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ThreadGrantFieldContext.Provider value={GrantField}>
          <ThreadTargetSection
            projectId="00000001-0000-4000-8001-000000000000"
            versionKind="pipeline"
            choice="thread"
            onChoiceChange={vi.fn()}
            draft={{ conversationUuid: '', prompt: '', grant: { kind: 'default' } }}
            onDraftChange={vi.fn()}
          />
        </ThreadGrantFieldContext.Provider>
      </QueryClientProvider>,
    );
    expect(gapOf(screen.getByTestId('thread-target-section'))).toBe(spacingStep(1.5));
    expect(gapOf(screen.getByTestId('thread-target-fields'))).toBe(spacingStep(2));
    expect(gapOf(screen.getByTestId('grant').parentElement)).toBe(spacingStep(0.5));
  });
});

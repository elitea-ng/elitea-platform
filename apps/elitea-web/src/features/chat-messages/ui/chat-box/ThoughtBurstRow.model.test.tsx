/**
 * Issue 3913: a thinking step names the model it ran on — the catalogue's
 * display name, or the raw model id when the catalogue has none.
 */
import { screen } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { renderWithQueryAndTheme } from '@/test/renderWithQueryAndTheme';
import { server } from '@/test/setup';

import { ModelDisplayNameProvider } from '../../model/modelDisplayName';
import { ThoughtBurstRow } from './ThoughtBurstRow';

const BASE = '/api/v2';
const PROJECT = '00000007-0000-4000-8001-000000000000';
const at = '2026-12-16T10:00:00Z';
const thought = (model: string | undefined) => ({
  id: 'r1', type: 'thinking_step', status: 'complete', thinking: 'Considering the question.', created_at: at, ended_at: '2026-12-16T10:00:03Z',
  ...(model === undefined ? {} : { toolMeta: { ls_model_name: model } }),
});

describe('ThoughtBurstRow names the model (issue 3913)', () => {
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: BASE });
    server.use(
      http.get(`${BASE}/configurations/models/${PROJECT}`, () =>
        HttpResponse.json({ items: [{ name: 'gpt-4o', display_name: 'GPT-4o (Azure)', project_id: PROJECT }], default_model_name: 'gpt-4o' }),
      ),
    );
  });
  afterEach(() => {
    resetGeneratedClient();
  });

  it('shows the catalogue display name of the step model', async () => {
    renderWithQueryAndTheme(
      <ModelDisplayNameProvider projectId={PROJECT}>
        <ThoughtBurstRow action={thought('gpt-4o')} />
      </ModelDisplayNameProvider>,
    );
    expect(await screen.findByText('· GPT-4o (Azure)')).toBeInTheDocument();
  });

  it('falls back to the raw model id the catalogue does not know', async () => {
    renderWithQueryAndTheme(
      <ModelDisplayNameProvider projectId={PROJECT}>
        <ThoughtBurstRow action={thought('claude-sonnet-local')} />
      </ModelDisplayNameProvider>,
    );
    expect(await screen.findByTestId('chat-thought-burst-model')).toHaveTextContent('· claude-sonnet-local');
  });

  it('shows the raw id without a catalogue, and nothing for a step with no model', () => {
    const { rerender } = renderWithTheme(<ThoughtBurstRow action={thought('gpt-4o')} />);
    expect(screen.getByTestId('chat-thought-burst-model')).toHaveTextContent('· gpt-4o');
    rerender(<ThoughtBurstRow action={thought(undefined)} />);
    expect(screen.queryByTestId('chat-thought-burst-model')).toBeNull();
  });
});

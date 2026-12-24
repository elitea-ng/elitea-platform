/**
 * The settings form's chat-model picker, as the page composes it (issue 3994
 * L8): "Engine default" first, then the project's catalogue; a choice is the
 * model's name, the default clears it, and a value the catalogue does not
 * list is still shown.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { settingsModelPicker } from './settingsModelPicker';

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/configurations/models/:projectId`, () =>
      HttpResponse.json({
        total: 2,
        default_model_name: 'gpt-4o-mini',
        items: [
          { name: 'gpt-4o-mini', project_id: '00000007-0000-4000-8001-000000000000', display_name: 'GPT-4o mini' },
          { name: 'claude-sonnet', project_id: '00000007-0000-4000-8001-000000000000', display_name: 'Sonnet' },
        ],
      }),
    ),
  );
});
afterEach(() => {
  resetGeneratedClient();
});

function show(value: string) {
  const onChange = vi.fn<(model: string) => void>();
  const Picker = settingsModelPicker('7');
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        {Picker({ value, onChange, disabled: false })}
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return onChange;
}

describe('settingsModelPicker', () => {
  it('lists the engine default and the catalogue, and reports a choice by name', async () => {
    const user = userEvent.setup();
    const onChange = show('');
    const trigger = screen.getByTestId('model-selector-name');
    expect(trigger).toHaveTextContent('Engine default');
    await user.click(trigger);
    await user.click(await screen.findByText('Sonnet'));
    expect(onChange).toHaveBeenCalledWith('claude-sonnet');
  });

  it('clears the setting from "Engine default", and shows a model the catalogue does not list', async () => {
    const user = userEvent.setup();
    const onChange = show('my/custom-model');
    const trigger = screen.getByTestId('model-selector-name');
    expect(trigger).toHaveTextContent('custom-model');
    await user.click(trigger);
    await user.click(await screen.findByText('Engine default'));
    expect(onChange).toHaveBeenCalledWith('');
  });
});

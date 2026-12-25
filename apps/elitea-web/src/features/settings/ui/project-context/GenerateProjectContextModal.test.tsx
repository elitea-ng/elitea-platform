/**
 * #3738: "Build with AI" sent only `user_description`, so the model wrote a fresh context and ignored the one the
 * project already had, although the server's EDIT mode (`current_project_background`) refines an existing one.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import CssBaseline from '@mui/material/CssBaseline';
import { ThemeProvider } from '@mui/material/styles';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { server } from '../../../../test/setup';

import { GenerateProjectContextModal } from './GenerateProjectContextModal';

const BASE = '/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

async function generateWith(existingContent: string, onApply: (content: string) => void = () => {}): Promise<Record<string, unknown>> {
  configureGeneratedClient({ baseUrl: BASE });
  let sent: Record<string, unknown> = {};
  server.use(
    http.post(`${BASE}/elitea_core/generate_project_context_draft/prompt_lib/00000001-0000-4000-8001-000000000000`, async ({ request }) => {
      sent = (await request.json()) as Record<string, unknown>;
      return HttpResponse.json({ project_background: 'refined' });
    }),
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <CssBaseline />
      <QueryClientProvider client={queryClient}>
        <GenerateProjectContextModal open onClose={() => {}} projectId={'00000001-0000-4000-8001-000000000000'} existingContent={existingContent} onApply={onApply} />
      </QueryClientProvider>
    </ThemeProvider>,
  );
  const user = userEvent.setup();
  await user.type(screen.getByRole('textbox'), 'add the deploy process');
  await user.click(screen.getByRole('button', { name: 'Generate' }));
  await waitFor(() => {
    expect(sent.user_description).toBe('add the deploy process');
  });
  return sent;
}

describe('GenerateProjectContextModal apply', () => {
  it('replaces the existing context with the refined draft and offers no Append', async () => {
    const onApply = vi.fn();
    await generateWith('We deploy with Argo.', onApply);
    await screen.findByText('Apply');
    expect(screen.queryByText('Append to existing content')).toBeNull();
    await userEvent.click(screen.getByRole('button', { name: 'Apply' }));
    expect(onApply).toHaveBeenCalledWith('refined');
  });
});

describe('GenerateProjectContextModal request', () => {
  it('sends the existing context so the draft refines it', async () => {
    const sent = await generateWith('  We deploy with Argo.  ');
    expect(sent.current_project_background).toBe('We deploy with Argo.');
  });

  it('sends no current_project_background for an empty context', async () => {
    const sent = await generateWith('   ');
    expect(sent).not.toHaveProperty('current_project_background');
  });

  it('cuts an over-long existing context to the 2500 character bound the server uses', async () => {
    const sent = await generateWith('x'.repeat(3000));
    expect((sent.current_project_background as string).length).toBe(2500);
  });
});

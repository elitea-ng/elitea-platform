import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { ImportChatDialog } from './ImportChatDialog';

const BASE = '/api/v2';
const PROJECT = '00000007-0000-4000-8001-000000000000';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const uploads: string[] = [];

function serve(status: number, body: Record<string, unknown>): void {
  uploads.length = 0;
  server.use(
    http.post(`${BASE}/elitea_core/conversation_import/prompt_lib/${PROJECT}`, async ({ request }) => {
      // The body is a multipart form with one `file` part (the server reads zip or json by content, not by name).
      const text = await request.text();
      uploads.push(/name="file"/.test(text) ? 'file part' : 'no file part');
      return HttpResponse.json(body, { status });
    }),
  );
}

function renderDialog(onImported = vi.fn(), onClose = vi.fn()) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <ImportChatDialog open onClose={onClose} projectId={PROJECT} onImported={onImported} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return { onImported, onClose };
}

async function choose(name: string, size = 10): Promise<void> {
  const file = new File(['x'.repeat(size)], name, { type: 'application/json' });
  await userEvent.setup({ applyAccept: false }).upload(screen.getByTestId('import-chat-input'), file);
}

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('ImportChatDialog (#4834)', () => {
  it('keeps Import disabled until a file is chosen, then sends it and hands back the new chat', async () => {
    serve(201, { id: '00000999-0000-4000-8001-000000000000', name: 'Imported: Plan', source: 'elitea' });
    const { onImported, onClose } = renderDialog();
    expect(screen.getByRole('button', { name: 'Import' })).toBeDisabled();
    await choose('plan.json');
    await userEvent.click(screen.getByRole('button', { name: 'Import' }));
    await waitFor(() => expect(onImported).toHaveBeenCalledWith({ id: '00000999-0000-4000-8001-000000000000', name: 'Imported: Plan' }));
    expect(uploads).toEqual(['file part']);
    expect(onClose).toHaveBeenCalled();
  });

  it('refuses a file that is not a .json or .zip before anything is sent', async () => {
    serve(201, {});
    renderDialog();
    await choose('notes.txt');
    expect(screen.getByTestId('import-chat-error')).toHaveTextContent('not a chat export');
    expect(screen.getByRole('button', { name: 'Import' })).toBeDisabled();
    expect(uploads).toEqual([]);
  });

  it('tells why the server refused the file and stays open', async () => {
    serve(400, { error: 'import_bad_role', code: 'import_bad_role' });
    const { onImported, onClose } = renderDialog();
    await choose('plan.json');
    await userEvent.click(screen.getByRole('button', { name: 'Import' }));
    expect(await screen.findByTestId('import-chat-error')).toHaveTextContent('cannot be imported');
    expect(onImported).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });

  it('tells the person to try again when the server is busy with other imports', async () => {
    serve(429, { error: 'import_busy', message: 'busy', retryable: true });
    renderDialog();
    await choose('plan.json');
    await userEvent.click(screen.getByRole('button', { name: 'Import' }));
    expect(await screen.findByTestId('import-chat-error')).toHaveTextContent('Try again in a few seconds');
  });
});

/**
 * The settings form (issue 3994 L8): six fields over the same document the
 * "Advanced JSON" editor holds. A field edit rewrites the JSON, a JSON edit
 * moves the fields, a JSON that does not parse disables them, and Save sends
 * what the two views agree on.
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { EditorView } from '@codemirror/view';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import * as runtimeConfig from '@/shared/config';
import { installCodeMirrorTestPolyfills } from '@/shared/ui/lib/field/codeMirrorTestPolyfills';
import { server } from '@/test/setup';

import type { SettingsModelPicker } from './WikiSettingsForm';
import { WikiSettingsPanel } from './WikiSettingsPanel';

installCodeMirrorTestPolyfills();

const BASE = 'http://elitea.test/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const TOOLKIT = { id: '00000042-0000-4000-8001-000000000000', name: 'Wikis', type: 'wikis' };

function show(settings: Record<string, unknown>, modelPicker?: SettingsModelPicker) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <WikiSettingsPanel projectId={'00000007-0000-4000-8001-000000000000'} toolkitId={'00000042-0000-4000-8001-000000000000'} toolkit={TOOLKIT} settings={settings} modelPicker={modelPicker} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

function editor(): EditorView {
  const content = document.querySelector('.cm-content');
  if (!(content instanceof HTMLElement)) throw new Error('no editor');
  const view = EditorView.findFromDOM(content);
  if (view === null) throw new Error('no EditorView');
  return view;
}

function documentNow(): Record<string, unknown> {
  return JSON.parse(editor().state.doc.toString()) as Record<string, unknown>;
}

async function replaceJson(text: string): Promise<void> {
  const view = editor();
  await act(async () => {
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: text } });
    await new Promise((resolve) => setTimeout(resolve, 80));
  });
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  vi.spyOn(runtimeConfig, 'getConfig').mockReturnValue({
    status: 'ok',
    config: { vite_server_url: BASE, vite_base_uri: '/', vite_public_project_id: 'public', allow_project_own_llms: false },
  });
  server.use(http.get(`${BASE}/artifacts/buckets/:projectId`, () => HttpResponse.json({ buckets: [] })));
});
afterEach(() => {
  resetGeneratedClient();
  vi.restoreAllMocks();
});

describe('WikiSettingsPanel form', () => {
  it('shows the six fields from the document, under whichever alias holds them', () => {
    show({ github_repository: 'acme/svc', active_branch: 'dev', llm_model: 'gpt-5-mini', embedding_model: 'emb', planner_type: 'deepagents', exclude_tests: false });
    expect(screen.getByTestId('wiki-settings-repository')).toHaveValue('acme/svc');
    expect(screen.getByTestId('wiki-settings-branch')).toHaveValue('dev');
    expect(screen.getByTestId('wiki-settings-llm-model')).toHaveValue('gpt-5-mini');
    expect(screen.getByTestId('wiki-settings-embedding-model')).toHaveValue('emb');
    expect(screen.getByRole('button', { name: 'Agentic' })).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByTestId('wiki-settings-skip-tests').querySelector('input')).not.toBeChecked();
  });

  it('writes a field edit into the JSON, under the alias in effect', async () => {
    const user = userEvent.setup();
    show({ github_repository: 'acme/svc', other: 1 });
    const branch = screen.getByTestId('wiki-settings-branch');
    await user.type(branch, 'main');
    await user.click(screen.getByRole('button', { name: 'Clustering' }));
    await user.click(screen.getByTestId('wiki-settings-skip-tests').querySelector('input') as HTMLElement);
    const repository = screen.getByTestId('wiki-settings-repository');
    // Emptied first, then typed: the field goes back under the alias it had.
    await user.clear(repository);
    expect(documentNow()).not.toHaveProperty('github_repository');
    await user.type(repository, 'acme/other');
    expect(documentNow()).toEqual({ github_repository: 'acme/other', other: 1, branch: 'main', planner_type: 'cluster', exclude_tests: false });
  });

  it('moves the fields when the JSON changes, and disables them while it does not parse', async () => {
    show({ repository: 'acme/svc' });
    await replaceJson('{"repository": "acme/json", "branch": "release"}');
    await waitFor(() => {
      expect(screen.getByTestId('wiki-settings-repository')).toHaveValue('acme/json');
    });
    expect(screen.getByTestId('wiki-settings-branch')).toHaveValue('release');

    await replaceJson('{"repository": ');
    expect(await screen.findByTestId('wiki-settings-form-disabled')).toBeInTheDocument();
    expect(screen.getByTestId('wiki-settings-repository')).toBeDisabled();
  });

  it('leaves an object embedding model to the JSON', () => {
    show({ repository: 'acme/svc', embedding_model: { model_name: 'emb', dimensions: 3 } });
    expect(screen.getByTestId('wiki-settings-embedding-model')).toBeDisabled();
    expect(screen.getByText('Set as an object: edit it under Advanced JSON.')).toBeInTheDocument();
  });

  it('renders the page model picker for the chat model and writes its choice', async () => {
    const picker = vi.fn<SettingsModelPicker>(({ value, onChange }) => (
      <button type="button" data-testid="picker" onClick={() => { onChange('picked-model'); }}>
        {value === '' ? 'none' : value}
      </button>
    ));
    show({ repository: 'acme/svc', llm_model: 'old' }, picker);
    expect(screen.getByTestId('picker')).toHaveTextContent('old');
    fireEvent.click(screen.getByTestId('picker'));
    await waitFor(() => {
      expect(documentNow()).toMatchObject({ llm_model: 'picked-model' });
    });
    expect(screen.getByTestId('picker')).toHaveTextContent('picked-model');
  });

  it('saves the document the form wrote', async () => {
    const user = userEvent.setup();
    let body: Record<string, unknown> | null = null;
    server.use(
      http.put(`${BASE}/elitea_core/tool/prompt_lib/:projectId/:toolkitId`, async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json(body);
      }),
    );
    show({ repository: 'acme/svc' });
    await user.type(screen.getByTestId('wiki-settings-branch'), 'main');
    await user.click(screen.getByTestId('wiki-settings-save'));
    expect(await screen.findByTestId('wiki-settings-saved')).toBeInTheDocument();
    expect(body).toMatchObject({ id: '00000042-0000-4000-8001-000000000000', settings: { repository: 'acme/svc', branch: 'main' } });
  });

  it('applies a field change to the JSON the editor holds NOW, not the debounced copy', () => {
    show({ repository: 'acme/svc' });
    const view = editor();
    // A JSON edit and a field change in the same tick, inside the editor's 30 ms debounce.
    act(() => {
      view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: '{"repository": "acme/svc", "extra": 1}' } });
      fireEvent.click(screen.getByTestId('wiki-settings-skip-tests').querySelector('input') as HTMLElement);
    });
    expect(documentNow()).toEqual({ repository: 'acme/svc', extra: 1, exclude_tests: false });
  });
});

import type { ReactNode } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import type { AgentLlmSettings } from '@/shared/api/agentLlmSettings';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetBackendCapabilitiesForTests, setBackendCapabilityForTests } from '@/shared/config/backendCapabilities';
import { server } from '@/test/setup';

import { EditInstructionsWithAiButton } from './EditInstructionsWithAiButton';

/**
 * §6.2 (R-M1): no `vi.mock()` of application modules — the capability switch
 * has an explicit test setter for exactly this reason, and the two
 * `/configurations/*` reads are served by msw.
 */
const BASE = '/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const llmSettings = { model_name: 'qwen3.5', model_project_id: '00000001-0000-4000-8001-000000000000' } as AgentLlmSettings;

const current = (instructions: string) => ({
  name: 'Helper',
  description: 'Helps',
  instructions,
  welcome_message: '',
  conversation_starters: [] as string[],
});

function renderButton(node: ReactNode): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider
        theme={theme}
        defaultMode={DEFAULT_COLOR_SCHEME}
      >
        {node}
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

/** The model catalogue answers 404: the project default cannot be read. */
const NO_CATALOGUE = Symbol('no catalogue');
type DefaultModel = string | null | typeof NO_CATALOGUE;

/**
 * A deployment that serves the Service Prompt catalogue (ELITEA_CONFIGURATIONS_ENABLED on).
 * `defaultConfigured: false` serves the catalogue's first-item fallback: a
 * `default_model_name` that no admin chose.
 */
function serveConfigurations(
  options: { authored?: string; fallback?: string; defaultModel?: DefaultModel; defaultConfigured?: boolean } = {},
): void {
  const defaultModel = options.defaultModel ?? null;
  const configured = options.defaultConfigured ?? defaultModel !== null;
  server.use(
    http.get(`${BASE}/configurations/models/00000007-0000-4000-8001-000000000000`, () =>
      defaultModel === NO_CATALOGUE
        ? new HttpResponse(null, { status: 404 })
        : HttpResponse.json({ items: [], total: 0, default_model_name: defaultModel, default_model_configured: configured }),
    ),
    http.get(`${BASE}/configurations/available/`, () =>
      HttpResponse.json(
        options.fallback === undefined
          ? []
          : [
              {
                type: 'service_prompts',
                config_schema: {
                  properties: { data: { properties: { prompt: { default_by_key: { edit_application_draft: options.fallback } } } } },
                },
              },
            ],
      ),
    ),
    http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, () =>
      HttpResponse.json({
        items: options.authored === undefined ? [] : [{ type: 'service_prompts', data: { key: 'edit_application_draft', prompt: options.authored } }],
        total: 0,
      }),
    ),
  );
}

/** A default install: `/configurations/*` is not served at all. */
function refuseConfigurations(): void {
  server.use(
    http.get(`${BASE}/configurations/available/`, () => new HttpResponse(null, { status: 404 })),
    http.get(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, () => new HttpResponse(null, { status: 404 })),
    http.get(`${BASE}/configurations/models/00000007-0000-4000-8001-000000000000`, () => new HttpResponse(null, { status: 404 })),
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  setBackendCapabilityForTests('llmPredictBlocking', true);
});

afterEach(() => {
  resetGeneratedClient();
  resetBackendCapabilitiesForTests();
});

describe('EditInstructionsWithAiButton — the gate', () => {
  it('renders nothing when the build does not serve the AI routes at all', async () => {
    setBackendCapabilityForTests('llmPredictBlocking', false);
    let called = false;
    server.use(
      http.get(`${BASE}/configurations/available/`, () => {
        called = true;
        return HttpResponse.json([]);
      }),
    );
    renderButton(
      <EditInstructionsWithAiButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        current={current("be helpful")}
        llmSettings={llmSettings}
        onApply={vi.fn()}
      />,
    );
    await waitFor(() => expect(screen.queryByTestId('ai-edit-instructions-button')).not.toBeInTheDocument());
    // Not merely hidden: a build without the capability must not issue the
    // configuration requests either.
    expect(called).toBe(false);
  });

  it('renders nothing when no Service Prompt resolves — the default install, where /configurations/* is absent', async () => {
    refuseConfigurations();
    renderButton(
      <EditInstructionsWithAiButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        current={current("be helpful")}
        llmSettings={llmSettings}
        onApply={vi.fn()}
      />,
    );
    await waitFor(() => expect(screen.queryByTestId('ai-edit-instructions-button')).not.toBeInTheDocument());
  });

  it('renders nothing when neither the project nor the version names a model', async () => {
    serveConfigurations({ fallback: 'You rewrite agent instructions.' });
    renderButton(
      <EditInstructionsWithAiButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        current={current("be helpful")}
        llmSettings={null}
        onApply={vi.fn()}
      />,
    );
    await waitFor(() => expect(screen.queryByTestId('ai-edit-instructions-button')).not.toBeInTheDocument());
  });

  it('appears once a model and a prompt-type default are both available', async () => {
    serveConfigurations({ fallback: 'You rewrite agent instructions.' });
    renderButton(
      <EditInstructionsWithAiButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        current={current("be helpful")}
        llmSettings={llmSettings}
        onApply={vi.fn()}
      />,
    );
    expect(await screen.findByTestId('ai-edit-instructions-button')).toBeInTheDocument();
  });
});

describe('EditInstructionsWithAiButton — generate and apply', () => {
  it('sends the resolved prompt and the current instructions, then applies the reviewed draft', async () => {
    const user = userEvent.setup();
    const onApply = vi.fn();
    serveConfigurations({ authored: 'AUTHORED PROMPT', fallback: 'FALLBACK PROMPT' });
    let body: Record<string, unknown> = {};
    server.use(
      http.post(`${BASE}/elitea_core/predict_llm/prompt_lib/00000007-0000-4000-8001-000000000000`, async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json({ content: 'Be friendly and concise.' });
      }),
    );

    renderButton(
      <EditInstructionsWithAiButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        current={current("Be helpful.")}
        llmSettings={llmSettings}
        onApply={onApply}
      />,
    );
    await user.click(await screen.findByTestId('ai-edit-instructions-button'));
    await user.type(screen.getByLabelText('What should change?'), 'friendlier');
    await user.click(screen.getByRole('button', { name: 'Generate draft' }));

    await waitFor(() => expect(screen.getByTestId('text-diff-modified')).toBeInTheDocument());
    // The AUTHORED configuration wins over the type descriptor's default.
    expect(String(body['user_input'])).toContain('AUTHORED PROMPT');
    expect(String(body['user_input'])).toContain('Be helpful.');
    expect(String(body['user_input'])).toContain('friendlier');
    expect(body['llm_settings']).toMatchObject({ model_name: 'qwen3.5' });

    await user.click(screen.getByRole('button', { name: 'Apply' }));
    expect(onApply).toHaveBeenCalledWith({ instructions: 'Be friendly and concise.' });
  });

  // Issues 2045 and 2046: the prompt asks for a JSON agent configuration; it was
  // shown raw and applied whole into Instructions.
  it('parses a JSON draft into a pre-filled form and applies each field to its own key', async () => {
    const user = userEvent.setup();
    const onApply = vi.fn();
    serveConfigurations({ fallback: 'FALLBACK PROMPT' });
    const draft = {
      name: 'Text Helper',
      description: 'Writes text.',
      instructions: 'Write clearly.',
      welcome_message: 'Hi!',
      conversation_starters: ['Draft an email', 'Rewrite this'],
      suggested_toolkits: [],
    };
    server.use(
      http.post(`${BASE}/elitea_core/predict_llm/prompt_lib/00000007-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({ content: '```json\n' + JSON.stringify(draft) + '\n```' }),
      ),
    );
    renderButton(
      <EditInstructionsWithAiButton projectId={'00000007-0000-4000-8001-000000000000'} current={current('Be helpful.')} llmSettings={llmSettings} onApply={onApply} />,
    );
    await user.click(await screen.findByTestId('ai-edit-instructions-button'));
    await user.type(screen.getByLabelText('What should change?'), 'friendlier');
    await user.click(screen.getByRole('button', { name: 'Generate draft' }));

    expect(await screen.findByLabelText(/^Name/)).toHaveValue('Text Helper');
    expect(screen.getByLabelText('Instructions')).toHaveValue('Write clearly.');
    expect(screen.getByLabelText('Welcome message')).toHaveValue('Hi!');
    expect(screen.getByLabelText('Conversation starters (one per line)')).toHaveValue('Draft an email\nRewrite this');

    await user.click(screen.getByRole('button', { name: 'Apply' }));
    expect(onApply).toHaveBeenCalledWith({
      name: 'Text Helper',
      description: 'Writes text.',
      instructions: 'Write clearly.',
      welcome_message: 'Hi!',
      conversation_starters: ['Draft an email', 'Rewrite this'],
    });
  });

  /** An `instructions` value holding its own code fences made the first-fence extraction truncate. */
  async function generateRaw(content: string, onApply = vi.fn()) {
    const user = userEvent.setup();
    serveConfigurations({ fallback: 'FALLBACK PROMPT' });
    server.use(http.post(`${BASE}/elitea_core/predict_llm/prompt_lib/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json({ content })));
    renderButton(
      <EditInstructionsWithAiButton projectId={'00000007-0000-4000-8001-000000000000'} current={current('Be helpful.')} llmSettings={llmSettings} onApply={onApply} />,
    );
    await user.click(await screen.findByTestId('ai-edit-instructions-button'));
    await user.type(screen.getByLabelText('What should change?'), 'x');
    await user.click(screen.getByRole('button', { name: 'Generate draft' }));
    await waitFor(() => expect(screen.getByTestId('text-diff-modified')).toBeInTheDocument());
    return { user, onApply };
  }

  it('parses a fenced JSON draft whose instructions contain code fences', async () => {
    const inner = 'Use:\n```python\nprint(1)\n```\nDone.';
    const { user, onApply } = await generateRaw('```json\n' + JSON.stringify({ name: 'N', instructions: inner }) + '\n```');
    expect(screen.getByLabelText('Instructions')).toHaveValue(inner);
    await user.click(screen.getByRole('button', { name: 'Apply' }));
    expect(onApply).toHaveBeenCalledWith({ name: 'N', instructions: inner });
  });

  it('treats a malformed JSON draft (instructions not a string) as plain text', async () => {
    const raw = JSON.stringify({ name: 'N', instructions: { a: 1 } });
    await generateRaw(raw);
    expect(screen.getByLabelText('Instructions')).toHaveValue(raw);
  });

  it('never applies a blank name and drops blank starters', async () => {
    const { user, onApply } = await generateRaw(
      JSON.stringify({ name: '  ', instructions: 'New.', conversation_starters: ['a', '', ' '] }),
    );
    await user.click(screen.getByRole('button', { name: 'Apply' }));
    expect(onApply).toHaveBeenCalledWith({ instructions: 'New.', conversation_starters: ['a'] });
  });

  it('keeps an escaped {{skills}} literal while filling the real placeholders', async () => {
    const user = userEvent.setup();
    serveConfigurations({ authored: 'A {{skills}} B {skills} C {current_config}' });
    let body: Record<string, unknown> = {};
    server.use(
      http.post(`${BASE}/elitea_core/predict_llm/prompt_lib/00000007-0000-4000-8001-000000000000`, async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json({ content: 'ok' });
      }),
    );
    renderButton(
      <EditInstructionsWithAiButton projectId={'00000007-0000-4000-8001-000000000000'} current={current('x')} llmSettings={llmSettings} onApply={vi.fn()} />,
    );
    await user.click(await screen.findByTestId('ai-edit-instructions-button'));
    await user.type(screen.getByLabelText('What should change?'), 'y');
    await user.click(screen.getByRole('button', { name: 'Generate draft' }));
    await waitFor(() => expect(screen.getByTestId('text-diff-modified')).toBeInTheDocument());
    expect(String(body['user_input'])).toContain('A {skills} B (not provided) C {');
  });

  it('fills the Service Prompt placeholders with the current configuration', async () => {
    const user = userEvent.setup();
    serveConfigurations({ authored: 'Config: {current_config} Schema: {{"name": "x"}}' });
    let body: Record<string, unknown> = {};
    server.use(
      http.post(`${BASE}/elitea_core/predict_llm/prompt_lib/00000007-0000-4000-8001-000000000000`, async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json({ content: 'ok' });
      }),
    );
    renderButton(
      <EditInstructionsWithAiButton projectId={'00000007-0000-4000-8001-000000000000'} current={current('Be {{x}} helpful.')} llmSettings={llmSettings} onApply={vi.fn()} />,
    );
    await user.click(await screen.findByTestId('ai-edit-instructions-button'));
    await user.type(screen.getByLabelText('What should change?'), 'shorter');
    await user.click(screen.getByRole('button', { name: 'Generate draft' }));
    await waitFor(() => expect(screen.getByTestId('text-diff-modified')).toBeInTheDocument());
    const input = String(body['user_input']);
    expect(input).not.toContain('{current_config}');
    expect(input).toContain('Schema: {"name": "x"}');
    expect(input).toContain('Be {{x}} helpful.');
  });

  it('reports a generation failure inline and stays on the prompt step', async () => {
    const user = userEvent.setup();
    serveConfigurations({ fallback: 'FALLBACK PROMPT' });
    server.use(
      http.post(`${BASE}/elitea_core/predict_llm/prompt_lib/00000007-0000-4000-8001-000000000000`, () => new HttpResponse(null, { status: 500 })),
    );

    renderButton(
      <EditInstructionsWithAiButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        current={current("Be helpful.")}
        llmSettings={llmSettings}
        onApply={vi.fn()}
      />,
    );
    await user.click(await screen.findByTestId('ai-edit-instructions-button'));
    await user.type(screen.getByLabelText('What should change?'), 'friendlier');
    await user.click(screen.getByRole('button', { name: 'Generate draft' }));

    expect(await screen.findByRole('alert')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Generate draft' })).toBeInTheDocument();
  });

  /** An empty completion is not a draft — applying it would silently blank the field. */
  it('refuses an empty completion rather than proposing it', async () => {
    const user = userEvent.setup();
    serveConfigurations({ fallback: 'FALLBACK PROMPT' });
    server.use(
      http.post(`${BASE}/elitea_core/predict_llm/prompt_lib/00000007-0000-4000-8001-000000000000`, () => HttpResponse.json({ content: '   ' })),
    );

    renderButton(
      <EditInstructionsWithAiButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        current={current("Be helpful.")}
        llmSettings={llmSettings}
        onApply={vi.fn()}
      />,
    );
    await user.click(await screen.findByTestId('ai-edit-instructions-button'));
    await user.type(screen.getByLabelText('What should change?'), 'friendlier');
    await user.click(screen.getByRole('button', { name: 'Generate draft' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('returned nothing to apply');
    expect(screen.queryByTestId('text-diff-modified')).not.toBeInTheDocument();
  });
});

/*
 * Legacy issue 6872: "Edit with AI" ran on the model that was the project
 * default when the agent was CREATED. It must run on the project's CURRENT
 * default, and fall back to the version's model only when there is none.
 */
describe('EditInstructionsWithAiButton — the model', () => {
  async function generateWith(
    defaultModel: DefaultModel,
    settings: AgentLlmSettings | null,
    defaultConfigured?: boolean,
  ): Promise<Record<string, unknown>> {
    const user = userEvent.setup();
    serveConfigurations({ fallback: 'FALLBACK PROMPT', defaultModel, ...(defaultConfigured === undefined ? {} : { defaultConfigured }) });
    let body: Record<string, unknown> = {};
    server.use(
      http.post(`${BASE}/elitea_core/predict_llm/prompt_lib/00000007-0000-4000-8001-000000000000`, async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json({ content: 'Draft.' });
      }),
    );
    renderButton(
      <EditInstructionsWithAiButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        current={current("Be helpful.")}
        llmSettings={settings}
        onApply={vi.fn()}
      />,
    );
    await user.click(await screen.findByTestId('ai-edit-instructions-button'));
    await user.type(screen.getByLabelText('What should change?'), 'shorter');
    await user.click(screen.getByRole('button', { name: 'Generate draft' }));
    await waitFor(() => expect(screen.getByTestId('text-diff-modified')).toBeInTheDocument());
    return body;
  }

  it('uses the project default model, not the model the version was created with', async () => {
    const body = await generateWith('sonnet-4.5', llmSettings);
    expect(body['llm_settings']).toMatchObject({ model_name: 'sonnet-4.5' });
  });

  it('falls back to the version model when the project has no default', async () => {
    const body = await generateWith(null, llmSettings);
    expect(body['llm_settings']).toMatchObject({ model_name: 'qwen3.5' });
  });

  it('prefers the version model over the catalogue first-item fallback', async () => {
    // No default is configured, so the catalogue names its first item. No
    // one chose that model; the agent's author chose the version's.
    const body = await generateWith('first-in-catalogue', llmSettings, false);
    expect(body['llm_settings']).toMatchObject({ model_name: 'qwen3.5' });
  });

  it('uses the catalogue first-item fallback when the version has no model', async () => {
    const body = await generateWith('first-in-catalogue', null, false);
    expect(body['llm_settings']).toMatchObject({ model_name: 'first-in-catalogue' });
  });

  it('falls back to the version model when the catalogue cannot be read', async () => {
    const body = await generateWith(NO_CATALOGUE, llmSettings);
    expect(body['llm_settings']).toMatchObject({ model_name: 'qwen3.5' });
  });

  it('edits a version with no model settings on the project default', async () => {
    const body = await generateWith('sonnet-4.5', null);
    expect(body['llm_settings']).toMatchObject({ model_name: 'sonnet-4.5' });
  });
});

/**
 * The project settings and the personal tokens take their spacing from the
 * scale and their colours from the theme roles (ADR-0062 stage 4): AI
 * configuration, Project context, General, the token pages.
 */
import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, delay, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { RouterContext } from '@/app/router-context';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { PROJECT, expectBox, renderSettings, role } from '../__tests__/settingsRules';
import CodePreviewHeader from './ai-configuration/CodePreviewHeader';
import OpenAITemplate from './ai-configuration/OpenAITemplate';
import ProjectAIConfiguration from './ai-configuration/ProjectAIConfiguration';
import { RequestModelConnection } from './ai-configuration/RequestModelConnection';
import { GeneratedTokenDialog } from './personal-tokens/GeneratedTokenDialog';
import { SettingsPreview } from './personal-tokens/SettingsPreview';
import { TokenAdminScopesField } from './personal-tokens/TokenAdminScopesField';
import { TokensTable } from './personal-tokens/TokensTable';
import { EditorSection } from './project-context/EditorSection';
import { EnableToggleCard } from './project-context/EnableToggleCard';
import { GenerateProjectContextModal } from './project-context/GenerateProjectContextModal';
import { ProjectContextEmptyState } from './project-context/ProjectContextEmptyState';
import { ProjectParamsHeader } from './project-context/ProjectParamsHeader';

const DRAFT = '*/elitea_core/generate_project_context_draft/prompt_lib/:p';
const line = (width: string): string => `${width} solid ${role('border')}`;

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/configurations/models/:p', () => HttpResponse.json({ total: 0, items: [], default_model_name: '', default_model_project_id: '' })),
    http.get('*/auth/permissions/prompt_lib/:p', () => HttpResponse.json([])),
  );
});
afterEach(() => resetGeneratedClient());

describe('AI configuration', () => {
  it('has the scale and the border role in the connection of the project', () => {
    renderSettings(<ProjectAIConfiguration userApiUrl="https://elitea.example" projectId={PROJECT} />);
    const field = expectBox(screen.getByTestId('connection-project-id'), { gap: 1 });
    const grid = expectBox(field.parentElement, { gap: 2 });
    expectBox(grid.parentElement, { paddingY: 2, paddingX: 3, gap: 0.5, borderBottom: line('1px') });
  });

  it('has the scale in the code example while no model is chosen', () => {
    renderSettings(<OpenAITemplate projectId={PROJECT} />);
    const example = screen.getByTestId('connection-code');
    expectBox(example.parentElement?.previousElementSibling, { gap: 1 });
    expectBox(screen.getByText('Select a LLM Model to see Code examples'), { marginBottom: 2 });
    expectBox(screen.getByText('Choose from the LLM Model dropdown list.'), { marginTop: 2 });
  });

  it('has the scale and the border role in the header of the code example', () => {
    renderSettings(<CodePreviewHeader selectedLanguage="python" onLanguageChange={vi.fn()} models={[]} selectedModel={null} onClose={vi.fn()} showCloseButton />);
    const controls = expectBox(screen.getByRole('button', { name: 'Close' }), { rowGap: 1, columnGap: 4 });
    expectBox(controls.parentElement, { rowGap: 1, columnGap: 3, paddingY: 1, paddingX: 1.5, borderBottom: line('1px') });
  });

  it('has the scale and the text role in the request of a model connection', async () => {
    renderSettings(<RequestModelConnection projectId={PROJECT} />);
    await userEvent.click(screen.getByRole('button', { name: 'Request a model connection' }));
    expectBox(screen.getByText(/Ask an operator to connect/), { color: role('text') });
    expectBox(screen.getByText('What should be connected?'), { gap: 1 });
    expectBox(screen.getByRole('button', { name: 'Send request' }).parentElement, { gap: 1 });
  });
});

describe('General', () => {
  it('has the scale and the roles in the head of the project', async () => {
    server.use(http.get('*/project_info/prompt_lib/:p/project-info', () => HttpResponse.json({ name: 'Demo', icon_meta: null, teammates_count: 3 })));
    renderSettings(<ProjectParamsHeader projectId={PROJECT} projectName="Demo" canEdit onIconChange={vi.fn()} />);
    const label = screen.getByText('Teammates:');
    const edit = screen.getByRole('button', { name: 'Edit the project icon' });
    expectBox(screen.getByText('D'), { color: role('text') });
    expectBox(edit, { border: `.125rem solid ${role('bg')}` });
    expectBox(edit.parentElement, { gap: 2 });
    expectBox(screen.getByText('Demo'), { gap: 0.5 });
    expectBox(label, { color: role('textMuted'), marginRight: 1 });
    expectBox(expectBox(label, { gap: '0.375rem' }).parentElement, { gap: 2 });
    expectBox(await screen.findByText('3'), { color: role('text') });
  });
});

describe('Project context', () => {
  const editor = (content: string): React.JSX.Element => (
    <EditorSection
      projectId={PROJECT}
      content={content}
      mode="preview"
      isEditorFocused
      showEditorControls
      canEdit
      onContentChange={vi.fn()}
      onModeChange={vi.fn()}
      onFocus={vi.fn()}
      onBlur={vi.fn()}
      generate={{ onApply: vi.fn() }}
      onImportClick={vi.fn()}
    />
  );

  it('has the scale and the text role while there is no context', () => {
    renderSettings(<ProjectContextEmptyState canEdit onCreate={vi.fn()} onBuildWithAi={vi.fn()} />);
    expectBox(screen.getByTestId('project-context-empty-state'), { gap: 3, paddingTop: 3, paddingX: 0, paddingBottom: 0 });
    expectBox(screen.getByText('Still no Project Context'), { color: role('text') });
    expectBox(screen.getByTestId('project-context-create-button').parentElement, { gap: 1.5, marginTop: 1 });
  });

  it('has the scale in the card that turns it on', () => {
    renderSettings(<EnableToggleCard enabled onToggle={vi.fn()} title="Project Context" description="What it is." />);
    const text = expectBox(screen.getByText('What it is.'), { gap: 0.5 });
    expectBox(text.parentElement, { paddingY: 2, paddingX: 3, gap: 2 });
  });

  it('has the muted role in the counter, and the danger role at the limit', () => {
    const { unmount } = renderSettings(editor('Goals.'));
    expectBox(screen.getByTestId('project-context-char-counter'), { color: role('textMuted') });
    unmount();
    renderSettings(editor('a'.repeat(2500)));
    expectBox(screen.getByTestId('project-context-char-counter'), { color: role('danger') });
  });

  const generate = async (): Promise<void> => {
    renderSettings(<GenerateProjectContextModal open onClose={vi.fn()} projectId={PROJECT} existingContent="" onApply={vi.fn()} />);
    await userEvent.type(screen.getByRole('textbox'), 'Audit');
    await userEvent.click(screen.getByRole('button', { name: 'Generate' }));
  };

  it('has the scale while the draft is generated', async () => {
    server.use(http.post(DRAFT, async () => { await delay('infinite'); }));
    await generate();
    expectBox(await screen.findByText('Generating project context...'), { gap: 1.5, paddingY: 4, paddingX: 0 });
  });

  it('has the scale above the error of a draft', async () => {
    server.use(http.post(DRAFT, () => HttpResponse.json({ error: 'No model.' }, { status: 500 })));
    await generate();
    expectBox(await screen.findByRole('alert'), { marginTop: 1 });
  });

  it('has the scale in the review of a draft', async () => {
    server.use(http.post(DRAFT, () => HttpResponse.json({ project_background: 'Refined.' })));
    await generate();
    const field = expectBox(await screen.findByText('Project Background'), { gap: 1 });
    expectBox(field.parentElement, { gap: 2 });
  });
});

describe('Personal tokens', () => {
  it('has the scale and the roles in the dialog of a new token', () => {
    renderSettings(<GeneratedTokenDialog open token="tok-abc" name="CI token" onClose={vi.fn()} />);
    const name = screen.getByText(/CI token/);
    const title = screen.getByText('New token generated!');
    const warning = screen.getByText(/only be shown once/);
    expectBox(screen.getByRole('dialog'), { paddingY: 2, paddingX: 3, gap: 2 });
    expectBox(title, { color: role('text') });
    expectBox(title, { paddingTop: 2, paddingX: 3, paddingBottom: 0 });
    expectBox(warning, { gap: 1, paddingY: 1, paddingX: 1.5 });
    expectBox(name, { marginBottom: 0.5 });
    expectBox(name, { marginTop: 2, paddingY: 1, paddingX: 1.5, borderBottom: line('0.0625rem') });
    expectBox(screen.getByRole('button', { name: 'Copy' }).parentElement, { paddingTop: 0, paddingX: 3, paddingBottom: 2 });
  });

  it('has the scale and the border role in the header of the IDE settings', () => {
    renderSettings(<SettingsPreview open token="tok-abc" model={{ id: PROJECT, name: 'gpt-4o' }} projectId={PROJECT} onClose={vi.fn()} />);
    const left = expectBox(screen.getByRole('button', { name: 'Close preview' }).parentElement, { gap: 1 });
    expectBox(left.nextElementSibling, { gap: 1 });
    expectBox(left.parentElement, { gap: 1, paddingY: 1, paddingX: 1.5, borderBottom: line('0.0625rem') });
  });

  it('has the scale round the help of the administration access', async () => {
    server.use(http.get('*/auth/token/admin_scopes', () => HttpResponse.json({ settable: true, scopes: [{ name: 'access.roles.view', area: 'people_access', class: 'read' }] })));
    renderSettings(<TokenAdminScopesField value={[]} onChange={vi.fn()} />);
    expectBox(await screen.findByText(/Choose the administration permissions/), { marginTop: 0.5, marginBottom: 1 });
  });

  it('has the scale between the lines of a list that loads', async () => {
    server.use(http.get('*/auth/token/', async () => { await delay('infinite'); }));
    const auth = { getUser: () => ({ id: 'u1', personal_project_id: PROJECT, permissions: [], publicPermissions: [] }), getSelectedProjectId: () => '' };
    const router = createRouter({ routeTree: createRootRoute({ component: () => <TokensTable /> }), history: createMemoryHistory({ initialEntries: ['/'] }), context: { auth } satisfies RouterContext });
    const { container } = renderSettings(<RouterProvider router={router} />);
    await waitFor(() => expect(container.querySelectorAll('div').length).toBeGreaterThan(2));
    expectBox([...container.querySelectorAll('div')].at(-1), { height: '40px', marginBottom: 1 });
  });
});

import type { ReactNode } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import type { AgentPipelineVersionOption } from '../../lib/types';
import { useApplicationsStore } from '../../model/applicationsStore';
import { CompareVersionsButton } from './CompareVersionsButton';

const BASE = '/api/v2';
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const versions: AgentPipelineVersionOption[] = [
  { id: '00000001-0000-4000-8001-000000000000', name: 'latest', created_at: '2026-01-01T00:00:00Z' },
  { id: '00000002-0000-4000-8001-000000000000', name: 'v2', created_at: '2026-03-01T00:00:00Z' },
  { id: '00000003-0000-4000-8001-000000000000', name: 'v1', created_at: '2026-02-01T00:00:00Z' },
];

function renderButton(node: ReactNode): ReturnType<typeof render> {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return render(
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

function serveVersion(versionId: string, detail: Record<string, unknown>): void {
  server.use(
    http.get(`${BASE}/elitea_core/version/prompt_lib/00000007-0000-4000-8001-000000000000/00000042-0000-4000-8001-000000000000/${String(versionId)}`, () => HttpResponse.json(detail)),
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('CompareVersionsButton', () => {
  it('offers nothing when there is only one version — there is nothing to compare against', () => {
    renderButton(
      <CompareVersionsButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        versions={[versions[0] as AgentPipelineVersionOption]}
        activeVersionId={'00000001-0000-4000-8001-000000000000'}
      />,
    );
    expect(screen.queryByTestId('compare-versions-button')).not.toBeInTheDocument();
  });

  it('offers nothing until a version is actually open', () => {
    renderButton(
      <CompareVersionsButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        versions={versions}
        activeVersionId={undefined}
      />,
    );
    expect(screen.queryByTestId('compare-versions-button')).not.toBeInTheDocument();
  });

  it('opens with the newest OTHER version preselected, and never offers the open one', async () => {
    const user = userEvent.setup();
    renderButton(
      <CompareVersionsButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        versions={versions}
        activeVersionId={'00000001-0000-4000-8001-000000000000'}
      />,
    );
    await user.click(screen.getByTestId('compare-versions-button'));
    expect(await screen.findByText('Compare versions')).toBeInTheDocument();
    // The base pane names the open version; the picker holds the newest other one.
    expect(screen.getByText('latest')).toBeInTheDocument();
    expect(screen.getByTestId('compare-versions-select')).toHaveValue('00000002-0000-4000-8001-000000000000');
  });

  it('loads both versions and diffs the compared fields', async () => {
    const user = userEvent.setup();
    serveVersion('00000001-0000-4000-8001-000000000000', { id: '1', application_id: '00000042-0000-4000-8001-000000000000', name: 'latest', status: 'draft', instructions: 'Be helpful.' });
    serveVersion('00000002-0000-4000-8001-000000000000', { id: '2', application_id: '00000042-0000-4000-8001-000000000000', name: 'v2', status: 'draft', instructions: 'Be friendly.' });

    renderButton(
      <CompareVersionsButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        versions={versions}
        activeVersionId={'00000001-0000-4000-8001-000000000000'}
      />,
    );
    await user.click(screen.getByTestId('compare-versions-button'));
    await user.click(screen.getByRole('button', { name: 'Compare' }));

    const panes = await screen.findAllByTestId('text-diff-modified');
    expect(panes).toHaveLength(2);
    // Each pane shows its OWN version's text; the other side is the baseline
    // it is diffed against, so it must not appear here.
    expect(panes[0]).toHaveTextContent('Be helpful.');
    expect(panes[1]).toHaveTextContent('Be friendly.');
  });

  it('reports a failed version load instead of rendering an empty diff', async () => {
    const user = userEvent.setup();
    serveVersion('00000001-0000-4000-8001-000000000000', { id: '1', application_id: '00000042-0000-4000-8001-000000000000', name: 'latest', status: 'draft' });
    server.use(
      http.get(`${BASE}/elitea_core/version/prompt_lib/00000007-0000-4000-8001-000000000000/00000042-0000-4000-8001-000000000000/00000002-0000-4000-8001-000000000000`, () => new HttpResponse(null, { status: 500 })),
    );

    renderButton(
      <CompareVersionsButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        versions={versions}
        activeVersionId={'00000001-0000-4000-8001-000000000000'}
      />,
    );
    await user.click(screen.getByTestId('compare-versions-button'));
    await user.click(screen.getByRole('button', { name: 'Compare' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to load version details');
    expect(screen.queryByTestId('text-diff-modified')).not.toBeInTheDocument();
  });

  it('goes back to the picker without losing the modal', async () => {
    const user = userEvent.setup();
    serveVersion('00000001-0000-4000-8001-000000000000', { id: '1', application_id: '00000042-0000-4000-8001-000000000000', name: 'latest', status: 'draft', instructions: 'a' });
    serveVersion('00000002-0000-4000-8001-000000000000', { id: '2', application_id: '00000042-0000-4000-8001-000000000000', name: 'v2', status: 'draft', instructions: 'b' });

    renderButton(
      <CompareVersionsButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        versions={versions}
        activeVersionId={'00000001-0000-4000-8001-000000000000'}
      />,
    );
    await user.click(screen.getByTestId('compare-versions-button'));
    await user.click(screen.getByRole('button', { name: 'Compare' }));
    await screen.findAllByTestId('text-diff-modified');

    await user.click(screen.getByRole('button', { name: 'Change versions' }));
    await waitFor(() => expect(screen.getByTestId('compare-versions-select')).toBeInTheDocument());
  });

  /* elitea_issues: #6563 — the creator's name (already on the wire as
   * `ApplicationVersionDetail.author.name`, the same fetch every other
   * compared field uses) now appears next to each side's version name once
   * both versions have loaded. Fixed in CompareVersionsModal.tsx. */
  it('elitea_issues 6563: shows each version author next to its name once loaded', async () => {
    const user = userEvent.setup();
    serveVersion('00000001-0000-4000-8001-000000000000', {
      id: '1',
      application_id: '00000042-0000-4000-8001-000000000000',
      name: 'latest',
      status: 'draft',
      instructions: 'a',
      author: { id: 'u1', email: 'jane@example.com', name: 'Jane Doe' },
    });
    serveVersion('00000002-0000-4000-8001-000000000000', {
      id: '2',
      application_id: '00000042-0000-4000-8001-000000000000',
      name: 'v2',
      status: 'draft',
      instructions: 'b',
      author: { id: 'u2', email: 'sam@example.com', name: 'Sam Rivera' },
    });

    renderButton(
      <CompareVersionsButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        versions={versions}
        activeVersionId={'00000001-0000-4000-8001-000000000000'}
      />,
    );
    await user.click(screen.getByTestId('compare-versions-button'));
    await user.click(screen.getByRole('button', { name: 'Compare' }));

    await screen.findAllByTestId('text-diff-modified');
    expect(screen.getByText('latest · Jane Doe')).toBeInTheDocument();
    expect(screen.getByText('v2 · Sam Rivera')).toBeInTheDocument();
  });

  /* elitea_issues: #6576 — a skill attached to only one of the two compared
   * versions must appear in the Tools & Skills step (it is one more
   * `entity_type` flowing through the same tool-matching path as agents,
   * pipelines and toolkits — CompareToolsSkillsStep/matchDependencies do not
   * special-case any of them). Untested until now; not a live bug. */
  it('elitea_issues 6576: a skill attached to only the right version appears in Tools & Skills', async () => {
    const user = userEvent.setup();
    serveVersion('00000001-0000-4000-8001-000000000000', { id: '1', application_id: '00000042-0000-4000-8001-000000000000', name: 'latest', status: 'draft', instructions: 'a', tools: [] });
    serveVersion('00000002-0000-4000-8001-000000000000', {
      id: '2',
      application_id: '00000042-0000-4000-8001-000000000000',
      name: 'v2',
      status: 'draft',
      instructions: 'a',
      tools: [{ id: 's1', name: 'Release Notes Skill', type: 'skill', entity_type: 'agent' }],
    });

    renderButton(
      <CompareVersionsButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        versions={versions}
        activeVersionId={'00000001-0000-4000-8001-000000000000'}
      />,
    );
    await user.click(screen.getByTestId('compare-versions-button'));
    await user.click(screen.getByRole('button', { name: 'Compare' }));
    await screen.findAllByTestId('text-diff-modified');

    await user.click(screen.getByRole('tab', { name: 'Tools & Skills' }));
    expect(screen.getByText('Release Notes Skill')).toBeInTheDocument();
    expect(screen.getByText('Skill')).toBeInTheDocument();
  });

  /* Issue 3467: on a version read, a toolkit row's `entity_type` is the OWNER
   * of the attachment (`agent`), not its kind, so the card said "agent" for a
   * toolkit. The rows below are the shape the version read serves. */
  it('issue 3467: labels an attached toolkit "Toolkit" and a sub-agent "Agent", and pairs the toolkit across versions', async () => {
    const user = userEvent.setup();
    const toolkitRow = (id: string) => ({ id, tool_id: '00000067-0000-4000-8001-000000000000', name: 'qa5-hitl-del', type: 'artifact', entity_type: 'agent' });
    serveVersion('00000001-0000-4000-8001-000000000000', { id: '1', application_id: '00000042-0000-4000-8001-000000000000', name: 'latest', status: 'draft', instructions: 'a', tools: [toolkitRow('00000301-0000-4000-8001-000000000000')] });
    serveVersion('00000002-0000-4000-8001-000000000000', {
      id: '2',
      application_id: '00000042-0000-4000-8001-000000000000',
      name: 'v2',
      status: 'draft',
      instructions: 'a',
      tools: [
        toolkitRow('00000302-0000-4000-8001-000000000000'),
        { id: 211, name: 'QA5-cmp-sub', type: 'application', settings: { application_id: '00000211-0000-4000-8001-000000000000', application_version_id: '00000009-0000-4000-8001-000000000000' } },
      ],
    });

    renderButton(
      <CompareVersionsButton
        projectId={'00000007-0000-4000-8001-000000000000'}
        applicationId={'00000042-0000-4000-8001-000000000000'}
        versions={versions}
        activeVersionId={'00000001-0000-4000-8001-000000000000'}
      />,
    );
    await user.click(screen.getByTestId('compare-versions-button'));
    await user.click(screen.getByRole('button', { name: 'Compare' }));
    await screen.findAllByTestId('text-diff-modified');

    await user.click(screen.getByRole('tab', { name: 'Tools & Skills' }));
    // One toolkit attached to both versions through two mapping rows: one paired row, two cards.
    expect(screen.getAllByText('qa5-hitl-del')).toHaveLength(2);
    expect(screen.getAllByText('Toolkit')).toHaveLength(2);
    expect(screen.getByText('QA5-cmp-sub')).toBeInTheDocument();
    expect(screen.getByText('Agent')).toBeInTheDocument();
    expect(screen.queryByText('agent')).not.toBeInTheDocument();
  });
});

describe('CompareVersionsButton open flag (#2032)', () => {
  const props = { projectId: '00000007-0000-4000-8001-000000000000', applicationId: '00000042-0000-4000-8001-000000000000', versions, activeVersionId: '00000001-0000-4000-8001-000000000000' };

  afterEach(() => {
    useApplicationsStore.setState({ compareVersionsOpen: false });
  });

  it('clears a left-open flag when the button unmounts, so the next agent opens no modal', async () => {
    const user = userEvent.setup();
    const view = renderButton(<CompareVersionsButton {...props} />);
    await user.click(screen.getByTestId('compare-versions-button'));
    expect(useApplicationsStore.getState().compareVersionsOpen).toBe(true);
    view.unmount();
    expect(useApplicationsStore.getState().compareVersionsOpen).toBe(false);
  });

  it('clears the flag when the button cannot render (fewer than two versions)', () => {
    useApplicationsStore.setState({ compareVersionsOpen: true });
    renderButton(
      <CompareVersionsButton
        {...props}
        versions={[versions[0] as AgentPipelineVersionOption]}
      />,
    );
    expect(useApplicationsStore.getState().compareVersionsOpen).toBe(false);
  });
});

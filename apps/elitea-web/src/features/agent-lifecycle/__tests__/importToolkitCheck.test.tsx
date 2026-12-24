/**
 * The toolkits of an import that already exist (#4509): the check, the
 * preselected choice, every state of the preview, and what the import sends.
 */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { delay, http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { ToolkitImportMatch } from '@/shared/api/generated/model';
import { configureGeneratedClient, EliteaApiError, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { applyToolkitChoices, defaultChoice, toolkitCheckItems } from '../lib/importToolkitCheck';
import type { ReadImportResult } from '../lib/importTypes';
import { ImportDialog } from '../ui/ImportDialog';
import { renderWithProviders } from './testUtils';

const CHECK_URL = '/api/v2/elitea_core/toolkit_import_check/prompt_lib/:projectId';

/** The check answers with these results, and records what it was asked. */
function answerCheck(results: unknown): { asked: unknown[] } {
  const record: { asked: unknown[] } = { asked: [] };
  server.use(
    http.post(CHECK_URL, async ({ request }) => {
      record.asked.push(await request.json());
      return HttpResponse.json({ results });
    }),
  );
  return record;
}

function existing(overrides: Partial<ToolkitImportMatch> = {}): ToolkitImportMatch {
  return {
    id: 'tk-1',
    name: 'GitHub',
    type: 'github',
    created_at: '2026-03-04T10:00:00Z',
    connected: true,
    differences: [],
    missing_tools: [],
    can_use: true,
    ...overrides,
  };
}

function answer(...matches: ToolkitImportMatch[]): { import_uuid: string; matches: ToolkitImportMatch[] }[] {
  return [{ import_uuid: 'gh', matches }];
}

function pending(): ReadImportResult {
  return {
    document: {
      applications: [
        {
          entity: 'agents',
          import_uuid: 'a1',
          name: 'Reviewer',
          versions: [{ name: 'base', import_version_uuid: 'a1-base', tools: [{ import_uuid: 'gh', selected_tools: ['list_issues', 'get_issue'] }] }],
        },
      ],
      toolkits: [
        { entity: 'toolkits', import_uuid: 'gh', name: 'GitHub', type: 'github', settings: { repository: 'org/repo', token: 'abc', password: 'x', url: '{{secret.url}}' } },
        { entity: 'toolkits', import_uuid: 'link', name: 'Helper', type: 'application' },
      ],
      skills: [],
    },
    skipped: [],
  };
}

function renderDialog(onImport = vi.fn().mockResolvedValue({ status: 201, result: {}, errors: undefined }), file: ReadImportResult = pending()) {
  renderWithProviders(<ImportDialog pending={file} isImporting={false} onImport={onImport} onClose={vi.fn()} testIdPrefix="agents" projectId="p1" />);
  return onImport;
}

beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
afterEach(() => resetGeneratedClient());

describe('the toolkit check request', () => {
  it('sends type, name, identifying settings and tools; never a secret; never an application link', () => {
    expect(toolkitCheckItems(pending().document)).toEqual([
      { import_uuid: 'gh', name: 'GitHub', type: 'github', settings: { repository: 'org/repo' }, tools: ['list_issues', 'get_issue'] },
    ]);
  });

  it('reads the tool names from the toolkit settings when no agent maps any', () => {
    const document = { toolkits: [{ import_uuid: 'x', name: 'Jira', type: 'jira', settings: { selected_tools: ['a', 'b', 'a'] } }] };
    expect(toolkitCheckItems(document)[0]?.tools).toEqual(['a', 'b']);
  });
});

describe('the preselected choice', () => {
  it('uses the existing toolkit only when it is the one match, usable, identical and offers every tool', () => {
    expect(defaultChoice([existing()])).toEqual({ useExisting: true, matchId: 'tk-1' });
    expect(defaultChoice([existing({ differences: ['repository'] })]).useExisting).toBe(false);
    expect(defaultChoice([existing({ missing_tools: ['get_issue'] })]).useExisting).toBe(false);
    expect(defaultChoice([existing({ can_use: false })]).useExisting).toBe(false);
    expect(defaultChoice([existing(), existing({ id: 'tk-2' })]).useExisting).toBe(false);
  });

  it('writes the choice into the toolkit entry and leaves the document alone without one', () => {
    const document = pending().document;
    expect(applyToolkitChoices(document, new Map())).toBe(document);
    const applied = applyToolkitChoices(document, new Map([['gh', 'tk-1']]));
    const [first, second] = applied.toolkits ?? [];
    expect((first as Record<string, unknown>)['use_existing_toolkit_id']).toBe('tk-1');
    expect((second as Record<string, unknown>)['use_existing_toolkit_id']).toBeUndefined();
  });
});

describe('the import preview', () => {
  it('says it is checking and keeps Import off until the answer is in', async () => {
    server.use(
      http.post(CHECK_URL, async () => {
        await delay(150);
        return HttpResponse.json({ results: [] });
      }),
    );
    renderDialog();
    expect(await screen.findByTestId('agents-import-toolkits-checking')).toHaveTextContent('Checking whether these toolkits already exist');
    expect(screen.getByTestId('agents-import-confirm')).toBeDisabled();
    await waitFor(() => expect(screen.getByTestId('agents-import-confirm')).toBeEnabled());
    expect(screen.queryByTestId('agents-import-toolkits')).not.toBeInTheDocument();
  });

  it('does not import on Enter while the check runs', async () => {
    server.use(
      http.post(CHECK_URL, async () => {
        await delay(150);
        return HttpResponse.json({ results: answer(existing()) });
      }),
    );
    const user = userEvent.setup();
    const onImport = renderDialog();
    await screen.findByTestId('agents-import-toolkits-checking');
    await user.keyboard('{Enter}');
    expect(onImport).not.toHaveBeenCalled();
    await screen.findByTestId('agents-import-toolkit-existing');
  });

  it('offers the existing toolkit, preselected, and imports with its id', async () => {
    answerCheck(answer(existing()));
    const user = userEvent.setup();
    const onImport = renderDialog();
    const notice = await screen.findByTestId('agents-import-toolkit-existing');
    expect(notice).toHaveTextContent('"GitHub" already exists in this project');
    expect(notice).toHaveTextContent('Created');
    const group = within(notice).getByRole('radiogroup', { name: 'What to do with "GitHub"' });
    expect(within(group).getByRole('radio', { name: 'Use the existing toolkit' })).toBeChecked();
    expect(within(group).getByRole('radio', { name: 'Create a new one' })).not.toBeChecked();
    await user.click(screen.getByTestId('agents-import-confirm'));
    await waitFor(() => expect(onImport).toHaveBeenCalled());
    const sent = onImport.mock.calls[0]?.[0] as { document: { toolkits: Record<string, unknown>[] } };
    expect(sent.document.toolkits[0]?.['use_existing_toolkit_id']).toBe('tk-1');
    expect(sent.document.toolkits[1]?.['use_existing_toolkit_id']).toBeUndefined();
  });

  it('creates a new one when the person picks it, and sends no id', async () => {
    answerCheck(answer(existing()));
    const user = userEvent.setup();
    const onImport = renderDialog();
    await user.click(await screen.findByRole('radio', { name: 'Create a new one' }));
    await user.click(screen.getByTestId('agents-import-confirm'));
    await waitFor(() => expect(onImport).toHaveBeenCalled());
    const sent = onImport.mock.calls[0]?.[0] as { document: { toolkits: Record<string, unknown>[] } };
    expect(sent.document.toolkits[0]).not.toHaveProperty('use_existing_toolkit_id');
  });

  it('preselects a new one and says why when a setting differs', async () => {
    answerCheck(answer(existing({ differences: ['repository'] })));
    renderDialog();
    const notice = await screen.findByTestId('agents-import-toolkit-existing');
    expect(within(notice).getByRole('radio', { name: 'Create a new one' })).toBeChecked();
    expect(notice).toHaveTextContent('Its repository is different.');
  });

  it('names settings in words, not by their keys', async () => {
    answerCheck(answer(existing({ differences: ['base_url', 'default_branch'] })));
    renderDialog();
    expect(await screen.findByTestId('agents-import-toolkit-existing')).toHaveTextContent('Its base URL, default branch are different.');
  });

  it('names the tools the existing toolkit does not offer', async () => {
    answerCheck(answer(existing({ missing_tools: ['get_issue', 'list_issues'] })));
    renderDialog();
    expect(await screen.findByTestId('agents-import-toolkit-existing')).toHaveTextContent('It does not offer these tools: get_issue, list_issues');
  });

  it('lists several matches with their dates, none preselected, and sends the one picked', async () => {
    answerCheck(answer(existing(), existing({ id: 'tk-2', created_at: '2026-04-05T10:00:00Z' })));
    const user = userEvent.setup();
    const onImport = renderDialog();
    const notice = await screen.findByTestId('agents-import-toolkit-existing');
    const radios = within(notice).getAllByRole('radio');
    expect(radios).toHaveLength(3);
    expect(within(notice).getByRole('radio', { name: 'Create a new one' })).toBeChecked();
    await user.click(radios[1] as HTMLElement);
    await user.click(screen.getByTestId('agents-import-confirm'));
    await waitFor(() => expect(onImport).toHaveBeenCalled());
    const sent = onImport.mock.calls[0]?.[0] as { document: { toolkits: Record<string, unknown>[] } };
    expect(sent.document.toolkits[0]?.['use_existing_toolkit_id']).toBe('tk-2');
  });

  it('offers no choice when the person may not use it, and says a new one is created', async () => {
    answerCheck(answer(existing({ can_use: false })));
    renderDialog();
    const notice = await screen.findByTestId('agents-import-toolkit-existing');
    expect(notice).toHaveTextContent('You may not use it, so a new toolkit is created.');
    expect(within(notice).queryByRole('radio')).not.toBeInTheDocument();
  });

  it('says so and creates new toolkits when the check fails', async () => {
    server.use(http.post(CHECK_URL, () => HttpResponse.error()));
    const user = userEvent.setup();
    const onImport = renderDialog();
    expect(await screen.findByTestId('agents-import-toolkits-check-failed')).toHaveTextContent(
      'We could not check whether these toolkits already exist. New toolkits are created.',
    );
    await user.click(screen.getByTestId('agents-import-confirm'));
    await waitFor(() => expect(onImport).toHaveBeenCalled());
    const sent = onImport.mock.calls[0]?.[0] as { document: { toolkits: Record<string, unknown>[] } };
    expect(sent.document.toolkits[0]).not.toHaveProperty('use_existing_toolkit_id');
  });

  it('asks with the toolkit of the file, never its secrets', async () => {
    const record = answerCheck([]);
    renderDialog();
    await waitFor(() => expect(record.asked).toHaveLength(1));
    expect(record.asked[0]).toEqual({
      toolkits: [{ import_uuid: 'gh', name: 'GitHub', type: 'github', settings: { repository: 'org/repo' }, tools: ['list_issues', 'get_issue'] }],
    });
  });

  it('does not ask for a file without a toolkit to check', async () => {
    renderWithProviders(
      <ImportDialog
        pending={{ document: { applications: [{ entity: 'agents', name: 'Solo', versions: [{ name: 'base' }] }], toolkits: [], skills: [] }, skipped: [] }}
        isImporting={false}
        onImport={vi.fn()}
        onClose={vi.fn()}
        testIdPrefix="agents"
        projectId="p1"
      />,
    );
    const record = answerCheck([]);
    expect(await screen.findByTestId('agents-import-confirm')).toBeEnabled();
    expect(record.asked).toEqual([]);
  });

  it('shows the server refusal, falls back to a new toolkit for it, and lets the person try again', async () => {
    answerCheck(answer(existing()));
    const user = userEvent.setup();
    const onImport = vi.fn().mockRejectedValueOnce(
      new EliteaApiError({
        kind: 'http',
        status: 409,
        url: 'https://x.test/api/v2/elitea_core/import_wizard/prompt_lib/p1',
        body: { error: 'The toolkit "GitHub" is no longer available.', code: 'toolkit_reuse_unavailable', import_uuid: 'gh', toolkit_id: 'tk-1' },
      }),
    ).mockResolvedValue({ status: 201, result: {}, errors: undefined });
    renderDialog(onImport);
    await screen.findByTestId('agents-import-toolkit-existing');
    await user.click(screen.getByTestId('agents-import-confirm'));
    expect(await screen.findByTestId('agents-import-refusal')).toHaveTextContent('The toolkit "GitHub" is no longer available.');
    expect(screen.getByRole('radio', { name: 'Create a new one' })).toBeChecked();
    await user.click(screen.getByTestId('agents-import-confirm'));
    await waitFor(() => expect(onImport).toHaveBeenCalledTimes(2));
    const second = onImport.mock.calls[1]?.[0] as { document: { toolkits: Record<string, unknown>[] } };
    expect(second.document.toolkits[0]).not.toHaveProperty('use_existing_toolkit_id');
  });

  it('drops the reuse when the refusal names no import uuid, because the entry carried none', async () => {
    const base = pending();
    const toolkit = { ...(base.document.toolkits?.[0] as Record<string, unknown>) };
    delete toolkit['import_uuid'];
    const file: ReadImportResult = { ...base, document: { ...base.document, applications: [], toolkits: [toolkit] } };
    server.use(http.post(CHECK_URL, () => HttpResponse.json({ results: [{ import_uuid: '#1', matches: [existing()] }] })));
    const user = userEvent.setup();
    const onImport = vi.fn().mockRejectedValueOnce(
      new EliteaApiError({
        kind: 'http',
        status: 409,
        url: 'https://x.test/api/v2/elitea_core/import_wizard/prompt_lib/p1',
        body: { error: 'Using an existing toolkit needs the permission to edit toolkits.', code: 'toolkit_reuse_forbidden', import_uuid: '', toolkit_id: 'tk-1' },
      }),
    ).mockResolvedValue({ status: 201, result: {}, errors: undefined });
    renderDialog(onImport, file);
    await screen.findByTestId('agents-import-toolkit-existing');
    await user.click(screen.getByTestId('agents-import-confirm'));
    expect(await screen.findByTestId('agents-import-refusal')).toBeInTheDocument();
    expect(screen.getByRole('radio', { name: 'Create a new one' })).toBeChecked();
  });

  it('after the import names each reused toolkit, and that its file settings were not applied', async () => {
    answerCheck(answer(existing()));
    const user = userEvent.setup();
    renderDialog(vi.fn().mockResolvedValue({ status: 201, result: { toolkits: [{ id: 'tk-1', name: 'GitHub', type: 'github', reused: true }] }, errors: undefined }));
    await screen.findByTestId('agents-import-toolkit-existing');
    await user.click(screen.getByTestId('agents-import-confirm'));
    expect(await screen.findByTestId('agents-import-reused')).toHaveTextContent('"GitHub": the existing toolkit is used. The settings in your file were not applied.');
  });
});

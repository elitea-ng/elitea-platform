import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import JSZip from 'jszip';
import { delay, http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, EliteaApiError, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithProviders } from '../__tests__/testUtils';
import type { SkillNameCheck } from '../api/skillsApi';
import { SkillImportButton } from './SkillImportButton';
import { SkillImportDialog } from './SkillImportDialog';

const CHECK_URL = '/api/v2/elitea_core/skill_name_check/prompt_lib/:projectId';

/** The check answers with these matches, and the duplicate names the server would pick. */
function answerCheck(check: SkillNameCheck): void {
  server.use(
    http.post(CHECK_URL, () =>
      HttpResponse.json({
        matches: check.matches,
        suggested_names: Object.entries(check.suggestedNames).map(([name, suggested]) => ({ name, suggested_name: suggested })),
      }),
    ),
  );
}

/** The names the page asked about, as the server received them. */
function recordCheckedNames(): string[][] {
  const seen: string[][] = [];
  server.use(
    http.post(CHECK_URL, async ({ request }) => {
      seen.push(((await request.json()) as { names: string[] }).names);
      return HttpResponse.json({ matches: [], suggested_names: [] });
    }),
  );
  return seen;
}

function match(overrides: Record<string, unknown> = {}): SkillNameCheck['matches'][number] {
  return {
    name: 'Reviewer',
    existing_name: 'Reviewer',
    id: 's-1',
    created_at: '2026-03-04T10:00:00Z',
    exact: true,
    package_file_count: 0,
    base_version_id: 'v-1',
    base_state: 'state-1',
    can_replace: true,
    ...overrides,
  };
}

function taken(matches: SkillNameCheck['matches'], suggested = 'Reviewer-2'): SkillNameCheck {
  return { matches, suggestedNames: { Reviewer: suggested } };
}

const SKILL_MD = '---\nname: Reviewer\ndescription: Review code\n---\nBe careful';
const DONE = { id: 's-1', name: 'Reviewer' };

async function pickMarkdown(user: ReturnType<typeof userEvent.setup>, text = SKILL_MD): Promise<File> {
  const file = new File(['x'], 'skill.md', { type: 'text/markdown' });
  Object.defineProperty(file, 'text', { value: () => Promise.resolve(text) });
  await user.upload(document.querySelector('input[type="file"]') as HTMLInputElement, file);
  return file;
}

function renderButton(onImport = vi.fn().mockResolvedValue(DONE), onImported = vi.fn()) {
  renderWithProviders(<SkillImportButton projectId="p1" isImporting={false} onImport={onImport} onImported={onImported} />);
  return { onImport, onImported };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  answerCheck({ matches: [], suggestedNames: {} });
});
afterEach(() => resetGeneratedClient());

describe('skill import, the name is free', () => {
  it('asks the check with the names of the file and imports with on_conflict ask', async () => {
    const user = userEvent.setup();
    const checked = recordCheckedNames();
    const { onImport } = renderButton();
    const file = await pickMarkdown(user);
    expect(await screen.findByText('Review code')).toBeInTheDocument();
    expect(checked).toEqual([['Reviewer']]);
    expect(screen.queryByTestId('skill-import-conflict')).not.toBeInTheDocument();
    expect(screen.queryByTestId('skill-import-check-failed')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Import' }));
    await waitFor(() => expect(onImport).toHaveBeenCalledWith({ file, onConflict: 'ask' }));
  });

  it('reads the names of a plugin from each SKILL.md, not from the folder', async () => {
    const user = userEvent.setup();
    const checked = recordCheckedNames();
    renderButton();
    const plugin = new JSZip();
    plugin.file('.claude-plugin/plugin.json', '{}');
    plugin.file('skills/folder-one/SKILL.md', '---\nname: Real One\ndescription: d\n---\nOne');
    plugin.file('skills/folder-two/SKILL.md', '---\nname: Real Two\ndescription: d\n---\nTwo');
    const bytes = await plugin.generateAsync({ type: 'arraybuffer' });
    const file = new File([bytes], 'plug.zip', { type: 'application/zip' });
    Object.defineProperty(file, 'arrayBuffer', { value: () => Promise.resolve(bytes) });
    await user.upload(document.querySelector('input[type="file"]') as HTMLInputElement, file);
    expect(await screen.findByText('Real One')).toBeInTheDocument();
    expect(checked).toEqual([['Real One', 'Real Two']]);
    expect(screen.queryByText('folder-one')).not.toBeInTheDocument();
  });

  it('opens the normal dialog with a visible line when the check fails, and still asks on import', async () => {
    server.use(http.post(CHECK_URL, () => HttpResponse.error()));
    const user = userEvent.setup();
    const { onImport } = renderButton();
    const file = await pickMarkdown(user);
    expect(await screen.findByTestId('skill-import-check-failed')).toHaveTextContent(
      'We could not check whether this skill already exists. If it does, you will be asked after the upload.',
    );
    await user.click(screen.getByRole('button', { name: 'Import' }));
    await waitFor(() => expect(onImport).toHaveBeenCalledWith({ file, onConflict: 'ask' }));
  });

  it('does not wait longer than a second for the check', async () => {
    server.use(http.post(CHECK_URL, async () => {
      await delay('infinite');
      return HttpResponse.json({});
    }));
    const user = userEvent.setup();
    renderButton();
    await pickMarkdown(user);
    expect(await screen.findByTestId('skill-import-check-failed', undefined, { timeout: 3000 })).toBeInTheDocument();
  });
});

describe('skill import, the name is taken', () => {
  it('opens in the conflict state: title, date, what the choice does, three buttons, focus on Cancel', async () => {
    answerCheck(taken([match()]));
    const user = userEvent.setup();
    renderButton();
    await pickMarkdown(user);
    const dialog = await screen.findByRole('alertdialog');
    expect(within(dialog).getByRole('region', { name: 'A skill named "Reviewer" already exists' })).toBeInTheDocument();
    expect(dialog).toHaveTextContent('Created');
    expect(dialog).toHaveTextContent('Agents and chats that use its base version will switch to the new text.');
    expect(dialog).toHaveTextContent('The current version is saved, and you can restore it from Versions.');
    expect(dialog).not.toHaveTextContent('Replace removes');
    // The instructions preview of #4500 stays.
    expect(within(dialog).getByTestId('skill-import-preview-instructions')).toHaveTextContent('Be careful');
    const buttons = within(dialog).getAllByRole('button').map((button) => button.textContent);
    expect(buttons.slice(-3)).toEqual(['Cancel', 'Create duplicate as "Reviewer-2"', 'Replace']);
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveFocus();
    // The dialog is named by its own title, so a screen reader hears what is asked.
    expect(dialog).toHaveAccessibleName('Import skill');
  });

  it('replaces the skill it found, with the base state the person saw', async () => {
    answerCheck(taken([match()]));
    const user = userEvent.setup();
    const { onImport, onImported } = renderButton(
      vi.fn().mockResolvedValue({ ...DONE, outcome: 'replaced', saved_version_name: 'before-import-20261223-101500' }),
    );
    const file = await pickMarkdown(user);
    await user.click(await screen.findByRole('button', { name: 'Replace' }));
    await waitFor(() => expect(onImport).toHaveBeenCalledWith({ file, onConflict: 'replace', targetId: 's-1', expectedBase: 'state-1' }));
    await waitFor(() =>
      expect(onImported).toHaveBeenCalledWith({
        message: 'Replaced "Reviewer". The old version is saved as before-import-20261223-101500; restore it from Versions.',
        skillId: 's-1',
      }),
    );
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument();
  });

  it('creates the duplicate and says the real final name', async () => {
    answerCheck(taken([match()], 'Reviewer-3'));
    const user = userEvent.setup();
    const { onImport, onImported } = renderButton(vi.fn().mockResolvedValue({ id: 's-9', name: 'Reviewer-3', outcome: 'duplicated' }));
    const file = await pickMarkdown(user);
    await user.click(await screen.findByRole('button', { name: 'Create duplicate as "Reviewer-3"' }));
    await waitFor(() => expect(onImport).toHaveBeenCalledWith({ file, onConflict: 'duplicate' }));
    await waitFor(() => expect(onImported).toHaveBeenCalledWith({ message: 'Created the duplicate "Reviewer-3".', skillId: 's-9' }));
  });

  it('says how many files Replace removes when the file has fewer', async () => {
    answerCheck(taken([match({ package_file_count: 3 })]));
    const user = userEvent.setup();
    renderButton();
    await pickMarkdown(user);
    expect(await screen.findByRole('alertdialog')).toHaveTextContent('Replace removes the 3 files of the existing skill.');
  });

  it('lists several matches with their dates and keeps Replace off until one is chosen', async () => {
    answerCheck(taken([match(), match({ id: 's-2', existing_name: 'reviewer', created_at: '2026-04-05T10:00:00Z', base_state: 'state-2' })]));
    const user = userEvent.setup();
    const { onImport } = renderButton();
    const file = await pickMarkdown(user);
    const dialog = await screen.findByRole('alertdialog');
    const group = within(dialog).getByRole('radiogroup', { name: 'Skills with this name' });
    expect(within(group).getAllByRole('radio')).toHaveLength(2);
    const replace = within(dialog).getByRole('button', { name: 'Replace' });
    expect(replace).toBeDisabled();
    expect(within(dialog).getByTestId('skill-import-replace-reason')).toHaveTextContent('Choose the skill to replace.');
    expect(replace).toHaveAccessibleDescription('Choose the skill to replace.');
    await user.click(within(group).getAllByRole('radio')[1] as HTMLElement);
    expect(replace).toBeEnabled();
    await user.click(replace);
    await waitFor(() => expect(onImport).toHaveBeenCalledWith({ file, onConflict: 'replace', targetId: 's-2', expectedBase: 'state-2' }));
  });

  it.each([
    ['base_not_draft', 'Its base version is not a draft, so it cannot be replaced.'],
    ['no_update_permission', 'You may not change this skill, so it cannot be replaced.'],
  ])('disables Replace with its reason when %s, and the duplicate still works', async (reason, words) => {
    answerCheck(taken([match({ can_replace: false, blocked_reason: reason })]));
    const user = userEvent.setup();
    const { onImport } = renderButton();
    const file = await pickMarkdown(user);
    const dialog = await screen.findByRole('alertdialog');
    expect(within(dialog).getByRole('button', { name: 'Replace' })).toBeDisabled();
    expect(within(dialog).getByTestId('skill-import-replace-reason')).toHaveTextContent(words);
    await user.click(within(dialog).getByRole('button', { name: /Create duplicate/ }));
    await waitFor(() => expect(onImport).toHaveBeenCalledWith({ file, onConflict: 'duplicate' }));
  });

  it('offers only the duplicate for a plugin whose name matches several skills', async () => {
    answerCheck({
      matches: [match({ name: 'Real One' }), match({ name: 'Real One', id: 's-2' })],
      suggestedNames: { 'Real One': 'Real One-2' },
    });
    const user = userEvent.setup();
    renderButton();
    const plugin = new JSZip();
    plugin.file('.claude-plugin/plugin.json', '{}');
    plugin.file('skills/a/SKILL.md', '---\nname: Real One\ndescription: d\n---\nOne');
    const bytes = await plugin.generateAsync({ type: 'arraybuffer' });
    const file = new File([bytes], 'plug.zip', { type: 'application/zip' });
    Object.defineProperty(file, 'arrayBuffer', { value: () => Promise.resolve(bytes) });
    await user.upload(document.querySelector('input[type="file"]') as HTMLInputElement, file);
    const dialog = await screen.findByRole('alertdialog');
    expect(within(dialog).getByRole('button', { name: 'Replace' })).toBeDisabled();
    expect(within(dialog).getByTestId('skill-import-replace-reason')).toHaveTextContent('Several skills share a name');
  });
});

describe('skill import, a plugin takes one Replace', () => {
  async function pickPlugin(user: ReturnType<typeof userEvent.setup>): Promise<File> {
    const plugin = new JSZip();
    plugin.file('.claude-plugin/plugin.json', '{}');
    plugin.file('skills/a/SKILL.md', '---\nname: Real One\ndescription: d\n---\nOne');
    plugin.file('skills/b/SKILL.md', '---\nname: Real Two\ndescription: d\n---\nTwo');
    const bytes = await plugin.generateAsync({ type: 'arraybuffer' });
    const file = new File([bytes], 'plug.zip', { type: 'application/zip' });
    Object.defineProperty(file, 'arrayBuffer', { value: () => Promise.resolve(bytes) });
    await user.upload(document.querySelector('input[type="file"]') as HTMLInputElement, file);
    return file;
  }

  it('sends the target of the one colliding skill, so the server does not refuse it', async () => {
    answerCheck({ matches: [match({ name: 'Real One' })], suggestedNames: { 'Real One': 'Real One-2' } });
    const user = userEvent.setup();
    const { onImport } = renderButton();
    const file = await pickPlugin(user);
    const dialog = await screen.findByRole('alertdialog');
    const replace = within(dialog).getByRole('button', { name: 'Replace' });
    expect(replace).toBeEnabled();
    await user.click(replace);
    await waitFor(() => expect(onImport).toHaveBeenCalledWith({ file, onConflict: 'replace', targetId: 's-1', expectedBase: 'state-1' }));
  });
});

describe('skill import, every replaced skill is held to the state the person saw', () => {
  it('sends the state of each other skill of a plugin in expectedBases, beside the target and its state', async () => {
    const user = userEvent.setup();
    answerCheck({
      matches: [match({ name: 'Real One', id: 's-1', base_state: 'state-1' }), match({ name: 'Real Two', id: 's-2', base_state: 'state-2' })],
      suggestedNames: {},
    });
    const { onImport } = renderButton();
    const plugin = new JSZip();
    plugin.file('.claude-plugin/plugin.json', '{}');
    plugin.file('skills/a/SKILL.md', '---\nname: Real One\ndescription: d\n---\nOne');
    plugin.file('skills/b/SKILL.md', '---\nname: Real Two\ndescription: d\n---\nTwo');
    const bytes = await plugin.generateAsync({ type: 'arraybuffer' });
    const file = new File([bytes], 'plug.zip', { type: 'application/zip' });
    Object.defineProperty(file, 'arrayBuffer', { value: () => Promise.resolve(bytes) });
    await user.upload(document.querySelector('input[type="file"]') as HTMLInputElement, file);
    await user.click(await screen.findByRole('button', { name: 'Replace' }));
    await waitFor(() =>
      expect(onImport).toHaveBeenCalledWith({
        file,
        onConflict: 'replace',
        targetId: 's-1',
        expectedBase: 'state-1',
        expectedBases: { 's-2': 'state-2' },
      }),
    );
  });
});

describe('skill import, a member who may create but not list skills', () => {
  function namesNoSkill(): EliteaApiError {
    return new EliteaApiError({
      kind: 'http',
      status: 409,
      url: 'https://x.test/api/v2/elitea_core/skill_import/prompt_lib/p1',
      body: { error: 'A skill named "Reviewer" already exists', code: 'skill_name_exists' },
    });
  }

  it('is told the name is taken and offered only Cancel and Create duplicate, with focus on Cancel', async () => {
    const user = userEvent.setup();
    const { onImport } = renderButton(vi.fn().mockRejectedValueOnce(namesNoSkill()).mockResolvedValue(DONE));
    const file = await pickMarkdown(user);
    await user.click(await screen.findByRole('button', { name: 'Import' }));
    const dialog = await screen.findByRole('alertdialog');
    expect(dialog).toHaveTextContent('A skill named "Reviewer" already exists');
    expect(dialog).toHaveTextContent('You may not see the skills of this project');
    expect(within(dialog).queryByRole('button', { name: 'Replace' })).not.toBeInTheDocument();
    expect(within(dialog).queryByTestId('skill-import-replace-reason')).not.toBeInTheDocument();
    expect(dialog).not.toHaveTextContent('Agents and chats that use its base version');
    expect(within(dialog).getAllByRole('button').map((button) => button.textContent).slice(-2)).toEqual(['Cancel', 'Create duplicate']);
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveFocus();
    await user.click(within(dialog).getByRole('button', { name: 'Create duplicate' }));
    await waitFor(() => expect(onImport).toHaveBeenLastCalledWith({ file, onConflict: 'duplicate' }));
  });
});

describe('skill import, the server refuses with a choice', () => {
  function refusal(code: string, matches: unknown[] = [match()]): EliteaApiError {
    return new EliteaApiError({
      kind: 'http',
      status: 409,
      url: 'https://x.test/api/v2/elitea_core/skill_import/prompt_lib/p1',
      body: { error: 'taken', code, matches, suggested_names: [{ name: 'Reviewer', suggested_name: 'Reviewer-2' }] },
    });
  }

  it('shows the conflict in the same dialog and keeps the file when the check was missed', async () => {
    server.use(http.post(CHECK_URL, () => HttpResponse.error()));
    const user = userEvent.setup();
    const { onImport } = renderButton(vi.fn().mockRejectedValueOnce(refusal('skill_name_exists')).mockResolvedValue(DONE));
    const file = await pickMarkdown(user);
    await user.click(await screen.findByRole('button', { name: 'Import' }));
    const dialog = await screen.findByRole('alertdialog');
    expect(dialog).toHaveTextContent('A skill named "Reviewer" already exists');
    expect(screen.queryByTestId('skill-import-check-failed')).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Replace' }));
    await waitFor(() => expect(onImport).toHaveBeenLastCalledWith({ file, onConflict: 'replace', targetId: 's-1', expectedBase: 'state-1' }));
  });

  it('says the skill changed when the target changed, with the fresh matches', async () => {
    answerCheck(taken([match()]));
    const user = userEvent.setup();
    renderButton(vi.fn().mockRejectedValue(refusal('skill_target_changed', [match({ base_state: 'state-2' })])));
    await pickMarkdown(user);
    await user.click(await screen.findByRole('button', { name: 'Replace' }));
    expect(await screen.findByText('This skill changed since you looked. Check it and choose again.')).toBeInTheDocument();
    expect(screen.getByRole('alertdialog')).toBeInTheDocument();
  });

  it('returns to the plain preview when the chosen skill is gone, and writes nothing until Import', async () => {
    answerCheck(taken([match()]));
    const user = userEvent.setup();
    const { onImport } = renderButton(vi.fn().mockRejectedValueOnce(refusal('skill_target_changed', [])).mockResolvedValue(DONE));
    const file = await pickMarkdown(user);
    await user.click(await screen.findByRole('button', { name: 'Replace' }));
    expect(await screen.findByTestId('skill-import-target-gone')).toHaveTextContent('no longer exists');
    expect(screen.queryByText(/0 skills in this file/)).not.toBeInTheDocument();
    expect(onImport).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole('button', { name: 'Import' }));
    await waitFor(() => expect(onImport).toHaveBeenLastCalledWith({ file, onConflict: 'ask' }));
  });

  it('keeps Replace off when the server says the base is not a draft', async () => {
    answerCheck(taken([match()]));
    const user = userEvent.setup();
    renderButton(vi.fn().mockRejectedValue(refusal('skill_base_not_draft', [match({ can_replace: false, blocked_reason: 'base_not_draft' })])));
    await pickMarkdown(user);
    await user.click(await screen.findByRole('button', { name: 'Replace' }));
    await waitFor(() => expect(screen.getByRole('button', { name: 'Replace' })).toBeDisabled());
    expect(screen.getByTestId('skill-import-replace-reason')).toHaveTextContent('not a draft');
  });
});

describe('skill import, keyboard', () => {
  it('Escape cancels and writes nothing; Tab reaches the duplicate and Replace in order', async () => {
    answerCheck(taken([match()]));
    const user = userEvent.setup();
    const { onImport } = renderButton();
    await pickMarkdown(user);
    const dialog = await screen.findByRole('alertdialog');
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveFocus();
    await user.tab();
    expect(within(dialog).getByRole('button', { name: /Create duplicate/ })).toHaveFocus();
    await user.tab();
    expect(within(dialog).getByRole('button', { name: 'Replace' })).toHaveFocus();
    fireEvent.keyDown(dialog, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument());
    expect(onImport).not.toHaveBeenCalled();
  });
});

describe('skill import, focus', () => {
  const pending = {
    file: new File(['x'], 'skill.md'),
    preview: { kind: 'markdown', name: 'Reviewer', description: 'Review code', fileCount: 0, names: ['Reviewer'], instructions: 'Be careful' },
    conflict: { code: 'skill_name_exists' as const, matches: [match()], suggestedNames: { Reviewer: 'Reviewer-2' } },
    checkFailed: false,
  };
  const props = { pickedId: undefined, onPick: vi.fn(), onCancel: vi.fn(), onSubmit: vi.fn() };

  it('lands on Cancel once the write that the conflict answers has ended, not while the buttons are still disabled', () => {
    const view = renderWithProviders(<SkillImportDialog {...props} pending={pending as never} isSubmitting />);
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Cancel' })).not.toHaveFocus();
    view.rerender(<SkillImportDialog {...props} pending={pending as never} isSubmitting={false} />);
    expect(screen.getByRole('button', { name: 'Cancel' })).toHaveFocus();
  });
});

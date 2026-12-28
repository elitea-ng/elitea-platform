import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import JSZip from 'jszip';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, EliteaApiError, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithProviders } from '../__tests__/testUtils';
import { MAX_IMPORT_FILE_BYTES } from '../lib/skillImport';
import { SkillImportButton } from './SkillImportButton';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(http.post('/api/v2/elitea_core/skill_name_check/prompt_lib/:projectId', () => HttpResponse.json({ matches: [], suggested_names: [] })));
});
afterEach(() => resetGeneratedClient());

describe('SkillImportButton', () => {
  it('rejects files that are not Markdown', async () => {
    const user = userEvent.setup({ applyAccept: false });
    renderWithProviders(
      <SkillImportButton
        projectId="p1"
        isImporting={false}
        onImport={vi.fn()}
      />,
    );
    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, new File(['x'], 'skill.txt', { type: 'text/plain' }));
    expect(screen.getByRole('alert')).toHaveTextContent('Only .md');
  });

  it('stages valid frontmatter and imports after confirmation', async () => {
    const user = userEvent.setup();
    const onImport = vi.fn().mockResolvedValue({ id: 's1', name: 'Reviewer' });
    renderWithProviders(
      <SkillImportButton
        projectId="p1"
        isImporting={false}
        onImport={onImport}
      />,
    );
    const file = new File(['x'], 'skill.md', { type: 'text/markdown' });
    Object.defineProperty(file, 'text', {
      value: () => Promise.resolve('---\nname: Reviewer\ndescription: Review code\n---\nBe careful'),
    });
    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, file);
    expect(await screen.findByText('Reviewer')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Import' }));
    await waitFor(() => expect(onImport).toHaveBeenCalledWith({ file, onConflict: 'ask' }));
  });

  it('previews .skill archive and Claude plugin packages before importing', async () => {
    const user = userEvent.setup();
    const onImport = vi.fn().mockResolvedValue({ id: 's1', name: 'Reviewer' });
    renderWithProviders(
      <SkillImportButton
        projectId="p1"
        isImporting={false}
        onImport={onImport}
      />,
    );
    const zip = new JSZip();
    zip.file('SKILL.md', '---\nname: pkg-skill\ndescription: Packaged skill\n---\nInstructions');
    zip.file('references/guide.md', '# Ref');
    const bytes = await zip.generateAsync({ type: 'arraybuffer' });
    const file = new File([bytes], 'pkg.skill', { type: 'application/zip' });
    Object.defineProperty(file, 'arrayBuffer', { value: () => Promise.resolve(bytes) });

    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, file);
    expect(await screen.findByText('pkg-skill')).toBeInTheDocument();
    expect(screen.getByText(/Included package files: 1/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Import' }));
    await waitFor(() => expect(onImport).toHaveBeenCalledWith({ file, onConflict: 'ask' }));
  });

  it('rejects oversized files pre-flight and surfaces errors when onImport rejects', async () => {
    const user = userEvent.setup();
    const onImport = vi.fn().mockRejectedValue(
      new EliteaApiError({ kind: 'http', status: 400, url: 'https://x.test/api/v2/elitea_core/skill_import/prompt_lib/00000001-0000-4000-8001-000000000000', body: { error: 'Field "disable-model-invocation" must be true or false' } }),
    );
    renderWithProviders(<SkillImportButton projectId="p1" isImporting={false} onImport={onImport} />);

    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    const tooLarge = new File(['x'], 'huge.zip', { type: 'application/zip' });
    Object.defineProperty(tooLarge, 'size', { value: MAX_IMPORT_FILE_BYTES + 1 });
    await user.upload(input, tooLarge);
    expect(screen.getByRole('alert')).toHaveTextContent('32 MB');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();

    const validMd = new File(['x'], 'skill.md', { type: 'text/markdown' });
    Object.defineProperty(validMd, 'text', {
      value: () => Promise.resolve('---\nname: Reviewer\ndescription: Review code\n---\nBody'),
    });
    await user.upload(input, validMd);
    expect(await screen.findByText('Reviewer')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Import' }));

    // #4500: the server's sentence, never the `eliteaFetch: 400 from <url>` line.
    expect(await screen.findByRole('alert')).toHaveTextContent('Field "disable-model-invocation" must be true or false');
    expect(screen.getByRole('alert')).not.toHaveTextContent('eliteaFetch');
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  it('falls back to a plain sentence when the refusal carries none', async () => {
    const user = userEvent.setup();
    const onImport = vi.fn().mockRejectedValue(new EliteaApiError({ kind: 'http', status: 400, url: 'https://x.test/api/v2/skill_import', body: undefined }));
    renderWithProviders(<SkillImportButton projectId="p1" isImporting={false} onImport={onImport} />);
    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    const file = new File(['x'], 'skill.md', { type: 'text/markdown' });
    Object.defineProperty(file, 'text', { value: () => Promise.resolve('---\nname: Reviewer\ndescription: Review code\n---\nBody') });
    await user.upload(input, file);
    await user.click(await screen.findByRole('button', { name: 'Import' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to import skill.');
    expect(screen.getByRole('alert')).not.toHaveTextContent('eliteaFetch');
  });

  it('shows the instructions of a Markdown skill as plain text in a keyboard-reachable read-only block (#4507)', async () => {
    const user = userEvent.setup();
    renderWithProviders(<SkillImportButton projectId="p1" isImporting={false} onImport={vi.fn()} />);
    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    const file = new File(['x'], 'skill.md', { type: 'text/markdown' });
    Object.defineProperty(file, 'text', {
      value: () => Promise.resolve('---\nname: Reviewer\ndescription: Review code\n---\nBe careful <b>now</b>\nSecond line'),
    });
    await user.upload(input, file);
    const block = await screen.findByTestId('skill-import-preview-instructions');
    expect(block).toHaveTextContent('Be careful <b>now</b>');
    expect(block.querySelector('b')).toBeNull();
    expect(block).toHaveAttribute('tabindex', '0');
    expect(block).toHaveAccessibleName('Instructions');
    expect(block).not.toHaveAttribute('contenteditable');
  });

  it('shows the instructions of the SKILL.md of an archive, and none for a plugin with several skills', async () => {
    const user = userEvent.setup();
    renderWithProviders(<SkillImportButton projectId="p1" isImporting={false} onImport={vi.fn()} />);
    const input = document.querySelector('input[type="file"]') as HTMLInputElement;

    const archive = new JSZip();
    archive.file('SKILL.md', '---\nname: pkg-skill\ndescription: Packaged skill\n---\nPackage instructions');
    const archiveBytes = await archive.generateAsync({ type: 'arraybuffer' });
    const archiveFile = new File([archiveBytes], 'pkg.skill', { type: 'application/zip' });
    Object.defineProperty(archiveFile, 'arrayBuffer', { value: () => Promise.resolve(archiveBytes) });
    await user.upload(input, archiveFile);
    expect(await screen.findByTestId('skill-import-preview-instructions')).toHaveTextContent('Package instructions');
    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    const plugin = new JSZip();
    plugin.file('.claude-plugin/plugin.json', '{}');
    plugin.file('skills/one/SKILL.md', '---\nname: one\ndescription: d\n---\nOne body');
    plugin.file('skills/two/SKILL.md', '---\nname: two\ndescription: d\n---\nTwo body');
    const pluginBytes = await plugin.generateAsync({ type: 'arraybuffer' });
    const pluginFile = new File([pluginBytes], 'plug.zip', { type: 'application/zip' });
    Object.defineProperty(pluginFile, 'arrayBuffer', { value: () => Promise.resolve(pluginBytes) });
    await user.upload(input, pluginFile);
    expect(await screen.findByText('one')).toBeInTheDocument();
    expect(screen.queryByTestId('skill-import-preview-instructions')).not.toBeInTheDocument();
  });
});

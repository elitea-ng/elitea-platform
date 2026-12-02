import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithProviders } from '../__tests__/testUtils';
import { SkillFilesTab } from './SkillFilesTab';

const BASE = '/api/v2';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('SkillFilesTab', () => {
  it('lists grouped package files, creates, renames, edits, and deletes files', async () => {
    const user = userEvent.setup();
    let files = [
      {
        path: 'references/guide.md',
        size: 12,
        sha256: 'a'.repeat(64),
        content_type: 'text/markdown',
        is_text: true,
      },
      {
        path: 'scripts/run.py',
        size: 20,
        sha256: 'b'.repeat(64),
        content_type: 'text/x-python',
        is_text: true,
      },
    ];
    let storedGuide = '# Guide v1';

    server.use(
      http.get(`${BASE}/elitea_core/skill_files/prompt_lib/:projectId/:skillId/:versionId`, () =>
        HttpResponse.json({ files }),
      ),
      http.get(`${BASE}/elitea_core/skill_file/prompt_lib/:projectId/:skillId/:versionId/*`, () =>
        HttpResponse.text(storedGuide, { headers: { 'Content-Type': 'text/markdown' } }),
      ),
      http.put(`${BASE}/elitea_core/skill_file/prompt_lib/:projectId/:skillId/:versionId/*`, ({ request }) => {
        const path = new URL(request.url).pathname.split('/v1/')[1] ?? '';
        const decoded = decodeURIComponent(path);
        const entry = {
          path: decoded,
          size: 16,
          sha256: 'c'.repeat(64),
          content_type: 'text/markdown',
          is_text: true,
        };
        files = [...files.filter((f) => f.path !== decoded), entry];
        return HttpResponse.json(entry);
      }),
      http.patch(`${BASE}/elitea_core/skill_file/prompt_lib/:projectId/:skillId/:versionId/*`, async ({ request }) => {
        const body = (await request.json()) as { new_path: string };
        files = files.map((f) => (f.path === 'references/guide.md' ? { ...f, path: body.new_path } : f));
        return HttpResponse.json(files[0]);
      }),
      http.delete(`${BASE}/elitea_core/skill_file/prompt_lib/:projectId/:skillId/:versionId/*`, ({ request }) => {
        const path = decodeURIComponent(new URL(request.url).pathname.split('/v1/')[1] ?? '');
        files = files.filter((f) => f.path !== path);
        return HttpResponse.json({ ok: true });
      }),
    );

    renderWithProviders(
      <SkillFilesTab
        projectId="p1"
        skillId="s1"
        versionId="v1"
        manifestSha256={'f'.repeat(64)}
        readOnly={false}
      />,
    );

    expect(await screen.findByText('references/guide.md')).toBeInTheDocument();
    expect(screen.getByText('scripts/run.py')).toBeInTheDocument();
    expect(screen.getByText('sha256:ffffffff')).toBeInTheDocument();

    // View & edit existing text file
    await user.click(screen.getByRole('button', { name: 'View references/guide.md' }));
    const contentInput = await screen.findByTestId('skill-file-content-input');
    expect(contentInput).toHaveValue('# Guide v1');
    await user.clear(contentInput);
    await user.type(contentInput, '# Guide v2');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());

    // Create a new file
    await user.click(screen.getByTestId('skill-files-new-button'));
    await user.type(screen.getByTestId('skill-file-path-input'), 'faq.md');
    await user.type(screen.getByTestId('skill-file-content-input'), 'FAQ body');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByText('references/faq.md')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());

    // Rename file
    await user.click(screen.getByRole('button', { name: 'Rename references/guide.md' }));
    const renameInput = screen.getByTestId('skill-file-rename-input');
    await user.clear(renameInput);
    await user.type(renameInput, 'references/handbook.md');
    await user.click(screen.getByRole('button', { name: 'Rename' }));
    expect(await screen.findByText('references/handbook.md')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());

    // Delete file
    await user.click(screen.getByRole('button', { name: 'Delete scripts/run.py' }));
    await user.click(screen.getByRole('button', { name: 'Delete' }));
    await waitFor(() => expect(screen.queryByText('scripts/run.py')).not.toBeInTheDocument());
  });

  it('hides mutating actions in readOnly mode', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/skill_files/prompt_lib/:projectId/:skillId/:versionId`, () =>
        HttpResponse.json({
          files: [
            {
              path: 'assets/logo.png',
              size: 100,
              sha256: 'a'.repeat(64),
              content_type: 'image/png',
              is_text: false,
            },
          ],
        }),
      ),
    );

    renderWithProviders(
      <SkillFilesTab
        projectId="p1"
        skillId="s1"
        versionId="v1"
        readOnly
      />,
    );

    expect(await screen.findByText('assets/logo.png')).toBeInTheDocument();
    expect(screen.queryByTestId('skill-files-upload-button')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete assets/logo.png' })).not.toBeInTheDocument();
  });

  it('rejects uploads exceeding the 10 MB per-file limit before hitting the network', async () => {
    const user = userEvent.setup();
    let putCalled = false;
    server.use(
      http.get(`${BASE}/elitea_core/skill_files/prompt_lib/:projectId/:skillId/:versionId`, () =>
        HttpResponse.json({ files: [] }),
      ),
      http.put(`${BASE}/elitea_core/skill_file/prompt_lib/:projectId/:skillId/:versionId/*`, () => {
        putCalled = true;
        return HttpResponse.json({});
      }),
    );

    renderWithProviders(
      <SkillFilesTab projectId="p1" skillId="s1" versionId="v1" readOnly={false} />,
    );
    await screen.findByTestId('skill-files-upload-button');
    const uploadInput = document.querySelector('input[type="file"]') as HTMLInputElement;
    const oversized = new File(['x'], 'large.bin', { type: 'application/octet-stream' });
    Object.defineProperty(oversized, 'size', { value: 10 * 1024 * 1024 + 1 });
    await user.upload(uploadInput, oversized);

    expect(await screen.findByRole('alert')).toHaveTextContent('10 MB');
    expect(putCalled).toBe(false);
  });
});

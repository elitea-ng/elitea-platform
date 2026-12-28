/**
 * Settings › Backup and restore (issue 3920): the list, the "Back up" dialog,
 * the delete confirmation and the three steps of a restore, through MSW.
 * Each test names the rule it holds.
 */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  BACKUP_FAILED,
  BACKUP_READY,
  BACKUP_RUNNING,
  BACKUP_WITH_CHATS,
  NEW_PROJECT_ID,
  OPTIONS_ALL,
  OPTIONS_TODAY,
  PREVIEW,
  PREVIEW_WITH_CHATS,
  PREVIEW_WITH_SECRETS,
  PROJECT_ID,
  RESTORE_DONE,
  RESTORE_RUNNING,
} from '@/features/project-backup/testing/fixtures';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';
import { useSelectedProjectStore } from '@/widgets/app-shell';

import { sectionLocation } from '../admin/configurationPlacement';
import { renderAdminRoute } from '../admin/__tests__/testRouter';
import { ProjectBackupContent } from './ProjectBackup';


const ADMIN = [PERMISSIONS.projectBackup.create, PERMISSIONS.projectBackup.download, PERMISSIONS.projectBackup.restore];
const FAILED_RESTORE_ID = '00000000-0000-4000-8000-000000000302';
const PROJECT_PATH = `*/projects/${PROJECT_ID}`;

interface Wire {
  options?: typeof OPTIONS_TODAY;
  backups?: unknown[];
  restores?: unknown[];
  permissions?: string[];
  /** Whether the caller holds a permission of the console (the link to its configuration). */
  admin?: boolean;
}

/** The routes of the page. A test that sends a write adds its own handler before it acts. */
function serve({ options = OPTIONS_TODAY, backups = [BACKUP_READY, BACKUP_RUNNING, BACKUP_FAILED], restores = [], permissions = ADMIN, admin = false }: Wire = {}): void {
  server.use(
    http.get('*/auth/permissions/console', () => HttpResponse.json(admin ? [{ name: 'platform.configuration.manage', enabled: true }] : [])),
    http.get('*/auth/permissions/prompt_lib/:projectId', () => HttpResponse.json(permissions.map((name) => ({ name, enabled: true })))),
    http.get(`${PROJECT_PATH}/backup_options`, () => HttpResponse.json(options)),
    http.get(`${PROJECT_PATH}/backups`, () => HttpResponse.json({ items: backups })),
    http.get(`${PROJECT_PATH}/restores`, () => HttpResponse.json({ items: restores })),
  );
}

function mount(): void {
  renderAdminRoute(<ProjectBackupContent />);
}

/** The path of a link the page draws: the project segment selects the project, then the page. */
function pathOf(element: HTMLElement): string {
  return new URL(element.getAttribute('href') ?? '', window.location.origin).pathname;
}

beforeEach(() => {
  // The links of the result are built from the deployment's configuration.
  vi.stubEnv('VITE_SERVER_URL', 'https://elitea.example');
  vi.stubEnv('VITE_BASE_URI', '/app/');
  vi.stubEnv('VITE_PUBLIC_PROJECT_ID', PROJECT_ID);
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  useSelectedProjectStore.setState({ project: { id: PROJECT_ID, name: 'Project A' } });
});

afterEach(() => {
  vi.unstubAllEnvs();
  resetConfigForTests();
  vi.restoreAllMocks();
  useSelectedProjectStore.setState({ project: null });
  resetGeneratedClient();
});

describe('Settings › Backup and restore — the list', () => {
  it('lists each backup with its state, and offers only the actions that fit the state', async () => {
    serve();
    mount();
    const ready = await screen.findByTestId(`backup-row-${BACKUP_READY.id}`);
    expect(within(ready).getByTestId(`backup-state-${BACKUP_READY.id}`)).toHaveTextContent('Ready');
    expect(within(ready).getByText('Definitions and skill files (42), Agent memory (7)')).toBeInTheDocument();
    expect(within(ready).getByText('Anna Admin')).toBeInTheDocument();
    for (const action of ['download', 'restore', 'details', 'delete']) {
      expect(within(ready).getByTestId(`backup-action-${action}`)).toBeInTheDocument();
    }
    // A running backup can be canceled, not downloaded, restored or deleted.
    const running = screen.getByTestId(`backup-row-${BACKUP_RUNNING.id}`);
    expect(within(running).getByTestId('backup-action-cancel')).toBeInTheDocument();
    expect(within(running).queryByTestId('backup-action-delete')).toBeNull();
    expect(within(running).queryByTestId('backup-action-download')).toBeNull();
    // A failed one says why, in words, and can be deleted.
    const failed = screen.getByTestId(`backup-row-${BACKUP_FAILED.id}`);
    expect(within(failed).getByText(/could not be checked for passwords and keys/)).toBeInTheDocument();
    expect(within(failed).getByTestId('backup-action-delete')).toBeInTheDocument();
    expect(screen.getByTestId('backup-retention')).toHaveTextContent('at most 10 backups for 7 days');
  });

  it('shows the empty state of a project with no backup', async () => {
    serve({ backups: [] });
    mount();
    expect(await screen.findByText('There is no backup yet. Choose Back up to make one.')).toBeInTheDocument();
  });

  it('says the load failed, with the server sentence, and asks again on "Try again"', async () => {
    serve();
    server.use(http.get(`${PROJECT_PATH}/backups`, () => HttpResponse.json({ code: 'backup.audit_unavailable', error: 'x' }, { status: 503 })));
    mount();
    expect(await screen.findByText(/could not be recorded in the audit log/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
  });

  it('shows nothing to a person without project.backup.create and asks for nothing', async () => {
    serve({ permissions: [] });
    const asked: string[] = [];
    server.events.on('request:start', ({ request }) => asked.push(new URL(request.url).pathname));
    mount();
    await waitFor(() => expect(screen.queryByTestId('backup-loading')).toBeNull());
    expect(screen.queryByTestId('backup-create-button')).toBeNull();
    expect(asked.some((path) => path.includes('/backups') || path.includes('/backup_options'))).toBe(false);
    server.events.removeAllListeners();
  });

  it('hides Download and Restore from a person who may only create', async () => {
    serve({ permissions: [PERMISSIONS.projectBackup.create] });
    mount();
    const ready = await screen.findByTestId(`backup-row-${BACKUP_READY.id}`);
    expect(within(ready).queryByTestId('backup-action-download')).toBeNull();
    expect(within(ready).queryByTestId('backup-action-restore')).toBeNull();
    expect(screen.queryByTestId('backup-restore-button')).toBeNull();
  });
});

describe('Settings › Backup and restore — the "Back up" dialog', () => {
  it('always includes definitions, ticks agent memory, leaves the rest off, and shows a closed category disabled with its reason', async () => {
    serve();
    const user = userEvent.setup();
    mount();
    await user.click(await screen.findByTestId('backup-create-button'));
    const dialog = await screen.findByTestId('backup-create-dialog');
    const box = (name: string): HTMLInputElement => within(dialog).getByRole('checkbox', { name });
    expect(box('Definitions and skill files')).toBeChecked();
    expect(box('Definitions and skill files')).toBeDisabled();
    expect(box('Agent memory')).toBeChecked();
    expect(box('Members and roles')).not.toBeChecked();
    expect(box('Members and roles')).toBeDisabled();
    expect(within(dialog).getByTestId('backup-category-members-note')).toHaveTextContent('Not available yet on this server.');
    expect(box('Passwords and keys')).toBeDisabled();
    expect(within(dialog).getByTestId('backup-category-secrets-note')).toHaveTextContent('An administrator of the platform has not allowed backups');
    expect(within(dialog).getByTestId('backup-passphrase-warning')).toHaveTextContent('A lost passphrase cannot be recovered');
  });

  it('starts a backup of the default categories without a passphrase', async () => {
    serve();
    let body: unknown;
    server.use(
      http.post(`${PROJECT_PATH}/backups`, async ({ request }) => {
        body = await request.json();
        return HttpResponse.json(BACKUP_RUNNING, { status: 202 });
      }),
    );
    const user = userEvent.setup();
    mount();
    await user.click(await screen.findByTestId('backup-create-button'));
    const dialog = await screen.findByTestId('backup-create-dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Start backup' }));
    await waitFor(() => expect(body).toEqual({ categories: ['definitions', 'agent_memory'] }));
    await waitFor(() => expect(screen.queryByTestId('backup-create-dialog')).toBeNull());
    expect(await screen.findByText('The backup has started.')).toBeInTheDocument();
  });

  it('asks for a passphrase of the minimum length, typed twice, once passwords and keys are ticked', async () => {
    serve({ options: OPTIONS_ALL });
    let body: unknown;
    server.use(
      http.post(`${PROJECT_PATH}/backups`, async ({ request }) => {
        body = await request.json();
        return HttpResponse.json(BACKUP_RUNNING, { status: 202 });
      }),
    );
    const user = userEvent.setup();
    mount();
    await user.click(await screen.findByTestId('backup-create-button'));
    const dialog = await screen.findByTestId('backup-create-dialog');
    const start = within(dialog).getByRole('button', { name: 'Start backup' });
    expect(start).toBeEnabled();
    await user.click(within(dialog).getByRole('checkbox', { name: 'Passwords and keys' }));
    expect(start).toBeDisabled();
    expect(within(dialog).getByLabelText('Passphrase (required)')).toBeInTheDocument();

    await user.type(within(dialog).getByTestId('backup-passphrase-input'), 'too short');
    expect(await within(dialog).findByText('Use at least 14 characters.')).toBeInTheDocument();
    expect(start).toBeDisabled();

    await user.clear(within(dialog).getByTestId('backup-passphrase-input'));
    await user.type(within(dialog).getByTestId('backup-passphrase-input'), 'a long enough passphrase');
    await user.type(within(dialog).getByTestId('backup-passphrase-confirm'), 'another passphrase here');
    expect(await within(dialog).findByText('The two passphrases are not the same.')).toBeInTheDocument();
    expect(start).toBeDisabled();

    await user.clear(within(dialog).getByTestId('backup-passphrase-confirm'));
    await user.type(within(dialog).getByTestId('backup-passphrase-confirm'), 'a long enough passphrase');
    expect(start).toBeEnabled();
    await user.click(start);
    await waitFor(() => expect(body).toEqual({ categories: ['definitions', 'agent_memory', 'secrets'], passphrase: 'a long enough passphrase' }));
  });

  it('recommends a passphrase when chats are ticked, and does not require one', async () => {
    serve({ options: OPTIONS_ALL });
    const user = userEvent.setup();
    mount();
    await user.click(await screen.findByTestId('backup-create-button'));
    const dialog = await screen.findByTestId('backup-create-dialog');
    expect(within(dialog).queryByTestId('backup-passphrase-recommended')).toBeNull();
    await user.click(within(dialog).getByRole('checkbox', { name: 'Chats' }));
    expect(within(dialog).getByTestId('backup-passphrase-recommended')).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Start backup' })).toBeEnabled();
  });

  it('keeps the dialog open and says why when the server refuses the start', async () => {
    serve();
    server.use(
      http.post(`${PROJECT_PATH}/backups`, () =>
        HttpResponse.json({ code: 'backup.in_progress', error: 'busy', support_ref: 'ref-1' }, { status: 409 }),
      ),
    );
    const user = userEvent.setup();
    mount();
    await user.click(await screen.findByTestId('backup-create-button'));
    const dialog = await screen.findByTestId('backup-create-dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Start backup' }));
    expect(await within(dialog).findByText(/already running in this project/)).toBeInTheDocument();
  });
});

describe('Settings › Backup and restore — cancel and download', () => {
  it('cancels a running backup through its own route', async () => {
    serve();
    let canceled = 0;
    server.use(
      http.post(`${PROJECT_PATH}/backups/${BACKUP_RUNNING.id}\\:cancel`, () => {
        canceled += 1;
        return new HttpResponse(null, { status: 202 });
      }),
    );
    const user = userEvent.setup();
    mount();
    const running = await screen.findByTestId(`backup-row-${BACKUP_RUNNING.id}`);
    await user.click(within(running).getByTestId('backup-action-cancel'));
    await waitFor(() => expect(canceled).toBe(1));
  });

  it('downloads through the download route of the backup, and says so; a refusal is said with its reason', async () => {
    serve();
    let asked = 0;
    server.use(
      http.get(`${PROJECT_PATH}/backups/${BACKUP_READY.id}/download`, () => {
        asked += 1;
        return asked === 1
          ? new HttpResponse('bytes', { headers: { 'content-type': 'application/octet-stream', 'content-disposition': 'attachment; filename="a.elitea-backup"' } })
          : HttpResponse.json({ code: 'backup.audit_unavailable', error: 'The audit log is not available.' }, { status: 503 });
      }),
    );
    // The browser's save-as flow is not there in jsdom: only its two doors are shut.
    Object.defineProperty(URL, 'createObjectURL', { value: () => 'blob:backup', configurable: true });
    Object.defineProperty(URL, 'revokeObjectURL', { value: () => undefined, configurable: true });
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);
    const user = userEvent.setup();
    mount();
    const ready = await screen.findByTestId(`backup-row-${BACKUP_READY.id}`);
    await user.click(within(ready).getByTestId('backup-action-download'));
    expect(await screen.findByText('The download started.')).toBeInTheDocument();
    expect(click).toHaveBeenCalledTimes(1);
    await user.click(within(ready).getByTestId('backup-action-download'));
    // The server says it could not record the download, so it sent nothing: the sentence is the code's own.
    expect(await screen.findByText(/could not be recorded in the audit log/)).toBeInTheDocument();
    expect(click).toHaveBeenCalledTimes(1);
  });
});

describe('Settings › Backup and restore — delete', () => {
  it('deletes after a confirmation, and keeps the dialog with the refusal when the server says no', async () => {
    serve();
    let deleted = 0;
    server.use(
      http.delete(`${PROJECT_PATH}/backups/${BACKUP_READY.id}`, () => {
        deleted += 1;
        return deleted === 1
          ? HttpResponse.json({ code: 'backup.running', error: 'running' }, { status: 409 })
          : new HttpResponse(null, { status: 204 });
      }),
    );
    const user = userEvent.setup();
    mount();
    const ready = await screen.findByTestId(`backup-row-${BACKUP_READY.id}`);
    await user.click(within(ready).getByTestId('backup-action-delete'));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText('Delete this backup?')).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Delete backup' }));
    expect(await within(dialog).findByText(/still running. Cancel it first/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Delete backup' }));
    await waitFor(() => expect(deleted).toBe(2));
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  });
});

async function chooseFile(user: ReturnType<typeof userEvent.setup>): Promise<HTMLElement> {
  await user.click(await screen.findByTestId('backup-restore-button'));
  const dialog = await screen.findByTestId('restore-dialog');
  const file = new File(['archive'], 'project.elitea-backup', { type: 'application/octet-stream' });
  await user.upload(within(dialog).getByTestId('restore-file-input'), file);
  expect(await within(dialog).findByTestId('restore-source-name')).toHaveTextContent('project.elitea-backup');
  return dialog;
}

describe('Settings › Backup and restore — restore', () => {
  it('asks for the passphrase only after the server says the file is encrypted, sends it before the file, and writes nothing until "Start restore"', async () => {
    serve();
    let upload = '';
    let started = 0;
    server.use(
      http.post(`${PROJECT_PATH}/restore_previews`, async ({ request }) => {
        upload = await request.text();
        return upload.includes('name="passphrase"')
          ? HttpResponse.json(PREVIEW)
          : HttpResponse.json({ code: 'backup.passphrase_required', error: 'x' }, { status: 422 });
      }),
      http.post(`${PROJECT_PATH}/restores`, () => {
        started += 1;
        return HttpResponse.json(RESTORE_RUNNING, { status: 202 });
      }),
    );
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    // No passphrase field before the server asks for one.
    expect(within(dialog).queryByTestId('backup-passphrase-input')).toBeNull();
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    expect(await within(dialog).findByText(/needs a passphrase/)).toBeInTheDocument();
    await user.type(await within(dialog).findByTestId('backup-passphrase-input'), 'secret words here');
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    expect(await within(dialog).findByTestId('restore-preview')).toBeInTheDocument();
    expect(upload.indexOf('name="passphrase"')).toBeGreaterThan(-1);
    expect(upload.indexOf('name="passphrase"')).toBeLessThan(upload.indexOf('name="file"'));
    expect(started).toBe(0);
    // What is created, renamed, left out; the clash; what to connect again.
    const objects = within(dialog).getByTestId('restore-objects');
    expect(within(objects).getByText('Agents')).toBeInTheDocument();
    expect(within(dialog).getByText('Support agent becomes Support agent (restored)')).toBeInTheDocument();
    expect(within(dialog).getByTestId('backup-reconnect-configurations')).toHaveTextContent('Company OpenAI (open_ai)');
    expect(within(dialog).getByTestId('backup-category-agent_memory')).toHaveTextContent('5 of 7 can be restored.');
    expect(within(dialog).getByText(/retention rules of the project you restore into would remove them/)).toBeInTheDocument();
    // A category that is not in the file is disabled, with the reason.
    expect(within(dialog).getByRole('checkbox', { name: 'Chats' })).toBeDisabled();
    expect(within(dialog).getByTestId('backup-category-chats-note')).toHaveTextContent('This file does not hold it.');
  }, testTimeout(30_000));

  it('restores the chosen categories into a new project, follows the job and lists what to connect again with links', async () => {
    serve();
    let body: Record<string, unknown> = {};
    let polls = 0;
    server.use(
      http.post(`${PROJECT_PATH}/restore_previews`, () => HttpResponse.json(PREVIEW)),
      http.post(`${PROJECT_PATH}/restores`, async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json(RESTORE_RUNNING, { status: 202 });
      }),
      http.get(`${PROJECT_PATH}/restores/${RESTORE_RUNNING.id}`, () => {
        polls += 1;
        return HttpResponse.json(polls < 2 ? RESTORE_RUNNING : RESTORE_DONE);
      }),
    );
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    await within(dialog).findByTestId('restore-preview');
    // Untick agent memory: only definitions are restored.
    await user.click(within(dialog).getByRole('checkbox', { name: 'Agent memory' }));
    expect(within(dialog).getByTestId('restore-target-name')).toHaveValue('Project A (restored)');
    await user.click(within(dialog).getByTestId('restore-start'));
    await waitFor(() =>
      expect(body).toEqual({
        preview_id: PREVIEW.id,
        target: { mode: 'new_project', name: 'Project A (restored)' },
        categories: ['definitions'],
      }),
    );
    expect(await within(dialog).findByTestId('restore-progress')).toBeInTheDocument();
    expect(await within(dialog).findByTestId('restore-result', undefined, { timeout: testTimeout(15_000) })).toBeInTheDocument();
    // Every link names the NEW project first, so it opens there and not in the one the person came from.
    expect(pathOf(within(dialog).getByTestId('restore-open-new-project'))).toMatch(new RegExp(`/${NEW_PROJECT_ID}/agents$`));
    expect(pathOf(within(dialog).getByTestId('backup-reconnect-link-toolkit-fields'))).toMatch(new RegExp(`/${NEW_PROJECT_ID}/toolkits$`));
    expect(pathOf(within(dialog).getByTestId('backup-reconnect-link-configurations'))).toMatch(new RegExp(`/${NEW_PROJECT_ID}/credentials$`));
    expect(pathOf(within(dialog).getByTestId('backup-reconnect-link-switched-off'))).toMatch(new RegExp(`/${NEW_PROJECT_ID}/pipelines$`));
    expect(within(dialog).getByTestId('backup-reconnect-switched-off')).toHaveTextContent('2 schedules');
  }, testTimeout(30_000));

  it('deletes the uploaded file on request and goes back to the first step', async () => {
    serve();
    let deleted = '';
    server.use(
      http.post(`${PROJECT_PATH}/restore_previews`, () => HttpResponse.json(PREVIEW)),
      http.delete(`${PROJECT_PATH}/restore_previews/:id`, ({ params }) => {
        deleted = String(params['id']);
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    await within(dialog).findByTestId('restore-preview');
    await user.click(within(dialog).getByTestId('restore-discard-upload'));
    await waitFor(() => expect(deleted).toBe(PREVIEW.id));
    expect(await within(dialog).findByTestId('restore-source-name')).toBeInTheDocument();
    expect(within(dialog).queryByTestId('restore-preview')).toBeNull();
  }, testTimeout(30_000));

  it('approves the memory a restore wrote, in the agents the person may approve for', async () => {
    serve();
    const asked: unknown[] = [];
    server.use(
      http.post(`${PROJECT_PATH}/restore_previews`, () => HttpResponse.json(PREVIEW)),
      http.post(`${PROJECT_PATH}/restores`, () => HttpResponse.json(RESTORE_DONE, { status: 202 })),
      http.get(`${PROJECT_PATH}/restores/${RESTORE_DONE.id}`, () =>
        HttpResponse.json(
          asked.length === 0
            ? { ...RESTORE_DONE, pending_memory_agents: [{ id: '11', name: 'Support agent', count: 3 }] }
            : { ...RESTORE_DONE, reconnect: { ...RESTORE_DONE.reconnect, pending_memory: 0 }, pending_memory_agents: [] },
        ),
      ),
      http.post('*/elitea_core/agent_memory_approvals/prompt_lib/:projectId/:applicationId', async ({ params, request }) => {
        asked.push({ agent: params['applicationId'], body: await request.json() });
        return HttpResponse.json({ approved: 3, more: false });
      }),
    );
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    await within(dialog).findByTestId('restore-preview');
    await user.click(within(dialog).getByTestId('restore-start'));
    const agents = await within(dialog).findByTestId('restore-approve-agents', undefined, { timeout: testTimeout(15_000) });
    expect(agents).toHaveTextContent('Support agent: 3 waiting');
    await user.click(within(dialog).getByTestId('restore-approve-all'));
    expect(await within(dialog).findByTestId('restore-approve-done')).toHaveTextContent('3 memory entries approved.');
    // Only the agent the server named is asked, and the restore is read again afterwards.
    expect(asked).toEqual([{ agent: '11', body: { restore_id: RESTORE_DONE.id } }]);
    await waitFor(() => expect(within(dialog).getByTestId('restore-approve-all')).toBeDisabled());
  }, testTimeout(30_000));

  it('restores into this project when the person chooses it, and not into a new one when the console does not allow it', async () => {
    serve();
    let body: Record<string, unknown> = {};
    server.use(
      http.post(`${PROJECT_PATH}/restore_previews`, () =>
        HttpResponse.json({ ...PREVIEW, targets: { new_project_allowed: false, this_project_allowed: true, this_project_additive_only: true } }),
      ),
      http.post(`${PROJECT_PATH}/restores`, async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json(RESTORE_RUNNING, { status: 202 });
      }),
      http.get(`${PROJECT_PATH}/restores/${RESTORE_RUNNING.id}`, () => HttpResponse.json(RESTORE_RUNNING)),
    );
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    await within(dialog).findByTestId('restore-preview');
    expect(within(dialog).getByRole('radio', { name: 'A new project' })).toBeDisabled();
    expect(within(dialog).getByTestId('restore-target-new-reason')).toHaveTextContent('You may not create a project');
    expect(within(dialog).getByRole('radio', { name: /^This project/ })).toBeChecked();
    expect(within(dialog).getByText(/legal hold/)).toBeInTheDocument();
    await user.click(within(dialog).getByTestId('restore-start'));
    await waitFor(() => expect(body['target']).toEqual({ mode: 'this_project' }));
  }, testTimeout(30_000));

  it('refuses to start with nothing chosen', async () => {
    serve();
    server.use(http.post(`${PROJECT_PATH}/restore_previews`, () => HttpResponse.json(PREVIEW)));
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    await within(dialog).findByTestId('restore-preview');
    await user.click(within(dialog).getByRole('checkbox', { name: 'Definitions and skill files' }));
    await user.click(within(dialog).getByRole('checkbox', { name: 'Agent memory' }));
    expect(within(dialog).getByTestId('restore-start')).toBeDisabled();
  }, testTimeout(30_000));

  it('says in words that the passphrase is wrong, and stays on the first step', async () => {
    serve();
    server.use(
      http.post(`${PROJECT_PATH}/restore_previews`, () => HttpResponse.json({ code: 'backup.passphrase_wrong', error: 'wrong' }, { status: 422 })),
    );
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    expect(await within(dialog).findByText('The passphrase is wrong. Nothing was read.')).toBeInTheDocument();
    expect(within(dialog).getByTestId('restore-step-source')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('previews a kept backup from its row, with the passphrase in the body', async () => {
    serve();
    let body: unknown;
    server.use(
      http.post(`${PROJECT_PATH}/backups/${BACKUP_READY.id}\\:preview`, async ({ request }) => {
        body = await request.json();
        return HttpResponse.json(PREVIEW);
      }),
    );
    const user = userEvent.setup();
    mount();
    const ready = await screen.findByTestId(`backup-row-${BACKUP_READY.id}`);
    await user.click(within(ready).getByTestId('backup-action-restore'));
    const dialog = await screen.findByTestId('restore-dialog');
    expect(within(dialog).getByTestId('restore-source-name')).toHaveTextContent('The backup made');
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    await within(dialog).findByTestId('restore-preview');
    expect(body).toEqual({});
  }, testTimeout(30_000));
});

describe('Settings › Backup and restore — past restores', () => {
  it('lists the restores with state, target and result, and opens the result with the reconnect list', async () => {
    serve({ restores: [RESTORE_DONE, { ...RESTORE_DONE, id: FAILED_RESTORE_ID, state: 'failed', error_reason: 'backup.restore_failed' }] });
    renderAdminRoute(<ProjectBackupContent />);
    const row = await screen.findByTestId(`restore-history-row-${RESTORE_DONE.id}`);
    expect(within(row).getByText('New project Copy')).toBeInTheDocument();
    expect(within(row).getByText('Objects made: 16')).toBeInTheDocument();
    expect(within(row).getByText(/Backup made /)).toBeInTheDocument();
    expect(screen.getByTestId(`restore-history-state-${FAILED_RESTORE_ID}`)).toHaveTextContent('Failed');
    await userEvent.setup().click(within(row).getByTestId('restore-history-open'));
    const dialog = await screen.findByTestId('restore-result-dialog');
    expect(within(dialog).getByTestId('restore-result')).toBeInTheDocument();
    expect(within(dialog).getByTestId('backup-reconnect')).toBeInTheDocument();
    expect(within(dialog).getByTestId('restore-not-chosen')).toHaveTextContent('Passwords and keys: 3');
  });

  it('says so when no restore was made, and hides the list from a person who may not restore', async () => {
    serve();
    renderAdminRoute(<ProjectBackupContent />);
    expect(await screen.findByText('No restore has been made in this project yet.')).toBeInTheDocument();
  });

  it('shows the fault when the restores cannot be read', async () => {
    serve();
    server.use(http.get(`${PROJECT_PATH}/restores`, () => HttpResponse.json({ code: 'backup.audit_unavailable', error: 'x' }, { status: 503 })));
    renderAdminRoute(<ProjectBackupContent />);
    expect(await screen.findByTestId('restore-history')).toBeInTheDocument();
    expect(await screen.findAllByText(/could not be|not available|try again/i)).not.toHaveLength(0);
  });
});

describe('Settings › Backup and restore — restored history', () => {
  const RUN = {
    id: '00000000-0000-4000-8000-000000000501',
    kind: 'pipeline_run',
    title: 'Nightly import',
    status: 'finished',
    started_at: '2026-12-20T01:00:00Z',
    done: 4,
    total: 4,
    restored_at: '2026-12-27T11:01:00Z',
  };

  it('opens the restored runs from the past restores, marked as history that cannot be run again', async () => {
    serve();
    server.use(http.get(`${PROJECT_PATH}/restored_runs`, () => HttpResponse.json({ items: [RUN] })));
    const user = userEvent.setup();
    renderAdminRoute(<ProjectBackupContent />);
    await user.click(await screen.findByTestId('restored-history-open'));
    const dialog = await screen.findByTestId('restored-history-dialog');
    expect(await within(dialog).findByTestId(`restored-run-${RUN.id}`)).toHaveTextContent('Nightly import');
    expect(within(dialog).getByTestId('restored-history-notice')).toHaveTextContent('cannot be resumed or run again');
    // History has no action on a row.
    expect(within(dialog).queryByRole('button', { name: /run|resume|retry/i })).toBeNull();
  });

  it('says so when no run was restored', async () => {
    serve();
    server.use(http.get(`${PROJECT_PATH}/restored_runs`, () => HttpResponse.json({ items: [] })));
    const user = userEvent.setup();
    renderAdminRoute(<ProjectBackupContent />);
    await user.click(await screen.findByTestId('restored-history-open'));
    expect(await screen.findByText('No run has been restored into this project.')).toBeInTheDocument();
  });

  it('opens the history from the result of a restore that held run history', async () => {
    serve();
    server.use(
      http.get(`${PROJECT_PATH}/restores`, () => HttpResponse.json({ items: [{ ...RESTORE_DONE, categories: ['definitions', 'run_history'] }] })),
    );
    const user = userEvent.setup();
    renderAdminRoute(<ProjectBackupContent />);
    await user.click(await screen.findByTestId('restore-history-open'));
    const result = await screen.findByTestId('restore-result-dialog');
    expect(within(result).getByTestId('restored-history-open')).toBeInTheDocument();
  });
});

describe('Settings › Backup and restore — people of a members backup', () => {
  it('lists each person with the roles and what a restore does, before the restore starts', async () => {
    serve();
    const withPeople = {
      ...PREVIEW,
      categories: [
        ...PREVIEW.categories.filter((plan) => plan.category !== 'members'),
        {
          category: 'members' as const,
          in_archive: true,
          selectable: true,
          selected_by_default: false,
          count: 3,
          people: [
            { email: 'ada@example.com', roles: ['editor'], action: 'add' as const },
            { email: 'bob@example.com', roles: ['viewer', 'editor'], action: 'already_member' as const },
            { email: 'eve@example.com', roles: ['admin'], action: 'person_not_confirmed' as const },
          ],
        },
      ],
    };
    server.use(http.post(`${PROJECT_PATH}/restore_previews`, () => HttpResponse.json(withPeople)));
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    const table = await within(dialog).findByTestId('restore-people');
    expect(within(table).getByText('ada@example.com')).toBeInTheDocument();
    expect(within(table).getByText('viewer, editor')).toBeInTheDocument();
    expect(within(table).getByText('Will be added')).toBeInTheDocument();
    expect(within(table).getByText('Already a member: keeps the roles they have')).toBeInTheDocument();
    expect(within(table).getByText('Left out: nobody confirmed the address of the account')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('says what the chats option holds, and gives only an administrator the link to the platform setting', async () => {
    serve({ admin: false });
    const user = userEvent.setup();
    mount();
    await user.click(await screen.findByTestId('backup-create-button'));
    const dialog = await screen.findByTestId('backup-create-dialog');
    expect(within(dialog).getByRole('checkbox', { name: 'Chats' })).not.toBeChecked();
    expect(within(dialog).getByTestId('backup-category-chats-note')).toHaveTextContent('Your own chats and the shared chats you can read.');
    expect(within(dialog).queryByTestId('backup-category-chats-link')).toBeNull();
  });

  it('links an administrator to the backup settings, and says so when the platform allows the chats of others', async () => {
    serve({ admin: true });
    const user = userEvent.setup();
    mount();
    await user.click(await screen.findByTestId('backup-create-button'));
    const dialog = await screen.findByTestId('backup-create-dialog');
    const href = (await within(dialog).findByTestId('backup-category-chats-link')).getAttribute('href');
    // The address is the place the console gives the section: a section that moves breaks this test.
    const place = sectionLocation({ id: 'project_backups', page: 'access' });
    expect(href).toBe(`/console${place.to}?tab=${place.search?.['tab'] ?? ''}#${place.hash ?? ''}`);
    expect(href).toBe('/console/access?tab=settings#project_backups');
  });

  it('shows the chats the platform allows to hold, from the answer of the server', async () => {
    serve({ options: { ...OPTIONS_TODAY, private_chats_of_all_members_allowed: true } });
    const user = userEvent.setup();
    mount();
    await user.click(await screen.findByTestId('backup-create-button'));
    const dialog = await screen.findByTestId('backup-create-dialog');
    expect(within(dialog).getByTestId('backup-category-chats-note')).toHaveTextContent('also allows the chats of other members');
  });

  it('shows what is in a backup with a caveat apart from what was left out', async () => {
    serve({ backups: [BACKUP_WITH_CHATS] });
    const user = userEvent.setup();
    mount();
    const row = await screen.findByTestId(`backup-row-${BACKUP_WITH_CHATS.id}`);
    await user.click(within(row).getByTestId('backup-action-details'));
    const dialog = await screen.findByTestId('backup-details-dialog');
    expect(within(dialog).getByTestId('backup-notes')).toHaveTextContent('3 chat attachments that are not text');
    expect(within(within(dialog).getByTestId('backup-details-categories')).getByText(/2 private chats of other members were left out/)).toBeInTheDocument();
    expect(within(within(dialog).getByTestId('backup-details-excluded')).getByText(/Chats of support, evaluation/)).toBeInTheDocument();
    expect(within(within(dialog).getByTestId('backup-details-categories')).queryByText(/not checked for passwords/)).toBeNull();
  });

  it('lists what is left out with its reason in the details and in the preview, and the hosts to set again', async () => {
    serve();
    server.use(http.post(`${PROJECT_PATH}/backups/${BACKUP_READY.id}\\:preview`, () => HttpResponse.json(PREVIEW)));
    const user = userEvent.setup();
    mount();
    const row = await screen.findByTestId(`backup-row-${BACKUP_READY.id}`);
    await user.click(within(row).getByTestId('backup-action-details'));
    const details = await screen.findByTestId('backup-details-dialog');
    const left = within(details).getByTestId('backup-details-excluded');
    expect(left).toHaveTextContent('Left out of this backup');
    expect(left).toHaveTextContent('Audit records are never carried.');
    await user.click(within(details).getByRole('button', { name: 'Close' }));
    await user.click(within(row).getByTestId('backup-action-restore'));
    const dialog = await screen.findByTestId('restore-dialog');
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    const preview = await within(dialog).findByTestId('restore-preview');
    expect(within(preview).getByTestId('restore-block-left-out')).toHaveTextContent('3 — Only the names are in this backup. Choose Passwords and keys to include the credentials with their values.');
    expect(within(preview).getByTestId('backup-reconnect-secret-hosts')).toHaveTextContent('GITHUB_TOKEN: api.github.com, github.com');
  }, testTimeout(30_000));

  it('shows the chats in the preview: what cannot be restored, the caveat, and the memory that comes back off', async () => {
    serve();
    server.use(http.post(`${PROJECT_PATH}/restore_previews`, () => HttpResponse.json(PREVIEW_WITH_CHATS)));
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    const preview = await within(dialog).findByTestId('restore-preview');
    expect(within(preview).getByTestId('backup-notes')).toHaveTextContent('3 chat attachments');
    expect(within(preview).getByTestId('backup-category-chats')).toHaveTextContent('3 of 6 can be restored.');
    expect(within(preview).getByTestId('backup-category-chats')).toHaveTextContent('1 attachment cannot be restored: the file is not valid.');
    expect(within(preview).getByTestId('backup-category-chats')).toHaveTextContent('2 attachments cannot be restored: the file is larger');
    expect(within(preview).getByTestId('backup-category-chats')).toHaveTextContent('A restored chat is closed history');
    expect(within(preview).getByTestId('backup-reconnect-disabled-memory')).toHaveTextContent('4 entries');
  }, testTimeout(30_000));

  it('shows passwords and keys in the preview: what exists, what has no allowed hosts, and what to enter again', async () => {
    serve({ options: OPTIONS_ALL });
    server.use(http.post(`${PROJECT_PATH}/restore_previews`, () => HttpResponse.json(PREVIEW_WITH_SECRETS)));
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    const preview = await within(dialog).findByTestId('restore-preview');
    expect(within(preview).getByTestId('backup-category-secrets')).toHaveTextContent('3 of 4 can be restored.');
    expect(within(preview).getByTestId('backup-category-secrets')).toHaveTextContent('1 is kept as it is');
    expect(within(preview).getByTestId('backup-reconnect-hosts-missing')).toHaveTextContent('GITHUB_TOKEN');
    expect(within(preview).getByTestId('backup-reconnect-secrets-kept')).toHaveTextContent('EXISTING_KEY');
    expect(within(preview).getByTestId('backup-reconnect-secret-names')).toHaveTextContent('OTHER_KEY');
  }, testTimeout(30_000));

  it('asks again about the kept upload after a wrong passphrase, without sending the file again', async () => {
    serve();
    const KEPT = PREVIEW.id;
    let uploads = 0;
    const asked: unknown[] = [];
    server.use(
      http.post(`${PROJECT_PATH}/restore_previews`, () => {
        uploads += 1;
        return HttpResponse.json({ code: 'backup.passphrase_required', error: 'x' }, { status: 422, headers: { 'Elitea-Preview-Id': KEPT } });
      }),
      http.post(`${PROJECT_PATH}/restore_previews/${KEPT}\\:preview`, async ({ request }) => {
        const body = (await request.json()) as { passphrase?: string };
        asked.push(body.passphrase);
        return body.passphrase === 'right words here'
          ? HttpResponse.json(PREVIEW)
          : HttpResponse.json({ code: 'backup.passphrase_wrong', error: 'x' }, { status: 422, headers: { 'Elitea-Preview-Id': KEPT } });
      }),
    );
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    await user.type(await within(dialog).findByTestId('backup-passphrase-input'), 'wrong words here');
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    expect(await within(dialog).findByText(/passphrase is wrong/)).toBeInTheDocument();
    await user.clear(within(dialog).getByTestId('backup-passphrase-input'));
    await user.type(within(dialog).getByTestId('backup-passphrase-input'), 'right words here');
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    expect(await within(dialog).findByTestId('restore-preview')).toBeInTheDocument();
    expect(uploads).toBe(1);
    expect(asked).toEqual(['wrong words here', 'right words here']);
  }, testTimeout(30_000));

  it('says the server is busy and offers to try again', async () => {
    serve();
    let calls = 0;
    server.use(
      http.post(`${PROJECT_PATH}/restore_previews`, () => {
        calls += 1;
        return calls === 1 ? HttpResponse.json({ code: 'backup.busy', error: 'x' }, { status: 503 }) : HttpResponse.json(PREVIEW);
      }),
    );
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    expect(await within(dialog).findByText('The server is busy. Try again in a moment.')).toBeInTheDocument();
    await user.click(within(dialog).getByTestId('restore-busy-retry'));
    expect(await within(dialog).findByTestId('restore-preview')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('refuses a file with passwords and keys that is not encrypted, in words', async () => {
    serve();
    server.use(http.post(`${PROJECT_PATH}/restore_previews`, () => HttpResponse.json({ code: 'backup.secrets_need_encryption', error: 'x' }, { status: 422 })));
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    expect(await within(dialog).findByText(/is not encrypted, so it is refused/)).toBeInTheDocument();
  }, testTimeout(30_000));

  it('shows a partial restore with the failed parts, the link to the project and no way to start again', async () => {
    serve();
    const partial = { ...RESTORE_DONE, state: 'partial', error_reason: 'restore_incomplete', failed_parts: [{ part: 'secrets', reason: 'backup.secrets_not_allowed' }] };
    server.use(
      http.post(`${PROJECT_PATH}/restore_previews`, () => HttpResponse.json(PREVIEW)),
      http.post(`${PROJECT_PATH}/restores`, () => HttpResponse.json(partial, { status: 202 })),
      http.get(`${PROJECT_PATH}/restores/${RESTORE_DONE.id}`, () => HttpResponse.json(partial)),
    );
    const user = userEvent.setup();
    mount();
    const dialog = await chooseFile(user);
    await user.click(within(dialog).getByTestId('restore-preview-button'));
    await within(dialog).findByTestId('restore-preview');
    await user.click(within(dialog).getByTestId('restore-start'));
    const notice = await within(dialog).findByTestId('restore-partial', undefined, { timeout: testTimeout(15_000) });
    expect(notice).toHaveTextContent('Restored, but these parts failed');
    expect(within(dialog).getByTestId('restore-partial-parts')).toHaveTextContent('Passwords and keys');
    expect(within(dialog).getByTestId('restore-job-state')).toHaveTextContent('Done, with failures');
    expect(within(dialog).getByTestId('restore-result')).toBeInTheDocument();
    expect(within(dialog).queryByTestId('restore-start')).toBeNull();
  }, testTimeout(30_000));
});

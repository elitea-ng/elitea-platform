/** Answers of the backup routes, shared by the tests and the stories (issue 3920). */
import type {
  BackupCategoryOption,
  ProjectBackupOptionsOutput,
  ProjectBackupOutput,
  ProjectRestoreOutput,
  RestorePreviewOutput,
} from '@/shared/api/generated/model';
import { guid } from '@/test/guid';

export const PROJECT_ID = guid(7);
export const NEW_PROJECT_ID = guid(8);
const PERSON = guid(21);

const option = (category: BackupCategoryOption['category'], rest: Partial<BackupCategoryOption> = {}): BackupCategoryOption => ({
  category,
  available: true,
  selected_by_default: false,
  requires_passphrase: false,
  ...rest,
});

/** What the server of today offers: steps A and B are built, the rest answer `not_yet_available`, passwords need a setting. */
export const OPTIONS_TODAY: ProjectBackupOptionsOutput = {
  categories: [
    option('definitions', { selected_by_default: true }),
    option('agent_memory', { selected_by_default: true }),
    option('chats', { recommend_passphrase: true }),
    option('members', { available: false, unavailable_reason: 'not_yet_available', recommend_passphrase: true }),
    option('run_history', { available: false, unavailable_reason: 'not_yet_available', recommend_passphrase: true }),
    option('secrets', { available: false, unavailable_reason: 'setting_off', requires_passphrase: true }),
  ],
  passphrase: { min_length: 14, cannot_be_recovered: true },
  private_chats_of_all_members_allowed: false,
  limits: { max_archive_bytes: 5_000_000_000, max_kept: 10, keep_days: 7 },
};

/** Every category on offer: the end state, with the platform settings on. */
export const OPTIONS_ALL: ProjectBackupOptionsOutput = {
  ...OPTIONS_TODAY,
  categories: OPTIONS_TODAY.categories.map((entry) => ({
    ...entry,
    available: true,
    unavailable_reason: null,
    selected_by_default: entry.category === 'definitions' || entry.category === 'agent_memory',
  })),
};

export const BACKUP_READY: ProjectBackupOutput = {
  id: guid(101),
  state: 'ready',
  created_by: PERSON,
  created_by_name: 'Anna Admin',
  created_at: '2026-12-27T09:00:00Z',
  finished_at: '2026-12-27T09:01:00Z',
  expires_at: '2027-01-03T09:00:00Z',
  size_bytes: 12_400_000,
  sha256: 'ab'.repeat(32),
  encrypted: false,
  schema: 'elitea.project-backup/v1',
  categories: [
    { category: 'definitions', included: true, count: 42 },
    { category: 'agent_memory', included: true, count: 7 },
    { category: 'chats', included: false, count: 0 },
  ],
  excluded: [{ type: 'audit_events', count: 1200, reason: 'Audit records are never carried.' }],
  withheld_text: [{ object_type: 'agent', object_name: 'Support agent', field: 'instructions' }],
  credential_slots: 3,
  reconnect: { toolkit_fields: [{ toolkit: 'GitHub', field: 'token' }], secret_names: ['GITHUB_TOKEN'] },
};

/** A backup with chats: the note that the attachments are not checked, and what was left out. */
export const BACKUP_WITH_CHATS: ProjectBackupOutput = {
  ...BACKUP_READY,
  id: guid(103),
  categories: [
    { category: 'definitions', included: true, count: 42 },
    { category: 'chats', included: true, count: 6, left_out_count: 2, left_out_reason: 'private_chats_of_others' },
  ],
  excluded: [{ type: 'chats_other_sources', count: 4 }],
  notes: [{ type: 'chat_attachments_not_scanned', count: 3 }],
};

export const BACKUP_RUNNING: ProjectBackupOutput = {
  id: guid(102),
  state: 'running',
  created_by: PERSON,
  created_at: '2026-12-27T10:00:00Z',
  encrypted: true,
  categories: [],
  progress: { done: 30, total: 60 },
};

export const BACKUP_FAILED: ProjectBackupOutput = {
  id: guid(103),
  state: 'failed',
  created_by: PERSON,
  created_at: '2026-12-26T10:00:00Z',
  encrypted: false,
  categories: [],
  error_reason: 'backup.scan_failed',
};

export const PREVIEW: RestorePreviewOutput = {
  id: guid(201),
  expires_at: '2027-01-03T09:00:00Z',
  source: { schema: 'elitea.project-backup/v1', created_at: '2026-12-27T09:00:00Z', encrypted: false },
  categories: [
    { category: 'definitions', in_archive: true, selectable: true, selected_by_default: true, count: 42, restorable_count: 42 },
    {
      category: 'agent_memory',
      in_archive: true,
      selectable: true,
      selected_by_default: true,
      count: 7,
      restorable_count: 5,
      cannot_restore: [{ reason: 'retention_would_remove', count: 2 }],
    },
    { category: 'chats', in_archive: false, selectable: false, selected_by_default: false, count: 0, unavailable_reason: 'not_in_archive' },
  ],
  objects: [
    { type: 'agent', create: 10, rename: 2, skip: 0 },
    { type: 'toolkit', create: 4, rename: 0, skip: 1 },
  ],
  left_out: [{ type: 'configuration', count: 3, reason: 'Saved credentials hold keys, so a backup never carries them.' }],
  clashes: [{ type: 'agent', name: 'Support agent', new_name: 'Support agent (restored)' }],
  withheld_text: [{ object_type: 'agent', object_name: 'Support agent', field: 'instructions' }],
  reconnect: {
    toolkit_fields: [{ toolkit: 'GitHub', field: 'token' }],
    configurations: [{ title: 'Company OpenAI', type: 'open_ai' }],
    secret_hosts: [{ name: 'GITHUB_TOKEN', hosts: ['api.github.com', 'github.com'] }],
    switched_off: { schedules: 2, webhooks: 1 },
  },
  warnings: [],
  targets: { new_project_allowed: true, this_project_allowed: true },
};

/** A preview of a file with chats: some cannot be restored, the attachments are not checked, personal memory comes back switched off. */
export const PREVIEW_WITH_CHATS: RestorePreviewOutput = {
  ...PREVIEW,
  id: guid(202),
  categories: [
    PREVIEW.categories[0] as RestorePreviewOutput['categories'][number],
    {
      category: 'chats',
      in_archive: true,
      selectable: true,
      selected_by_default: true,
      count: 6,
      restorable_count: 3,
      cannot_restore: [
        { reason: 'attachment_not_valid', count: 1 },
        { reason: 'attachment_too_large', count: 2 },
      ],
    },
  ],
  objects: [...PREVIEW.objects, { type: 'chat', create: 3, rename: 0, skip: 3 }, { type: 'personal_memory', create: 4, rename: 0, skip: 0 }],
  notes: [{ type: 'chat_attachments_not_scanned', count: 3 }],
  reconnect: { ...PREVIEW.reconnect, disabled_memory: 4 },
};

/** A preview of a file with passwords and keys: some secrets exist already, some came without allowed hosts. */
export const PREVIEW_WITH_SECRETS: RestorePreviewOutput = {
  ...PREVIEW,
  id: guid(203),
  source: { ...PREVIEW.source, encrypted: true },
  categories: [
    PREVIEW.categories[0] as RestorePreviewOutput['categories'][number],
    {
      category: 'secrets',
      in_archive: true,
      selectable: true,
      selected_by_default: true,
      count: 4,
      restorable_count: 3,
      cannot_restore: [{ reason: 'secret_exists', count: 1 }],
    },
  ],
  objects: [...PREVIEW.objects, { type: 'secret', create: 3, rename: 0, skip: 1 }],
  reconnect: { ...PREVIEW.reconnect, secrets_kept: ['EXISTING_KEY'], hosts_missing: ['GITHUB_TOKEN'], secret_names: ['OTHER_KEY'] },
};

export const RESTORE_RUNNING: ProjectRestoreOutput = {
  id: guid(301),
  state: 'running',
  created_by: PERSON,
  created_at: '2026-12-27T11:00:00Z',
  target: { mode: 'new_project', name: 'Copy', project_id: NEW_PROJECT_ID },
  categories: ['definitions'],
  source: { kind: 'backup', created_at: '2026-12-27T09:00:00Z', backup_id: guid(41) },
  progress: { done: 1, total: 4 },
};

export const RESTORE_DONE: ProjectRestoreOutput = {
  ...RESTORE_RUNNING,
  state: 'succeeded',
  finished_at: '2026-12-27T11:01:00Z',
  objects: PREVIEW.objects,
  reconnect: { ...PREVIEW.reconnect, pending_memory: 3 },
  pending_memory_agents: [{ id: '11', name: 'Support agent', count: 3 }],
  not_chosen: [{ category: 'secrets', count: 3 }],
  progress: { done: 4, total: 4 },
};

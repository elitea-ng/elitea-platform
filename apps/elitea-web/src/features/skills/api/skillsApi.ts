import type { SkillNameMatch } from '@/shared/api/generated/model';
import { eliteaFetch } from '@/shared/api/generated/mutator';
import { checkSkillNames } from '@/shared/api/generated/skills/skills';
import { unwrapList } from '@/shared/api/unwrap';

import type {
  SkillDraft,
  SkillImportRequest,
  SkillImportResponse,
  SkillListPage,
  SkillPackageFile,
  SkillRecord,
  SkillWriteInput,
} from '../model/types';
import type { VersionId } from '@elitea/client-core/ids';

interface Envelope<T> {
  readonly data: T;
  readonly headers?: Headers;
}

async function fetchData<T>(url: string, options?: RequestInit): Promise<T> {
  const envelope = await eliteaFetch<Envelope<T>>(url, options);
  return envelope.data;
}

function jsonOptions(method: 'POST' | 'PUT' | 'PATCH', body: unknown): RequestInit {
  return {
    method,
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  };
}

function encodeSkillFilePath(filePath: string): string {
  const cleaned = filePath.trim().replace(/^\.\//, '');
  const segments = cleaned.split('/');
  if (segments.length < 2 || segments.some((seg) => seg === '' || seg === '.' || seg === '..')) {
    throw new Error('Invalid skill package file path.');
  }
  return segments.map(encodeURIComponent).join('/');
}

function parseFilenameFromDisposition(header: string | null | undefined, fallback: string): string {
  if (!header) return fallback;
  const star = /filename\*\s*=\s*UTF-8''([^;]+)/i.exec(header);
  if (star?.[1]) {
    try {
      return decodeURIComponent(star[1].trim());
    } catch {
      return fallback;
    }
  }
  const plain = /filename\s*=\s*"?([^";]+)"?/i.exec(header);
  if (plain?.[1]) return plain[1].trim();
  return fallback;
}

export interface ListSkillsOptions {
  readonly page?: number;
  readonly pageSize?: number;
  readonly query?: string;
  readonly sortBy?: string;
  readonly sortOrder?: 'asc' | 'desc';
}

function buildListParams(options: ListSkillsOptions): URLSearchParams {
  const params = new URLSearchParams();
  params.set('page', String(options.page ?? 1));
  params.set('page_size', String(options.pageSize ?? 20));
  if (options.query?.trim()) params.set('query', options.query.trim());
  if (options.sortBy) params.set('sort_by', options.sortBy);
  if (options.sortOrder) params.set('sort_order', options.sortOrder);
  return params;
}

interface SkillListWire {
  readonly total?: number;
  readonly page?: number;
  readonly page_size?: number;
  readonly total_pages?: number;
}

function normaliseSkillList(wire: SkillListWire, options: ListSkillsOptions): SkillListPage {
  // The items/rows/bare-array fan-out is the one thing every list endpoint in
  // this API disagrees about; it belongs in the shared helper, not re-derived
  // here (R-A6, #132). Only the pagination metadata is this module's own.
  const items = unwrapList<SkillRecord>(wire, 'listSkills');
  const pageSize = wire.page_size ?? options.pageSize ?? 20;
  const total = wire.total ?? items.length;
  return {
    items,
    total,
    page: wire.page ?? options.page ?? 1,
    pageSize,
    totalPages: wire.total_pages ?? Math.ceil(total / pageSize),
  };
}

export async function fetchSkills(projectId: string, options: ListSkillsOptions = {}): Promise<SkillListPage> {
  const params = buildListParams(options);
  const wire = await fetchData<SkillListWire>(
    `/elitea_core/skills/prompt_lib/${projectId}?${params.toString()}`,
  );
  return normaliseSkillList(wire, options);
}

export function fetchSkill(projectId: string, skillId: string, versionId?: string): Promise<SkillRecord> {
  const suffix = versionId ? `/${versionId}` : '';
  return fetchData<SkillRecord>(`/elitea_core/skill/prompt_lib/${projectId}/${skillId}${suffix}`);
}

export function createSkill(projectId: string, input: SkillWriteInput): Promise<SkillRecord> {
  return fetchData<SkillRecord>(
    `/elitea_core/skills/prompt_lib/${projectId}`,
    jsonOptions('POST', {
      name: input.name.trim(),
      description: input.description.trim(),
      versions: [
        {
          name: 'base',
          instructions: input.instructions,
          tags: input.tags,
          ...(input.frontmatter_json !== undefined ? { frontmatter_json: input.frontmatter_json } : {}),
          ...(input.run_settings !== undefined ? { run_settings: input.run_settings } : {}),
        },
      ],
    }),
  );
}

export function updateSkill(
  projectId: string,
  skillId: string,
  input: SkillWriteInput,
  versionId?: string,
): Promise<SkillRecord> {
  const suffix = versionId ? `/${versionId}` : '';
  return fetchData<SkillRecord>(
    `/elitea_core/skill/prompt_lib/${projectId}/${skillId}${suffix}`,
    jsonOptions('PUT', {
      name: input.name.trim(),
      description: input.description.trim(),
      instructions: input.instructions,
      tags: input.tags,
      ...(input.frontmatter_json !== undefined ? { frontmatter_json: input.frontmatter_json } : {}),
      ...(input.run_settings !== undefined ? { run_settings: input.run_settings } : {}),
    }),
  );
}

export function createSkillVersion(
  projectId: string,
  skillId: string,
  input: Pick<SkillWriteInput, 'instructions' | 'tags' | 'frontmatter_json' | 'run_settings'> & {
    readonly name: string;
    /** The version the new one starts from: it keeps that version's package files (#4389). */
    readonly source_version_id?: string;
  },
): Promise<SkillRecord> {
  return fetchData<SkillRecord>(
    `/elitea_core/skill/prompt_lib/${projectId}/${skillId}`,
    jsonOptions('POST', input),
  );
}

export async function deleteSkill(
  projectId: string,
  skillId: string,
  versionId?: string,
): Promise<void> {
  const suffix = versionId ? `/${versionId}` : '';
  await fetchData<unknown>(`/elitea_core/skill/prompt_lib/${projectId}/${skillId}${suffix}`, {
    method: 'DELETE',
  });
}

export function setDefaultSkillVersion(
  projectId: string,
  skillId: string,
  versionId: VersionId,
): Promise<SkillRecord> {
  return fetchData<SkillRecord>(
    `/elitea_core/skill_default_version/prompt_lib/${projectId}/${skillId}`,
    jsonOptions('PATCH', { version_id: versionId }),
  );
}

export function restoreSkillVersion(
  projectId: string,
  skillId: string,
  versionId: VersionId,
): Promise<SkillRecord> {
  return fetchData<SkillRecord>(
    `/elitea_core/skill_version_restore/prompt_lib/${projectId}/${skillId}/${versionId}`,
    { method: 'POST' },
  );
}

export function deleteSkillVersion(
  projectId: string,
  skillId: string,
  versionId: string,
): Promise<void> {
  return deleteSkill(projectId, skillId, versionId);
}

export function generateSkillDraft(projectId: string, description: string): Promise<SkillDraft> {
  return fetchData<SkillDraft>(
    `/elitea_core/generate_skill_draft/prompt_lib/${projectId}`,
    jsonOptions('POST', { user_description: description }),
  );
}

export function importSkill(projectId: string, request: SkillImportRequest): Promise<SkillImportResponse> {
  const body = new FormData();
  body.append('file', request.file);
  // The web always names its choice (`ask` when the person made none), so a name that is taken is a question, never a silent reuse (#4508).
  body.append('on_conflict', request.onConflict);
  if (request.targetId !== undefined) body.append('target_id', request.targetId);
  if (request.expectedBase !== undefined) body.append('expected_base', request.expectedBase);
  if (request.expectedBases !== undefined && Object.keys(request.expectedBases).length > 0) {
    body.append('expected_bases', JSON.stringify(request.expectedBases));
  }
  return fetchData<SkillImportResponse>(
    `/elitea_core/skill_import/prompt_lib/${projectId}`,
    { method: 'POST', body },
  );
}

/** What the name check answered: every skill that holds one of the names, and the duplicate name each would get. */
export interface SkillNameCheck {
  readonly matches: readonly SkillNameMatch[];
  /** The checked name -> the first free duplicate name. */
  readonly suggestedNames: Readonly<Record<string, string>>;
}

/** Asks which skills of the project already carry these names; nothing is written. Aborts with `signal`. */
export async function checkSkillNameMatches(
  projectId: string,
  names: readonly string[],
  signal?: AbortSignal,
): Promise<SkillNameCheck> {
  const answer = await checkSkillNames(projectId, { names: [...names] }, signal === undefined ? undefined : { signal });
  if (answer.status !== 200) throw new Error('The name check was refused.');
  return {
    matches: answer.data.matches,
    suggestedNames: Object.fromEntries(answer.data.suggested_names.map((entry) => [entry.name, entry.suggested_name])),
  };
}

export async function exportSkill(
  projectId: string,
  skillId: string,
  versionId?: string,
): Promise<string> {
  const suffix = versionId ? `/${versionId}` : '';
  return fetchData<string>(`/elitea_core/skill_export/prompt_lib/${projectId}/${skillId}${suffix}`);
}

export interface ExportedSkillPackage {
  readonly blob: Blob;
  readonly filename: string;
  readonly contentType: string;
}

export async function exportSkillPackage(
  projectId: string,
  skillId: string,
  versionId?: string,
  fallbackStem = 'skill',
): Promise<ExportedSkillPackage> {
  const suffix = versionId ? `/${versionId}` : '';
  const envelope = await eliteaFetch<Envelope<ArrayBuffer>>(
    `/elitea_core/skill_export/prompt_lib/${projectId}/${skillId}${suffix}`,
    { method: 'GET' },
    { binary: true },
  );
  const contentType = envelope.headers?.get('content-type') ?? 'text/markdown';
  const isZip = contentType.includes('zip');
  const fallback = `${fallbackStem || 'skill'}${isZip ? '.zip' : '.md'}`;
  const filename = parseFilenameFromDisposition(envelope.headers?.get('content-disposition'), fallback);
  return {
    blob: new Blob([envelope.data], { type: contentType }),
    filename,
    contentType,
  };
}

export async function listSkillFiles(
  projectId: string,
  skillId: string,
  versionId: string,
): Promise<readonly SkillPackageFile[]> {
  const data = await fetchData<{ readonly files?: readonly SkillPackageFile[] }>(
    `/elitea_core/skill_files/prompt_lib/${projectId}/${skillId}/${versionId}`,
  );
  return data.files ?? [];
}

export async function getSkillFile(
  projectId: string,
  skillId: string,
  versionId: string,
  filePath: string,
): Promise<{ readonly data: ArrayBuffer; readonly contentType: string }> {
  const encoded = encodeSkillFilePath(filePath);
  const envelope = await eliteaFetch<Envelope<ArrayBuffer>>(
    `/elitea_core/skill_file/prompt_lib/${projectId}/${skillId}/${versionId}/${encoded}`,
    { method: 'GET' },
    { binary: true },
  );
  return {
    data: envelope.data,
    contentType: envelope.headers?.get('content-type') ?? 'application/octet-stream',
  };
}

export function putSkillFile(
  projectId: string,
  skillId: string,
  versionId: string,
  filePath: string,
  payload: File | string,
): Promise<SkillPackageFile> {
  const encoded = encodeSkillFilePath(filePath);
  const url = `/elitea_core/skill_file/prompt_lib/${projectId}/${skillId}/${versionId}/${encoded}`;
  if (typeof payload === 'string') {
    return fetchData<SkillPackageFile>(url, jsonOptions('PUT', { content: payload }));
  }
  const body = new FormData();
  body.append('file', payload);
  return fetchData<SkillPackageFile>(url, { method: 'PUT', body });
}

export function renameSkillFile(
  projectId: string,
  skillId: string,
  versionId: string,
  oldPath: string,
  newPath: string,
): Promise<SkillPackageFile> {
  const encoded = encodeSkillFilePath(oldPath);
  return fetchData<SkillPackageFile>(
    `/elitea_core/skill_file/prompt_lib/${projectId}/${skillId}/${versionId}/${encoded}`,
    jsonOptions('PATCH', { new_path: newPath }),
  );
}

export async function deleteSkillFile(
  projectId: string,
  skillId: string,
  versionId: string,
  filePath: string,
): Promise<void> {
  const encoded = encodeSkillFilePath(filePath);
  await fetchData<unknown>(
    `/elitea_core/skill_file/prompt_lib/${projectId}/${skillId}/${versionId}/${encoded}`,
    { method: 'DELETE' },
  );
}

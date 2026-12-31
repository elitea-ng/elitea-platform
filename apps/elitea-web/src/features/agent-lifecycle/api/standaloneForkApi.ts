import { eliteaFetch } from '@/shared/api/generated/mutator';
import { exportSkillFork, exportSkillVersionFork } from '@/shared/api/generated/skills/skills';

import type { EntityExportDocument } from './lifecycleApi';

/**
 * The fork documents of ONE skill and ONE toolkit: a document with no agent in
 * it (`applications: []`), which the fork route writes into the target project
 * like any other. `eliteaFetch` resolves the envelope `{data, status}`, so every
 * read here goes through `.data`.
 */

function body<T>(envelope: unknown): T {
  return (envelope as { readonly data: T }).data;
}

/** A copy of one skill needs a key of its own, so that it never meets the row of an earlier copy or of the source (#4957). */
function newImportUuid(): string {
  return crypto.randomUUID();
}

/**
 * Reads one skill as a fork document: `{skills: [payload]}`, the payload of
 * `skill_export_fork`, with no agent. The version is the one the page shows;
 * without one the server takes the default version. The server builds the copy
 * from the text, the tags, the front matter and the run settings; package
 * files are not in it.
 *
 * The payload's `import_uuid` is the same for every read of the same skill, and
 * the server writes over the row of the project that holds it. A read here
 * gives the entry a new key, so a second fork makes a second skill and never
 * changes an earlier copy.
 */
export async function fetchSkillForkDocument(projectId: string, skillId: string, versionId?: string): Promise<EntityExportDocument> {
  const envelope =
    versionId === undefined || versionId === ''
      ? await exportSkillFork(projectId, skillId)
      : await exportSkillVersionFork(projectId, skillId, versionId);
  const document = body<EntityExportDocument>(envelope);
  const skills = (document.skills ?? []).map((entry) => ({ ...(entry as Record<string, unknown>), import_uuid: newImportUuid() }));
  return { applications: [], skills };
}

/**
 * Reads one toolkit as a fork document: `{toolkits: [entry]}`, with no agent.
 * The export route answers without the credentials, and the fork route drops
 * them again before it writes; the entry carries only what a copy needs: the
 * name, the type, the description and the settings. The ids, the variables and
 * the meta of the source stay behind.
 */
export async function fetchToolkitForkDocument(projectId: string, toolkitId: string): Promise<EntityExportDocument> {
  const envelope = await eliteaFetch<{ readonly data: Record<string, unknown> }>(
    `/elitea_core/export_toolkit/prompt_lib/${encodeURIComponent(projectId)}/${encodeURIComponent(toolkitId)}?fork=true`,
    { method: 'GET' },
  );
  const source = body<Record<string, unknown>>(envelope);
  const entry = {
    name: source['name'],
    type: source['type'],
    description: source['description'],
    ...(source['settings'] === undefined ? {} : { settings: source['settings'] }),
  };
  return { applications: [], toolkits: [entry] };
}

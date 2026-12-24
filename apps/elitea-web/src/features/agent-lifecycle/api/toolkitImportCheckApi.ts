import { checkToolkitImport } from '@/shared/api/generated/applications/applications';
import type { ToolkitImportCheckItem, ToolkitImportCheckResult } from '@/shared/api/generated/model';

/**
 * Asks which toolkits of the project an import could use instead of creating
 * new ones (#4509). A read: nothing is written. The items carry type, name,
 * the identifying settings that are not secrets and the tool names, never a
 * secret. Aborts with `signal`.
 */
export async function checkToolkitImports(
  projectId: string,
  toolkits: readonly ToolkitImportCheckItem[],
  signal?: AbortSignal,
): Promise<readonly ToolkitImportCheckResult[]> {
  const answer = await checkToolkitImport(projectId, { toolkits: [...toolkits] }, signal === undefined ? undefined : { signal });
  if (answer.status !== 200) throw new Error('The toolkit check was refused.');
  return answer.data.results;
}

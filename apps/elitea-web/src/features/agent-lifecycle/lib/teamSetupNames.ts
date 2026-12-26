import type { TeamImportSetupResult } from '@/shared/api/generated/model';

import type { EntityExportDocument } from '../api/lifecycleApi';

/** Agent names by application id and toolkit names by import uuid, so the result names what it speaks of. */
export function setupNames(document: EntityExportDocument, result: TeamImportSetupResult): { readonly agents: ReadonlyMap<string, string>; readonly toolkits: ReadonlyMap<string, string> } {
  const byUuid = new Map<string, string>();
  for (const entry of document.applications ?? []) byUuid.set(String((entry as Record<string, unknown>)['import_uuid']), String((entry as Record<string, unknown>)['name']));
  const agents = new Map<string, string>();
  for (const row of result.agents ?? []) agents.set(row.application_id, byUuid.get(row.import_uuid) ?? row.import_uuid);
  const toolkits = new Map<string, string>();
  for (const entry of document.toolkits ?? []) toolkits.set(String((entry as Record<string, unknown>)['import_uuid']), String((entry as Record<string, unknown>)['name']));
  return { agents, toolkits };
}

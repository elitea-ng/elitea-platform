import type { ToolkitTypeSchemaMap } from '@/entities/toolkit';

/**
 * The tools a toolkit TYPE offers on this deployment (issue 3468): the keys
 * of its `properties.selected_tools.args_schemas` in the type catalogue
 * (`GET /elitea_core/toolkits/prompt_lib/{projectId}`), which the Tools panel
 * already reads. The server removes every tool the guardrails block from that
 * node (`applyGuardrailsToCatalogue`). The legacy card compared against the
 * same list (`getSelectedTools(tool.type)`).
 *
 * `undefined` when the catalogue is not loaded or does not describe the type's
 * tools at all. An empty list is a real answer (every tool of the type is
 * blocked, or the type declares none); `toolkitAvailableTools` below decides
 * what that means for one toolkit.
 */
function toolkitTypeToolNames(
  schemas: ToolkitTypeSchemaMap | undefined,
  type: string | undefined,
): readonly string[] | undefined {
  if (schemas === undefined || type === undefined) return undefined;
  const schema = schemas[type] as { readonly properties?: { readonly selected_tools?: { readonly args_schemas?: unknown } } } | undefined;
  const argsSchemas = schema?.properties?.selected_tools?.args_schemas;
  if (argsSchemas === null || typeof argsSchemas !== 'object' || Array.isArray(argsSchemas)) return undefined;
  return Object.keys(argsSchemas);
}

/**
 * The list a toolkit card compares its chosen tools against (issue 3468):
 * the toolkit's OWN tools (`stored`, the toolkit's enabled tools) that the
 * type catalogue still offers.
 *
 * Only a tool the toolkit itself names and the catalogue left out reads as
 * unavailable: that is a tool the guardrails removed. A tool the catalogue
 * simply never listed (a type whose tools are discovered per instance) is not
 * flagged, so a working tool is never painted blocked. When EVERY stored tool
 * is gone the result is `[]`, a real list with nothing in it, and the card
 * flags them all; `undefined` means "nothing to compare, flag nothing".
 */
export function toolkitAvailableTools(
  schemas: ToolkitTypeSchemaMap | undefined,
  type: string | undefined,
  storedTools: readonly (string | { readonly value?: string | undefined; readonly name?: string | undefined })[] | undefined,
): readonly string[] | undefined {
  const offered = toolkitTypeToolNames(schemas, type);
  const stored = (storedTools ?? [])
    .map((item) => (typeof item === 'string' ? item : (item.value ?? item.name ?? '')))
    .filter((name) => name !== '');
  if (offered === undefined || stored.length === 0) return undefined;
  const offeredSet = new Set(offered);
  const removed = stored.filter((name) => !offeredSet.has(name));
  if (removed.length === 0) return undefined;
  return stored.filter((name) => offeredSet.has(name));
}

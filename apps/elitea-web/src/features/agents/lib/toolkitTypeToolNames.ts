import type { ToolkitTypeSchemaMap } from '@/entities/toolkit';

/**
 * The tools a toolkit TYPE offers on this deployment (issue 3468): the keys
 * of its `properties.selected_tools.args_schemas` in the type catalogue
 * (`GET /elitea_core/toolkits/prompt_lib/{projectId}`), which the Tools panel
 * already reads. The server removes every tool the guardrails block from that
 * node (`applyGuardrailsToCatalogue`), so a chosen tool missing from this list
 * is one the agent can no longer run. The legacy card compared against the
 * same list (`getSelectedTools(tool.type)`).
 *
 * `undefined` when the catalogue is not loaded or does not list the type (a
 * whole blocked type has its own banner), and an empty list when the type
 * declares no static tools (MCP, custom, OpenAPI): the card then flags nothing,
 * because there is nothing to compare against.
 */
export function toolkitTypeToolNames(
  schemas: ToolkitTypeSchemaMap | undefined,
  type: string | undefined,
): readonly string[] | undefined {
  if (schemas === undefined || type === undefined) return undefined;
  const schema = schemas[type] as { readonly properties?: { readonly selected_tools?: { readonly args_schemas?: unknown } } } | undefined;
  const argsSchemas = schema?.properties?.selected_tools?.args_schemas;
  if (argsSchemas === null || typeof argsSchemas !== 'object' || Array.isArray(argsSchemas)) return undefined;
  return Object.keys(argsSchemas);
}

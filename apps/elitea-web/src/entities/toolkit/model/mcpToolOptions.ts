/**
 * The tools of an MCP toolkit, each with the argument schema "Load Tools"
 * found for it.
 *
 * "Load Tools" (`pages/toolkits/lib/useMcpLoadTools.tsx`) writes the tool
 * NAMES to `settings.available_mcp_tools` and each tool's schema to
 * `settings.available_mcp_tool_schemas`, keyed by name. Older toolkits carry
 * `{ value, label?, args_schema }` objects in `available_mcp_tools` instead.
 * A reader that looks at `available_mcp_tools[].args_schema` alone finds no
 * schema for a toolkit loaded in this app: the Test pane drew no input fields
 * (#2124) and the pipeline editor saved an MCP node's mapping as `{}` (#3783).
 * Both read through this one function now.
 */

/** Written by `pages/toolkits/lib/useMcpLoadTools.tsx` (a page, which an entity cannot import, so the literal is repeated). */
const MCP_TOOL_SCHEMAS_KEY = 'available_mcp_tool_schemas';

export interface McpToolOptionOf<Schema> {
  readonly value?: string | undefined;
  readonly label?: string | undefined;
  readonly args_schema?: Schema | undefined;
}

/**
 * The schema map first, then any legacy object entries. `undefined` when the
 * settings hold neither: a names-only list has no schema to offer.
 */
export function mcpToolOptionsFromSettings<Schema = unknown>(
  settings: Readonly<Record<string, unknown>> | undefined,
): readonly McpToolOptionOf<Schema>[] | undefined {
  const legacy = settings?.['available_mcp_tools'];
  const fromObjects = Array.isArray(legacy)
    ? legacy.filter((entry): entry is McpToolOptionOf<Schema> => typeof entry === 'object' && entry !== null)
    : [];
  const schemas = settings?.[MCP_TOOL_SCHEMAS_KEY];
  const fromSchemas: McpToolOptionOf<Schema>[] =
    typeof schemas === 'object' && schemas !== null && !Array.isArray(schemas)
      ? Object.entries(schemas).map(([value, schema]) => ({ value, args_schema: schema as Schema }))
      : [];
  const merged = [...fromSchemas, ...fromObjects];
  return merged.length > 0 ? merged : undefined;
}

/**
 * The boolean and number defaults a toolkit type's settings schema declares,
 * keyed by setting (#3951).
 *
 * A new toolkit starts from these so the form shows what a save stores. Before,
 * the create form started from `ToolInitialValues` alone (the baseline's
 * `getToolInitialValueBySchema` was never ported): a Remote MCP opened with
 * Timeout and Cache TTL empty and both checkboxes unticked, and the save stored
 * 300, 300, true and true, because the server fills a default for every key the
 * body omits. A checkbox ticked and unticked again was then saved as `false`,
 * which the user never chose to change.
 *
 * Only booleans and numbers. A text default is a placeholder or a pre-built
 * server's own URL, which the server resolves itself, and filling one in would
 * send it as if the user had typed it.
 */

interface SchemaDefaultBranch {
  readonly type?: unknown;
  readonly default?: unknown;
}

interface SchemaDefaultProperty extends SchemaDefaultBranch {
  readonly anyOf?: readonly SchemaDefaultBranch[];
}

function isRecord(value: unknown): value is Readonly<Record<string, unknown>> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/** `type`, else the non-null branch of an `Optional[X]` `anyOf`. */
function typeOf(property: SchemaDefaultProperty): unknown {
  if (property.type !== undefined) return property.type;
  return property.anyOf?.find((branch) => branch.type !== 'null')?.type;
}

/** `default`, else the first `anyOf` branch that declares one. */
function defaultOf(property: SchemaDefaultProperty): unknown {
  if (property.default !== undefined) return property.default;
  return property.anyOf?.find((branch) => branch.default !== undefined)?.default;
}

function scalarDefault(property: SchemaDefaultProperty): boolean | number | undefined {
  const type = typeOf(property);
  const value = defaultOf(property);
  if (type === 'boolean' && typeof value === 'boolean') return value;
  if ((type === 'integer' || type === 'number') && typeof value === 'number' && Number.isFinite(value)) return value;
  return undefined;
}

export function scalarSchemaDefaults(properties: Readonly<Record<string, unknown>> | undefined): Readonly<Record<string, boolean | number>> {
  const defaults: Record<string, boolean | number> = {};
  for (const [key, property] of Object.entries(properties ?? {})) {
    if (!isRecord(property)) continue;
    const value = scalarDefault(property);
    if (value !== undefined) defaults[key] = value;
  }
  return defaults;
}

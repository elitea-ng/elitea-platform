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
 *
 * Only MCP types (`mcp` and the pre-built `mcp_<server>`). Other toolkit forms
 * read a filled-in field as the user's input: the required-field check counts
 * a `0` as missing, and a sectioned schema picks its required subsection by
 * which fields hold a value, so a prefilled default could move that choice
 * (B3 review).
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

function isMcpToolkitType(toolType: string): boolean {
  return toolType === 'mcp' || toolType.startsWith('mcp_');
}

/** The settings a new toolkit of `toolType` starts from: the scalar defaults for an MCP type, none for any other. */
export function newToolkitSettingsDefaults(toolType: string, properties: Readonly<Record<string, unknown>> | undefined): Readonly<Record<string, boolean | number>> {
  return isMcpToolkitType(toolType) ? scalarSchemaDefaults(properties) : {};
}

/**
 * The Access setting a new toolkit starts with: read only, said out loud. No
 * value can mean read and write (SharePoint), so it is never left out.
 */
export function newToolkitAccess(properties: Readonly<Record<string, unknown>> | undefined): Readonly<Record<string, string>> {
  const access = properties?.['access'];
  return isRecord(access) && access['ui_component'] === 'toolkit_access' ? { access: 'read_only' } : {};
}

/**
 * The settings the form of a stored toolkit shows (#4236): a setting the row
 * does not have, because it is newer than the toolkit, shows the default it
 * runs with. The same object comes back when nothing is missing.
 */
export function withMissingSettingsDefaults(
  toolType: string,
  properties: Readonly<Record<string, unknown>> | undefined,
  settings: Readonly<Record<string, unknown>>,
): Readonly<Record<string, unknown>> {
  const missing = Object.entries(newToolkitSettingsDefaults(toolType, properties)).filter(([key]) => settings[key] === undefined || settings[key] === null);
  return missing.length === 0 ? settings : { ...settings, ...Object.fromEntries(missing) };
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

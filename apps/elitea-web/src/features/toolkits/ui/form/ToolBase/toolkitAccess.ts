import type { ToolPropertySchema, ToolSchema } from './types';

/**
 * The Access setting of a toolkit: read only, or read and write. The server
 * describes it in the settings schema (`ui_component: "toolkit_access"`) with
 * the tools that change something and the permissions the credential needs for
 * each choice (`libs/proto/contracts/toolkit-access-v1.json`). The worker holds
 * a toolkit to its access; this form only shows the same choice.
 */
export const READ_ONLY = 'read_only';
export const READ_WRITE = 'read_write';
type Access = typeof READ_ONLY | typeof READ_WRITE;

/**
 * The access a stored value gives, as the worker reads it. No value means what
 * the type says (`absent`): SharePoint toolkits are older than the setting and
 * keep read and write. Any other value but read and write is read only.
 */
export function accessOf(schema: ToolPropertySchema, stored: unknown): Access {
  const value = stored ?? schema.absent;
  return value === READ_WRITE ? READ_WRITE : READ_ONLY;
}

/** The names of the permissions the credential needs for this access, for the hint under the field. */
export function permissionsFor(schema: ToolPropertySchema, access: Access): string {
  return (schema.permissions?.[access] ?? []).join(', ');
}

/** A selection without the tools that change something. */
export function withoutChangeTools(schema: ToolPropertySchema, tools: readonly string[]): readonly string[] {
  const changeTools = schema.change_tools ?? [];
  return tools.filter((tool) => !changeTools.includes(tool));
}

/** The tools the picker offers: a read only toolkit has no tool that changes something. A type with no Access setting offers them all. */
export function toolsWithinAccess(
  schema: ToolSchema,
  settings: Readonly<Record<string, unknown>>,
  tools: readonly string[],
): readonly string[] {
  const access = schema.properties?.['access'];
  if (access?.ui_component !== 'toolkit_access' || accessOf(access, settings['access']) === READ_WRITE) return tools;
  return withoutChangeTools(access, tools);
}

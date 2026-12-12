import { getToolkitAvailableTools } from './attachmentTool.helpers';
import { isApplicationTool } from './pipelineToolUsage.helpers';
import { APPLICATION_TOOL_TYPE } from './toolPicker.constants';
import type { PickerToolEntry } from './toolPicker.types';

type Row = Readonly<Record<string, unknown>>;

function asRecord(value: unknown): Row {
  return typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Row) : {};
}

function asNames(value: unknown): readonly string[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const names: string[] = [];
  for (const entry of value) {
    const name = typeof entry === 'string' ? entry : asRecord(entry)['name'];
    if (typeof name === 'string' && name) names.push(name);
  }
  return names;
}

function asId(value: unknown): number | string | undefined {
  return typeof value === 'number' || (typeof value === 'string' && value !== '') ? value : undefined;
}

function asPositive(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isInteger(value) && value > 0 ? value : undefined;
}

function asText(value: unknown): string | undefined {
  return typeof value === 'string' ? value : undefined;
}

function applicationEntry(row: Row, blob: Row): PickerToolEntry {
  const agentType = asText(blob['agent_type']) ?? asText(row['agent_type']);
  return {
    ...(asId(row['id']) === undefined ? {} : { id: asId(row['id']) }),
    type: APPLICATION_TOOL_TYPE,
    name: asText(row['name']) ?? '',
    ...(agentType === undefined ? {} : { agent_type: agentType }),
    settings: {
      application_id: asPositive(blob['application_id']),
      application_version_id: asPositive(blob['application_version_id']),
    },
  };
}

/**
 * A toolkit row of `version_details.tools`. The read joins the mapping and the toolkit: `id` is the
 * mapping, `tool_id` the toolkit. Attachments are keyed by the toolkit (a pick from the project list
 * carries the toolkit id), so the entry takes `tool_id` as its id. An empty mapping selection means
 * "no narrowing", so the toolkit's own list stands in for it (#2003).
 */
function toolkitEntry(row: Row, blob: Row): PickerToolEntry {
  const toolkitId = asId(row['tool_id']) ?? asId(row['id']);
  const own = asNames(blob['selected_tools']) ?? [];
  const mapping = asNames(row['selected_tools']) ?? [];
  const toolkitName = asText(row['toolkit_name']) ?? asText(blob['toolkit_name']);
  const mcp = asRecord(row['meta'])['mcp'] ?? asRecord(blob['meta'])['mcp'];
  return {
    ...(toolkitId === undefined ? {} : { id: toolkitId, tool_id: toolkitId }),
    type: asText(row['type']) ?? '',
    name: asText(row['name']) ?? '',
    ...(toolkitName === undefined ? {} : { toolkit_name: toolkitName }),
    ...(typeof mcp === 'boolean' ? { meta: { mcp } } : {}),
    // Only the tool lists: the name a node binds a stored toolkit by is derived from the same fields
    // the nodes read (`toPipelineToolEntries`), so reconcile and the nodes agree on it.
    settings: { available_tools: own, selected_tools: mapping.length > 0 ? mapping : own },
  };
}

/** A version's stored `tools` as the attachment entries the pipeline editor edits (issues 3541, 3545). */
export function toAttachmentEntries(tools: readonly unknown[] | undefined): readonly PickerToolEntry[] {
  return (tools ?? []).map((raw) => {
    const row = asRecord(raw);
    const blob = asRecord(row['config'] ?? row['settings']);
    return row['type'] === APPLICATION_TOOL_TYPE ? applicationEntry(row, blob) : toolkitEntry(row, blob);
  });
}

/**
 * The attachments in the wire shape the nodes read (`toPipelineToolEntries`). A toolkit offers the
 * nodes every tool it has: `selected_tools` is what Save stores, narrowed to the tools the nodes use.
 */
export function toNodeToolRows(tools: readonly PickerToolEntry[]): readonly unknown[] {
  return tools.map((tool) => {
    if (isApplicationTool(tool)) return tool;
    const offered = getToolkitAvailableTools(tool).map((entry) => (typeof entry === 'string' ? entry : (entry.name ?? '')));
    return { ...tool, settings: { ...tool.settings, selected_tools: offered.filter(Boolean) } };
  });
}

import { getAttachmentKey } from './attachmentDiff.helpers';
import { isApplicationTool } from './pipelineToolUsage.helpers';
import type { PickerToolEntry } from './toolPicker.types';

type ToolName = string | { readonly name?: string | undefined };

function toolNameOf(entry: ToolName): string {
  return typeof entry === 'string' ? entry : (entry.name ?? '');
}

function unionToolNames(a: readonly ToolName[] | undefined, b: readonly ToolName[] | undefined): readonly string[] {
  const names = new Set<string>();
  for (const entry of [...(a ?? []), ...(b ?? [])]) {
    const name = toolNameOf(entry);
    if (name) names.add(name);
  }
  return [...names];
}

/**
 * The first half of a Save (issue 3545): what the version is attached to before its PUT. Every tool
 * it had and every tool the nodes now use, a toolkit with the tools of both, an agent at the version
 * the node picked. Nothing is detached, so a version whose PUT then fails still has every tool its
 * stored graph names; the narrowing to `tools` waits for the PUT to succeed.
 */
export function widenAttachments(
  initialTools: readonly PickerToolEntry[],
  tools: readonly PickerToolEntry[],
): readonly PickerToolEntry[] {
  const currentByKey = new Map(tools.map((tool) => [getAttachmentKey(tool), tool]));
  const widened = initialTools.map((initial) => {
    const current = currentByKey.get(getAttachmentKey(initial));
    if (current === undefined) return initial;
    if (isApplicationTool(current)) return current;
    return {
      ...current,
      settings: { ...current.settings, selected_tools: unionToolNames(initial.settings?.selected_tools, current.settings?.selected_tools) },
    };
  });
  const initialKeys = new Set(initialTools.map(getAttachmentKey));
  return [...widened, ...tools.filter((tool) => !initialKeys.has(getAttachmentKey(tool)))];
}

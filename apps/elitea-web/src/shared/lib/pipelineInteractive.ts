import { load } from 'js-yaml';

/** Node types that need a person mid-run and so only support the Chat Message trigger (baseline: `INTERACTIVE_NODE_TYPES`): HITL and Printer. */
const INTERACTIVE_NODE_TYPES: readonly string[] = ['hitl', 'printer'];

interface ParsedPipelineYaml {
  readonly nodes?: readonly { readonly type?: string }[];
  readonly interrupt_before?: readonly unknown[];
  readonly interrupt_after?: readonly unknown[];
}

/**
 * `TriggerTypeSelector.jsx:60-79`'s `hasInteractiveElements` computation: does
 * this pipeline YAML hold a node or an interrupt that waits for a person. The
 * trigger selector hides Schedule and Webhook for it, and the schedule card
 * warns with it (issue 3782). Unparseable YAML is "no".
 */
export function computeHasInteractiveElements(versionInstructions: string | undefined): boolean {
  if (!versionInstructions) return false;
  let parsed: ParsedPipelineYaml | undefined;
  try {
    parsed = load(versionInstructions) as ParsedPipelineYaml | undefined;
  } catch {
    return false;
  }
  if (!parsed) return false;

  const hasInteractiveNodes = (parsed.nodes ?? []).some((node) => node.type !== undefined && INTERACTIVE_NODE_TYPES.includes(node.type));
  const hasInterrupts = (parsed.interrupt_before?.length ?? 0) > 0 || (parsed.interrupt_after?.length ?? 0) > 0;
  return hasInteractiveNodes || hasInterrupts;
}

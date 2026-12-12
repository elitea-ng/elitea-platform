/**
 * Issue 3540 — the Decision node panel's **Default output** select.
 *
 * Mirrors the reference's `DecisionDefaultOutputSelect.jsx` (EliteaUI,
 * EL-7157): one single-select under Decision outputs. Picking a node writes
 * `default_output` and moves the canvas's default-output edge (only one stays).
 * Clicking the selected option again clears it back to END, the runtime's
 * default (`decision.rs`), as the delete-edge path does: an empty string is
 * not a target the compiler or the editor's admission accepts. The options are
 * every node except this one and other Decision/Condition nodes, plus END —
 * the same set the reference offers. A stored value outside that set is still
 * listed, so the panel shows what the YAML holds instead of a blank field.
 */
import type { ReactNode } from 'react';
import { useCallback, useContext } from 'react';

import Box from '@mui/material/Box';

import { t } from '@/shared/i18n';
import { SingleSelect } from '@/shared/ui/SingleSelect';

import { FlowEditorConstants } from '../../../lib/flow-editor/constants';
import { NODE_FIELD_KEYS } from '../../../lib/flow-editor/constants/nodeFieldInfo.constants';
import { FlowEditorContext } from '../../../lib/flow-editor/flowEditorContext';
import { updateYamlNode } from '../../../lib/flow-editor/helpers/flowEditor.helpers';
import type { YamlPipelineDocument, YamlPipelineNode } from '../../../lib/flow-editor/helpers/pipelineFlow.types';
import { useNodeOptions } from '../../../lib/flow-editor/hooks/useNodeOptions';
import type { FlowEdge } from '../../../lib/flow-editor/reactFlowTypes';
import { NodeFieldHeading } from '../../node-config-drawer/NodeConfigSection';

const DEFAULT_OUTPUT_HANDLE = FlowEditorConstants.DEFAULT_OUTPUT;
const END = FlowEditorConstants.PipelineNodeTypes.End;
const EXCLUDED_TYPES: ReadonlySet<string> = new Set([
  FlowEditorConstants.PipelineNodeTypes.Decision,
  FlowEditorConstants.PipelineNodeTypes.Condition,
]);

/** The edge list after `id`'s default output moves to `target`. Pure, so the one-edge rule is testable. */
export function rebuildDecisionDefaultOutputEdges(
  prevEdges: readonly FlowEdge[],
  id: string,
  target: string,
  document: YamlPipelineDocument,
): FlowEdge[] {
  const kept = prevEdges.filter((edge) => edge.source !== id || edge.sourceHandle !== DEFAULT_OUTPUT_HANDLE);
  const isInterrupt = Boolean(document.interrupt_before?.includes(target) || document.interrupt_after?.includes(id));
  return [
    ...kept,
    {
      id: `${FlowEditorConstants.EDGE_PREFIX}${id}${DEFAULT_OUTPUT_HANDLE}---${target}`,
      source: id,
      sourceHandle: DEFAULT_OUTPUT_HANDLE,
      target,
      type: 'custom',
      data: isInterrupt ? { label: 'interrupt' } : {},
    },
  ];
}

export interface DecisionDefaultOutputSelectProps {
  readonly id: string;
  readonly disabled: boolean;
}

export function DecisionDefaultOutputSelect({ id, disabled }: DecisionDefaultOutputSelectProps): ReactNode {
  const context = useContext(FlowEditorContext);
  const nodeFilter = useCallback(
    (node: YamlPipelineNode) => node.id !== id && !EXCLUDED_TYPES.has(node.type ?? ''),
    [id],
  );
  const options = useNodeOptions(nodeFilter, true);
  const value = context?.yamlJsonObject.nodes?.find((node) => node.id === id)?.default_output ?? '';
  const listed = value === '' || options.some((option) => option.value === value) ? options : [{ label: value, value }, ...options];

  const write = useCallback(
    (target: string) => {
      if (!context) return;
      const { yamlJsonObject, setYamlJsonObject, setFlowEdges } = context;
      updateYamlNode(id, DEFAULT_OUTPUT_HANDLE, target, yamlJsonObject, setYamlJsonObject);
      setFlowEdges((prevEdges) => rebuildDecisionDefaultOutputEdges(prevEdges, id, target, yamlJsonObject));
    },
    [context, id],
  );
  const clear = useCallback(() => write(END), [write]);

  return (
    <>
      <NodeFieldHeading
        label={t('pipelines.flowEditor.decisionNode.defaultOutput', 'Default output')}
        nodeType={FlowEditorConstants.PipelineNodeTypes.Decision}
        fieldKey={NODE_FIELD_KEYS.defaultOutput}
      />
      <Box
        className="nopan nodrag"
        data-testid="decision-default-output-select"
      >
        <SingleSelect
          sx={{ marginBottom: 0 }}
          value={value}
          onChange={write}
          onClear={clear}
          options={[...listed]}
          disabled={disabled}
        />
      </Box>
    </>
  );
}

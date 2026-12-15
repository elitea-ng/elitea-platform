import { useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { dump, EVENT_ID, load, parseEvents } from 'js-yaml';

import { t } from '@/shared/i18n';

import { usePipelineEditorStore } from '../../model/pipelineEditorStore';

import { FlowEditorConstants } from '../../lib/flow-editor/constants';
import { FlowEditorContext, type FlowEditorContextValue } from '../../lib/flow-editor/flowEditorContext';
import type { YamlPipelineNode } from '../../lib/flow-editor/helpers/pipelineFlow.types';
import type { FlowEdge, FlowNode } from '../../lib/flow-editor/reactFlowTypes';
import {
  findRenameRejection,
  renameFlowEdge,
  renameFlowNode,
  renameYamlDocument,
} from '../nodes/BaseNode/NodeCardHeader.rename';

const { DECISION_NODE_ID_SUFFIX } = FlowEditorConstants;

/** Maximum byte size accepted by per-node YAML parsing (64 KiB). */
export const MAX_NODE_YAML_BYTES = 64 * 1024;

const encoder = new TextEncoder();

export interface UseNodeYamlEditorArgs {
  readonly nodeId: string;
  readonly onRenamed?: ((newId: string) => void) | undefined;
  readonly toolNames?: readonly string[] | undefined;
}

export interface UseNodeYamlEditorResult {
  readonly code: string;
  readonly error: string | null;
  readonly onChangeCode: (nextCode: string) => void;
  /** Drops the uncommitted invalid text and shows the node as stored again (#3785). */
  readonly discardDraft: () => void;
}

function serializeYamlNode(node: YamlPipelineNode | undefined): string {
  if (!node) return '';
  try {
    return dump(node, { lineWidth: -1, noRefs: true });
  } catch {
    return '';
  }
}

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function resolveYamlNodeId(nodeId: string): string {
  return nodeId.endsWith(DECISION_NODE_ID_SUFFIX)
    ? nodeId.slice(0, -DECISION_NODE_ID_SUFFIX.length)
    : nodeId;
}

function hasYamlAnchorOrAlias(events: ReturnType<typeof parseEvents>): boolean {
  return events.some(
    (ev) => ev.type === EVENT_ID.ALIAS || ('anchorStart' in ev && ev.anchorStart >= 0),
  );
}

/** The parser's one-line reason without its position and code frame ("bad indentation of a mapping entry"). */
function describeParseError(err: Error): string {
  const reason = (err.message.split('\n')[0] ?? '').replace(/\s*\(\d+:\d+\)\s*$/, '').trim();
  return reason
    ? t('pipelines.nodeConfigPanel.yamlParseError', 'Invalid YAML: {{reason}}', { reason })
    : t('pipelines.nodeConfigPanel.yamlInvalid', 'Invalid YAML syntax.');
}

function parseSingleNodeYaml(
  nextCode: string,
  expectedType: string | undefined,
): { readonly node?: YamlPipelineNode; readonly error?: string } {
  if (encoder.encode(nextCode).length > MAX_NODE_YAML_BYTES) {
    return {
      error: t('pipelines.nodeConfigPanel.yamlTooLargeError', 'The node YAML exceeds the maximum allowed size.'),
    };
  }

  let parsed: unknown;
  try {
    const events = parseEvents(nextCode, {});
    if (hasYamlAnchorOrAlias(events)) {
      return {
        error: t(
          'pipelines.nodeConfigPanel.yamlAliasNotAllowedError',
          'YAML anchors and aliases are not supported in node YAML.',
        ),
      };
    }
    parsed = load(nextCode);
  } catch (err) {
    return {
      error: err instanceof Error ? describeParseError(err) : t('pipelines.nodeConfigPanel.yamlInvalid', 'Invalid YAML syntax.'),
    };
  }

  if (!isPlainRecord(parsed)) {
    return {
      error: t('pipelines.nodeConfigPanel.yamlSingleNodeError', 'The node YAML must describe exactly one node.'),
    };
  }

  const nextId = typeof parsed['id'] === 'string' ? parsed['id'] : '';
  if (!nextId) {
    return {
      error: t('pipelines.nodeConfigPanel.yamlMissingIdError', 'Name is required'),
    };
  }

  const nextType = typeof parsed['type'] === 'string' ? parsed['type'] : undefined;
  if (expectedType !== undefined && nextType !== expectedType) {
    return {
      error: t(
        'pipelines.nodeConfigPanel.yamlTypeImmutableError',
        "Node type can't be changed in the node YAML.",
      ),
    };
  }

  return { node: parsed as unknown as YamlPipelineNode };
}

function applyParsedNodeUpdate(
  flowContext: FlowEditorContextValue,
  yamlNodeId: string,
  nextNode: YamlPipelineNode,
  toolNames: readonly string[],
  onRenamed: ((newId: string) => void) | undefined,
): { readonly error: string | null; readonly committed: boolean } {
  const nextId = nextNode.id;
  if (nextId !== yamlNodeId) {
    const rejection = findRenameRejection(nextId, yamlNodeId, flowContext.yamlJsonObject, toolNames);
    if (rejection) return { error: rejection, committed: false };
    const renamedDoc = renameYamlDocument(flowContext.yamlJsonObject, yamlNodeId, nextId);
    const updatedNodes = (renamedDoc.nodes ?? []).map((entry) => (entry.id === nextId ? nextNode : entry));
    const stored = flowContext.setYamlJsonObject({ ...renamedDoc, nodes: updatedNodes });
    if (stored === false) return { error: null, committed: false };
    flowContext.setFlowNodes((prevNodes: FlowNode[]) => prevNodes.map((n) => renameFlowNode(n, yamlNodeId, nextId)));
    flowContext.setFlowEdges((prevEdges: FlowEdge[]) => prevEdges.map((e) => renameFlowEdge(e, yamlNodeId, nextId)));
    onRenamed?.(nextId);
    return { error: null, committed: true };
  }

  const updatedNodes = (flowContext.yamlJsonObject.nodes ?? []).map((entry) =>
    entry.id === yamlNodeId ? nextNode : entry,
  );
  const stored = flowContext.setYamlJsonObject({ ...flowContext.yamlJsonObject, nodes: updatedNodes });
  return { error: null, committed: stored !== false };
}

/**
 * Manages per-node YAML serialization, bounded parsing, validation, read-only gating,
 * and rename-safe writes inside `NodeConfigPanel`'s YAML view.
 */
export function useNodeYamlEditor({
  nodeId,
  onRenamed,
  toolNames = [],
}: UseNodeYamlEditorArgs): UseNodeYamlEditorResult {
  const flowContext = useContext(FlowEditorContext);
  const yamlJsonObject = flowContext?.yamlJsonObject;
  const yamlNodeId = resolveYamlNodeId(nodeId);
  const isSyntheticDecision = nodeId.endsWith(DECISION_NODE_ID_SUFFIX);

  const yamlNode = useMemo(
    () => yamlJsonObject?.nodes?.find((entry) => entry.id === yamlNodeId),
    [yamlNodeId, yamlJsonObject?.nodes],
  );
  const serialized = useMemo(() => serializeYamlNode(yamlNode), [yamlNode]);

  const [draft, setDraft] = useState(serialized);
  const [error, setError] = useState<string | null>(null);
  const lastCommittedSerializedRef = useRef<string | null>(null);

  useEffect(() => {
    if (lastCommittedSerializedRef.current !== null && serialized === lastCommittedSerializedRef.current) {
      lastCommittedSerializedRef.current = null;
      return;
    }
    setDraft(serialized);
    setError(null);
  }, [nodeId, serialized]);

  const onChangeCode = useCallback(
    (nextCode: string) => {
      if (!flowContext || flowContext.disabled || flowContext.isRunningPipeline || isSyntheticDecision) return;
      setDraft(nextCode);

      const result = parseSingleNodeYaml(nextCode, typeof yamlNode?.type === 'string' ? yamlNode.type : undefined);
      if (result.error || !result.node) {
        setError(result.error ?? t('pipelines.nodeConfigPanel.yamlInvalid', 'Invalid YAML syntax.'));
        return;
      }

      lastCommittedSerializedRef.current = serializeYamlNode(result.node);
      const { error: writeError, committed } = applyParsedNodeUpdate(
        flowContext,
        yamlNodeId,
        result.node,
        toolNames,
        onRenamed,
      );
      if (writeError || !committed) {
        lastCommittedSerializedRef.current = null;
        setError(writeError);
        return;
      }
      setError(null);
    },
    [flowContext, isSyntheticDecision, onRenamed, toolNames, yamlNode?.type, yamlNodeId],
  );

  const discardDraft = useCallback(() => {
    setDraft(serialized);
    setError(null);
  }, [serialized]);

  // While the draft does not parse, the stored node is stale: Save is held until it is fixed or discarded (#3785).
  const invalid = error !== null;
  useEffect(() => {
    usePipelineEditorStore.getState().setNodeYamlInvalid(invalid);
    return () => usePipelineEditorStore.getState().setNodeYamlInvalid(false);
  }, [invalid]);

  return { code: draft, error, onChangeCode, discardDraft };
}

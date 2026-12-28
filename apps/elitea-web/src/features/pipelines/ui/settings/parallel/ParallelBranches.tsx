import type { ReactNode } from 'react';
import { useContext } from 'react';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { FlowEditorContext } from '../../../lib/flow-editor/flowEditorContext';
import { extensionRecord, extensionStrings, extensionText, extensionValues, patchGraphExtensionNode } from '../../../lib/graphExtensions.helpers';
import { moveParallelBranch, nextParallelBranchId, parallelAgentReferenceCounts, parallelOwnedAgent, patchParallelBranch } from '../../../lib/graphParallel.helpers';
import { FANOUT_CHILD_FAMILIES } from '../../../lib/graphExtensions.types';
import { ExtensionChoice, ExtensionField } from '../graph-extensions/ExtensionFields';

interface ParallelBranchesProps {
  readonly ownerId: string;
  readonly branches: unknown;
  readonly disabled: boolean;
  readonly change: (branches: readonly unknown[]) => void;
}
/** A Code branch reads its listed inputs, or every state variable when the
 * list is empty or exactly [messages], as a Code node does anywhere (R10). */
function codeInputs(input: unknown): string {
  const keys = extensionStrings(input);
  return keys.length === 0 || (keys.length === 1 && keys[0] === 'messages')
    ? t('pipelines.parallel.codeAllInputs', 'all state variables')
    : keys.join(', ');
}
function OwnedAgentSummary({ ownerId, ordinal, disabled }: { readonly ownerId: string; readonly ordinal: number; readonly disabled: boolean }): ReactNode {
  const context = useContext(FlowEditorContext);
  if (!context) return null;
  const agent = parallelOwnedAgent(context.yamlJsonObject, ownerId, ordinal);
  if (!agent) return <Typography variant="bodySmall">{t('pipelines.parallel.exactOwner', 'Select an Agent, LLM or Code node with one exact fixed branch owner.')}</Typography>;
  const outputs = extensionStrings(agent.output).join(', ');
  const task = extensionRecord(extensionRecord(agent.input_mapping)['task']);
  const removeTransition = (): void => {
    if (disabled) return;
    context.setYamlJsonObject(patchGraphExtensionNode(context.yamlJsonObject, agent.id, 'transition', undefined, true));
  };
  return <Stack spacing={1}>
    <Typography variant="bodySmall">{agent.type === 'llm'
      ? t('pipelines.parallel.llmScope', 'LLM node {{node}} runs as this branch. Edit its prompt and tools on the LLM card.', { node: agent.id })
      : agent.type === 'code'
        ? t('pipelines.parallel.codeScope', 'Code node {{node}} runs as this branch. Edit its code and inputs on the Code card.', { node: agent.id })
        : agent.type === 'toolkit'
          ? t('pipelines.parallel.toolkitScope', 'Toolkit node {{node}} runs {{toolkit}}.{{tool}}. Edit its inputs on the Toolkit card.', {
            node: agent.id, toolkit: extensionText(agent['toolkit_name']), tool: extensionText(agent['tool']),
          })
          : t('pipelines.parallel.agentScope', 'Agent {{node}} uses participant {{tool}}. Edit its own input mapping on the Agent card.', { node: agent.id, tool: extensionText(agent['tool']) })}</Typography>
    <Typography variant="bodySmall">{agent.type === 'code'
      ? t('pipelines.parallel.codeIO', 'Declared inputs: {{inputs}}. Declared outputs: {{outputs}}.', {
        inputs: codeInputs(agent.input), outputs,
      })
      : agent.type === 'toolkit'
        ? t('pipelines.parallel.toolkitOutputs', 'Declared outputs: {{outputs}}.', { outputs })
        : t('pipelines.parallel.agentOutputs', 'Declared outputs: {{outputs}}. Task mapping: {{mode}}.', { outputs, mode: extensionText(task['type']) })}</Typography>
    {agent.transition !== undefined && agent.transition !== null && <BaseBtn variant="text" size="small" className="nodrag nopan nowheel" disabled={disabled} onClick={removeTransition}>
      {t('pipelines.parallel.removeTransition', 'Remove transition from {{node}}', { node: agent.id })}
    </BaseBtn>}
  </Stack>;
}

export function ParallelBranches({ ownerId, branches, disabled, change }: ParallelBranchesProps): ReactNode {
  const context = useContext(FlowEditorContext);
  const rows = extensionValues(branches);
  const document = context?.yamlJsonObject ?? {};
  const counts = parallelAgentReferenceCounts(document);
  const branchTypes: readonly string[] = FANOUT_CHILD_FAMILIES.parallelBranch;
  const choices = (document.nodes ?? []).filter((node) => branchTypes.includes(node.type ?? '') && node.id !== ownerId
    && !counts.has(node.id) && !document.nodes?.some((entry) => entry.type === 'map' && entry['worker'] === node.id)).map((node) => node.id);
  const update = (value: readonly unknown[]): void => { if (!disabled) change(value); };
  return <Stack spacing={2}>
    {rows.map((value, ordinal) => {
      const row = extensionRecord(value);
      const number = String(ordinal + 1);
      const selected = extensionText(row['node']);
      return <Stack spacing={1} key={ordinal}>
        <ExtensionField label={t('pipelines.parallel.branchId', 'Branch {{number}} result key', { number })}
          value={extensionText(row['id'])} disabled={disabled}
          change={(next) => update(patchParallelBranch(branches, ordinal, 'id', next))} />
        <ExtensionChoice names label={t('pipelines.parallel.branchAgent', 'Branch {{number}} Agent, LLM or Code node', { number })}
          value={selected} choices={['', ...choices, ...(selected && !choices.includes(selected) ? [selected] : [])]} disabled={disabled}
          change={(next) => update(patchParallelBranch(branches, ordinal, 'node', next))} />
        <OwnedAgentSummary ownerId={ownerId} ordinal={ordinal} disabled={disabled} />
        <Stack direction="row" spacing={1}>
          <BaseBtn variant="secondary" size="small" className="nodrag nopan nowheel" disabled={disabled || ordinal === 0} onClick={() => update(moveParallelBranch(branches, ordinal, -1))}>
            {t('pipelines.parallel.moveUp', 'Move branch {{number}} up', { number })}
          </BaseBtn>
          <BaseBtn variant="secondary" size="small" className="nodrag nopan nowheel" disabled={disabled || ordinal === rows.length - 1} onClick={() => update(moveParallelBranch(branches, ordinal, 1))}>
            {t('pipelines.parallel.moveDown', 'Move branch {{number}} down', { number })}
          </BaseBtn>
          <BaseBtn variant="text" size="small" className="nodrag nopan nowheel" disabled={disabled || rows.length <= 2} onClick={() => update(rows.filter((_, index) => index !== ordinal))}>
            {t('pipelines.parallel.removeBranch', 'Remove branch {{number}}', { number })}
          </BaseBtn>
        </Stack>
      </Stack>;
    })}
    <BaseBtn variant="secondary" size="small" className="nodrag nopan nowheel" disabled={disabled || rows.length >= 16} onClick={() => update([...rows, { id: nextParallelBranchId(branches), node: '' }])}>
      {t('pipelines.parallel.addBranch', 'Add fixed branch')}
    </BaseBtn>
  </Stack>;
}

import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import type { PipelineReach } from '../model/pipelineDraft';
import { markInvisible } from '../model/invisibleText';
import { ModelText } from './ModelText';
import { SafeText } from './SafeText';

/**
 * What a draft adds to the pipeline's reach (A1.2 decision 6), every item in
 * full with its own acknowledgement. No box is ticked on its own. The list was
 * computed by the server from the node types, so the model cannot mark an item
 * safe; what the model wrote inside an item (a code body, a tool name) is shown
 * as the model's words.
 */
export interface ReachListProps {
  readonly reach: readonly PipelineReach[];
  readonly acknowledged: ReadonlySet<string>;
  readonly onToggle: (id: string) => void;
}

const KIND_LABEL: Readonly<Record<PipelineReach['kind'], () => string>> = {
  code: () => t('widgets.pipelineAiDraft.kind.code', 'Code'),
  http: () => t('widgets.pipelineAiDraft.kind.http', 'HTTP request'),
  db: () => t('widgets.pipelineAiDraft.kind.db', 'Database query'),
  mcp: () => t('widgets.pipelineAiDraft.kind.mcp', 'MCP server'),
  toolkit: () => t('widgets.pipelineAiDraft.kind.toolkit', 'Toolkit'),
  secret: () => t('widgets.pipelineAiDraft.kind.secret', 'Secret'),
  agent: () => t('widgets.pipelineAiDraft.kind.agent', 'Agent'),
  pipeline: () => t('widgets.pipelineAiDraft.kind.pipeline', 'Pipeline'),
  edge: () => t('widgets.pipelineAiDraft.kind.edge', 'Connection'),
};

const KIND_HELP: Readonly<Record<PipelineReach['kind'], () => string>> = {
  code: () => t('widgets.pipelineAiDraft.kindHelp.code', 'Runs code in the sandbox.'),
  http: () => t('widgets.pipelineAiDraft.kindHelp.http', 'Sends a request to another service.'),
  db: () => t('widgets.pipelineAiDraft.kindHelp.db', 'Runs a database query.'),
  mcp: () => t('widgets.pipelineAiDraft.kindHelp.mcp', 'Calls the tools of an MCP server.'),
  toolkit: () => t('widgets.pipelineAiDraft.kindHelp.toolkit', 'Uses a toolkit and its tools.'),
  secret: () => t('widgets.pipelineAiDraft.kindHelp.secret', 'Reads a saved secret when the pipeline runs.'),
  agent: () => t('widgets.pipelineAiDraft.kindHelp.agent', 'Hands work to another agent.'),
  pipeline: () => t('widgets.pipelineAiDraft.kindHelp.pipeline', 'Starts another pipeline.'),
  edge: () => t('widgets.pipelineAiDraft.kindHelp.edge', 'Adds a new link between two steps.'),
};

function edgeText(item: PipelineReach): string | undefined {
  if (item.edge === undefined) return undefined;
  const label = item.edge.label === undefined || item.edge.label === '' ? '' : ` (${item.edge.label})`;
  return `${item.edge.from} → ${item.edge.to}${label}`;
}

/** What distinguishes an item from the others of its node: the toolkit alias or secret name inside its id; empty for an item that is the node itself. */
function itemDetail(item: PipelineReach): string {
  let rest = item.id;
  for (const prefix of [`${item.kind}:${item.node_id}:`, `node:${item.node_id}:`]) {
    if (rest.startsWith(prefix)) rest = rest.slice(prefix.length);
  }
  if (rest === item.change) return '';
  return rest.endsWith(`:${item.change}`) ? rest.slice(0, -item.change.length - 1) : rest;
}

/** The name of an item: its node, and the alias or secret name when it has one. Different items have different names. */
function itemName(item: PipelineReach): string {
  const detail = itemDetail(item);
  return detail === '' ? item.node_id : `${item.node_id} · ${detail}`;
}

function ReachItem({ item, checked, onToggle }: { readonly item: PipelineReach; readonly checked: boolean; readonly onToggle: (id: string) => void }): ReactNode {
  const edge = edgeText(item);
  return (
    <Box
      component="li"
      data-testid={`reach-item-${item.id}`}
      sx={(theme: Theme) => ({ border: `1px solid ${theme.vars.palette.border.lines}`, borderRadius: theme.vars.shape.radiusMd, padding: 1.5, display: 'flex', flexDirection: 'column', gap: 1, listStyle: 'none' })}
    >
      <Box sx={{ display: 'flex', flexWrap: 'wrap', alignItems: 'baseline', gap: 1 }}>
        <Typography variant="labelMedium">{KIND_LABEL[item.kind]()}</Typography>
        <Typography variant="bodyMedium" sx={{ fontFamily: (theme: Theme) => theme.typography.fontFamilyMono, wordBreak: 'break-all' }}>
          <SafeText>{itemName(item)}</SafeText>
        </Typography>
        <Typography variant="bodySmall" color="text.secondary">
          {item.change === 'added' ? t('widgets.pipelineAiDraft.changeAdded', 'New') : t('widgets.pipelineAiDraft.changeChanged', 'Changed')}
        </Typography>
      </Box>
      <Typography variant="bodySmall" color="text.secondary">
        {KIND_HELP[item.kind]()}
      </Typography>
      {edge !== undefined && (
        <Typography variant="bodySmall">
          <SafeText>{edge}</SafeText>
        </Typography>
      )}
      {item.detail !== undefined && item.detail !== '' && <ModelText data-testid={`reach-detail-${item.id}`}>{item.detail}</ModelText>}
      <FormControlLabel
        label={t('widgets.pipelineAiDraft.acknowledge', 'I have read this and accept it')}
        control={
          <BaseCheckbox
            checked={checked}
            onChange={() => onToggle(item.id)}
            aria-label={t('widgets.pipelineAiDraft.acknowledgeAria', 'I have read the {{kind}} {{name}} and accept it', { kind: KIND_LABEL[item.kind](), name: markInvisible(itemName(item)) })}
          />
        }
      />
    </Box>
  );
}

export function ReachList({ reach, acknowledged, onToggle }: ReachListProps): ReactNode {
  return (
    <Box component="ul" aria-label={t('widgets.pipelineAiDraft.reachTitle', 'What this draft adds')} sx={{ margin: 0, padding: 0, display: 'flex', flexDirection: 'column', gap: 1 }}>
      {reach.map((item) => (
        <ReachItem key={item.id} item={item} checked={acknowledged.has(item.id)} onToggle={onToggle} />
      ))}
    </Box>
  );
}

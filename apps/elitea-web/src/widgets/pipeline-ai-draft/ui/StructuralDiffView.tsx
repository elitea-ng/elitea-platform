import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { PipelineDraftDiff } from '../model/pipelineDraft';
import { SafeText } from './SafeText';

/**
 * The reading aid above the YAML diff: what changed, by node id. It is the
 * server's own list (one diff function serves Edit and version compare); the
 * YAML diff below it stays the record of what will be saved.
 */
export interface StructuralDiffViewProps {
  readonly diff: PipelineDraftDiff;
}

interface Row {
  readonly key: string;
  readonly label: string;
  readonly items: readonly string[];
}

const edgeText = (edge: { readonly from: string; readonly to: string; readonly label?: string | undefined }): string =>
  `${edge.from} → ${edge.to}${edge.label === undefined || edge.label === '' ? '' : ` (${edge.label})`}`;

/** The rows that have something to say, in reading order. */
function structuralRows(diff: PipelineDraftDiff): readonly Row[] {
  const entry =
    diff.entry_point_from !== undefined || diff.entry_point_to !== undefined
      ? [`${diff.entry_point_from ?? ''} → ${diff.entry_point_to ?? ''}`]
      : [];
  const rows: readonly Row[] = [
    { key: 'nodesAdded', label: t('widgets.pipelineAiDraft.diff.nodesAdded', 'Nodes added'), items: diff.nodes_added },
    { key: 'nodesRemoved', label: t('widgets.pipelineAiDraft.diff.nodesRemoved', 'Nodes removed'), items: diff.nodes_removed },
    {
      key: 'nodesChanged',
      label: t('widgets.pipelineAiDraft.diff.nodesChanged', 'Nodes changed'),
      items: diff.nodes_changed.map((node) => `${node.id}: ${node.fields.join(', ')}`),
    },
    { key: 'edgesAdded', label: t('widgets.pipelineAiDraft.diff.edgesAdded', 'Connections added'), items: diff.edges_added.map(edgeText) },
    { key: 'edgesRemoved', label: t('widgets.pipelineAiDraft.diff.edgesRemoved', 'Connections removed'), items: diff.edges_removed.map(edgeText) },
    { key: 'entryPoint', label: t('widgets.pipelineAiDraft.diff.entryPoint', 'Start node'), items: entry },
    { key: 'stateAdded', label: t('widgets.pipelineAiDraft.diff.stateAdded', 'State variables added'), items: diff.state_added },
    { key: 'stateRemoved', label: t('widgets.pipelineAiDraft.diff.stateRemoved', 'State variables removed'), items: diff.state_removed },
    { key: 'stateChanged', label: t('widgets.pipelineAiDraft.diff.stateChanged', 'State variables changed'), items: diff.state_changed ?? [] },
    {
      key: 'attachmentsAdded',
      label: t('widgets.pipelineAiDraft.diff.attachmentsAdded', 'Tools and agents attached'),
      items: diff.attachments_added.map((attachment) => `${attachment.kind}: ${attachment.name}`),
    },
  ];
  return rows.filter((row) => row.items.length > 0);
}

export function StructuralDiffView({ diff }: StructuralDiffViewProps): ReactNode {
  const rows = structuralRows(diff);
  if (rows.length === 0) {
    return (
      <Typography variant="bodyMedium" color="text.secondary" data-testid="structural-diff-none">
        {t('widgets.pipelineAiDraft.diff.none', 'The structure of the pipeline does not change.')}
      </Typography>
    );
  }
  return (
    <Box component="dl" data-testid="structural-diff" sx={{ margin: 0, display: 'flex', flexDirection: 'column', gap: 1 }}>
      {rows.map((row) => (
        <Box key={row.key} data-testid={`structural-diff-${row.key}`}>
          <Typography component="dt" variant="labelMedium">
            {row.label}
          </Typography>
          {row.items.map((item) => (
            <Typography key={item} component="dd" variant="bodySmall" sx={{ margin: 0, marginLeft: 2, wordBreak: 'break-word' }}>
              <SafeText>{item}</SafeText>
            </Typography>
          ))}
        </Box>
      ))}
    </Box>
  );
}

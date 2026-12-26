import type { ReactNode } from 'react';
import { useMemo } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { lineDiff } from '@/shared/lib/lineDiff';
import { DiffView } from '@/shared/ui/DiffView';

import type { Acknowledgements } from '../model/useAcknowledgements';
import type { PipelineDraftResult, PipelineDraftScope } from '../model/pipelineDraft';
import { ReachList } from './ReachList';
import { StructuralDiffView } from './StructuralDiffView';

/**
 * The review of a draft, in the order a person should read it (A1.2 decision
 * 6): what the model was shown, what the draft adds to the pipeline's reach
 * (each item to be accepted), the structure that changes, the warnings, and
 * the YAML diff, which stays the record of what will be saved.
 */
export interface PipelineDraftReviewProps {
  readonly draft: PipelineDraftResult;
  /** The text the YAML diff starts from: the saved version for Edit, nothing for Build. */
  readonly baseInstructions: string;
  readonly acknowledgements: Acknowledgements;
}

function Section({ title, children, testId }: { readonly title: string; readonly children: ReactNode; readonly testId?: string }): ReactNode {
  return (
    <Box component="section" data-testid={testId} sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      <Typography component="h3" variant="headingSmall">
        {title}
      </Typography>
      {children}
    </Box>
  );
}

/** What the model saw, in the words of this app (the server's own summary is English only). */
function scopeSentence(scope: PipelineDraftScope): string {
  if (scope.mode === 'whole') return t('widgets.pipelineAiDraft.scope.whole', 'The whole pipeline was sent to the model ({{total}} nodes).', { total: scope.total_nodes });
  return t(
    'widgets.pipelineAiDraft.scope.skeleton',
    '{{sent}} of {{total}} nodes were sent in full; the other nodes were sent as one line each.',
    { sent: scope.sent_nodes, total: scope.total_nodes },
  );
}

function ScopeSection({ scope }: { readonly scope: PipelineDraftScope }): ReactNode {
  return (
    <Section title={t('widgets.pipelineAiDraft.scope.title', 'What the model saw')} testId="draft-scope">
      <Typography variant="bodyMedium">{scopeSentence(scope)}</Typography>
      {scope.mode === 'skeleton' && scope.node_ids.length > 0 && (
        <Typography variant="bodySmall" color="text.secondary" sx={{ wordBreak: 'break-word' }}>
          {t('widgets.pipelineAiDraft.scope.nodes', 'Nodes in full: {{nodes}}', { nodes: scope.node_ids.join(', ') })}
        </Typography>
      )}
    </Section>
  );
}

export function PipelineDraftReview({ draft, baseInstructions, acknowledgements }: PipelineDraftReviewProps): ReactNode {
  const parts = useMemo(() => lineDiff(baseInstructions, draft.instructions), [baseInstructions, draft.instructions]);
  const done = draft.reach.filter((item) => acknowledgements.acknowledged.has(item.id)).length;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="pipeline-draft-review">
      <Alert severity="info">{t('widgets.pipelineAiDraft.review.modelNotice', 'The model wrote this draft. Read it before you apply it.')}</Alert>
      <ScopeSection scope={draft.scope} />
      <Section title={t('widgets.pipelineAiDraft.reachTitle', 'What this draft adds')} testId="draft-reach">
        {draft.reach.length === 0 ? (
          <Typography variant="bodyMedium" color="text.secondary">
            {t('widgets.pipelineAiDraft.review.reachNone', 'This draft adds no code, tool, agent or pipeline call.')}
          </Typography>
        ) : (
          <>
            <Typography variant="bodyMedium">
              {t(
                'widgets.pipelineAiDraft.review.reachIntro',
                'Each item below can act with your project\'s access when the pipeline runs. Read each one in full and tick it to accept it. Apply to Editor stays off until every item is ticked.',
              )}
            </Typography>
            <ReachList reach={draft.reach} acknowledged={acknowledgements.acknowledged} onToggle={acknowledgements.toggle} />
            <Typography variant="bodySmall" color="text.secondary" aria-live="polite" data-testid="reach-progress">
              {t('widgets.pipelineAiDraft.review.reachProgress', '{{done}} of {{total}} accepted', { done, total: draft.reach.length })}
            </Typography>
          </>
        )}
      </Section>
      <Section title={t('widgets.pipelineAiDraft.diff.title', 'What changes, by node')}>
        <StructuralDiffView diff={draft.diff} />
      </Section>
      {draft.warnings.length > 0 && (
        <Section title={t('widgets.pipelineAiDraft.review.warnings', 'Warnings')} testId="draft-warnings">
          <Box component="ul" sx={{ margin: 0, paddingLeft: 2.5 }}>
            {draft.warnings.map((warning) => (
              <Typography key={`${warning.code}|${warning.node_id ?? ''}|${warning.message}`} component="li" variant="bodySmall" sx={{ wordBreak: 'break-word' }}>
                <strong>{warning.code}</strong>
                {warning.node_id === undefined ? '' : ` · ${warning.node_id}`}
                {` · ${warning.message}`}
              </Typography>
            ))}
          </Box>
        </Section>
      )}
      <Section title={t('widgets.pipelineAiDraft.review.yamlTitle', 'YAML changes')} testId="draft-yaml">
        <Typography variant="bodySmall" color="text.secondary">
          {t('widgets.pipelineAiDraft.review.yamlNote', 'This is the text that will be in the editor. It is saved only when you save the pipeline.')}
        </Typography>
        <DiffView parts={parts} data-testid="draft-yaml-diff" />
      </Section>
    </Box>
  );
}

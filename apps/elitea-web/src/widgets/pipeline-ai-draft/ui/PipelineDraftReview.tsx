import type { ReactNode } from 'react';
import { useEffect, useMemo, useRef } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { lineDiff, lineDiffIsWholeBlock, type DiffPart } from '@/shared/lib/lineDiff';
import { DiffView } from '@/shared/ui/DiffView';

import { containsInvisible, markInvisible } from '../model/invisibleText';
import type { Acknowledgements } from '../model/useAcknowledgements';
import type { PipelineDraftResult, PipelineDraftScope } from '../model/pipelineDraft';
import { ReachList } from './ReachList';
import { SafeText } from './SafeText';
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
          {t('widgets.pipelineAiDraft.scope.nodes', 'Nodes in full: {{nodes}}', { nodes: markInvisible(scope.node_ids.join(', ')) })}
        </Typography>
      )}
    </Section>
  );
}

/** The diff as it is drawn: invisible characters written out, and the direction fixed so a line cannot reorder itself. */
function markedParts(parts: readonly DiffPart[]): readonly DiffPart[] {
  return parts.map((part) => ({ kind: part.kind, lines: part.lines.map(markInvisible) }));
}

function YamlDiffSection({ base, draft }: { readonly base: string; readonly draft: string }): ReactNode {
  const parts = useMemo(() => markedParts(lineDiff(base, draft)), [base, draft]);
  const wholeBlock = lineDiffIsWholeBlock(base, draft);
  // The diff works by line and does not see the end of the text: a difference only there has to be said.
  const onlyTheEnd = base !== draft && !wholeBlock && parts.every((part) => part.kind === 'unchanged');
  return (
    <Section title={t('widgets.pipelineAiDraft.review.yamlTitle', 'YAML changes')} testId="draft-yaml">
      <Typography variant="bodySmall" color="text.secondary">
        {t('widgets.pipelineAiDraft.review.yamlNote', 'This is the text that will be in the editor. It is saved only when you save the pipeline.')}
      </Typography>
      {wholeBlock && (
        <Alert severity="warning" data-testid="draft-yaml-too-large">
          {t('widgets.pipelineAiDraft.review.yamlTooLarge', 'The text is too long to compare line by line. All of the old text is shown as removed and all of the new text as added; compare it with care.')}
        </Alert>
      )}
      {onlyTheEnd && (
        <Alert severity="info" data-testid="draft-yaml-end-only">
          {t('widgets.pipelineAiDraft.review.yamlEndOnly', 'The only difference is at the very end of the text (the last line break).')}
        </Alert>
      )}
      <Box dir="ltr" sx={{ unicodeBidi: 'isolate' }}>
        <DiffView parts={parts} data-testid="draft-yaml-diff" />
      </Box>
    </Section>
  );
}

/** Takes focus when the review appears, so a keyboard or screen-reader user starts at its top and not wherever the button they pressed was. */
function ReviewHeading(): ReactNode {
  const ref = useRef<HTMLHeadingElement>(null);
  useEffect(() => ref.current?.focus(), []);
  return (
    <Typography component="h2" variant="headingMedium" tabIndex={-1} ref={ref} data-testid="draft-review-heading" sx={{ outline: 'none' }}>
      {t('widgets.pipelineAiDraft.review.heading', 'Review the draft')}
    </Typography>
  );
}

export function PipelineDraftReview({ draft, baseInstructions, acknowledgements }: PipelineDraftReviewProps): ReactNode {
  const done = draft.reach.filter((item) => acknowledgements.acknowledged.has(item.id)).length;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="pipeline-draft-review">
      <ReviewHeading />
      <Alert severity="info">{t('widgets.pipelineAiDraft.review.modelNotice', 'The model wrote this draft. Read it before you apply it.')}</Alert>
      {containsInvisible(draft) && (
        <Alert severity="warning" data-testid="draft-invisible-warning">
          {t(
            'widgets.pipelineAiDraft.review.invisible',
            'This draft contains characters that cannot be seen, such as zero-width or direction-changing characters. They are shown as markers like ⟦U+200B⟧. Check that each one belongs there before you apply the draft.',
          )}
        </Alert>
      )}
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
            {draft.warnings.map((warning, index) => (
              // The same warning may be given twice for one node, so the position is part of the key.
              <Typography key={`${String(index)}|${warning.code}|${warning.node_id ?? ''}`} component="li" variant="bodySmall" sx={{ wordBreak: 'break-word' }}>
                <strong>{warning.code}</strong>
                {warning.node_id === undefined ? null : <> · <SafeText>{warning.node_id}</SafeText></>}
                {' · '}
                <SafeText>{warning.message}</SafeText>
              </Typography>
            ))}
          </Box>
        </Section>
      )}
      <YamlDiffSection base={baseInstructions} draft={draft.instructions} />
    </Box>
  );
}

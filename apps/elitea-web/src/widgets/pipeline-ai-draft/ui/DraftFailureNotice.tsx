import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { DraftStreamFailure } from '@elitea/client-core/agent-builder';

import { t } from '@/shared/i18n';

import { markInvisible } from '../model/invisibleText';
import { failureIssues, failureKind, type DraftFailureKind } from '../model/pipelineDraftFailure';

/**
 * One state for each way a click ends without a draft. Nothing is kept in any
 * of them, and the text says so where it matters. The rules a refused draft
 * broke are listed by code and node, as the server named them.
 */
export interface DraftFailureNoticeProps {
  readonly failure: DraftStreamFailure;
}

const MESSAGE: Readonly<Record<DraftFailureKind, () => string>> = {
  baseUnreadable: () =>
    t(
      'widgets.pipelineAiDraft.failure.baseUnreadable',
      'The saved pipeline is not valid, so it cannot be edited with AI. No model was called and nothing was changed. Fix the pipeline in the editor and save it first.',
    ),
  selectFewer: () =>
    t(
      'widgets.pipelineAiDraft.failure.selectFewer',
      'The selected nodes are too much text to send, or more than 128 are selected. Nothing was changed. Close this window, select fewer nodes (at most 128) on the canvas, then open Edit with AI again.',
    ),
  moved: () =>
    t(
      'widgets.pipelineAiDraft.failure.moved',
      'The saved pipeline changed after this editor loaded it. Reload the page to get the latest version (unsaved changes in the editor are lost), then try again. Nothing was changed.',
    ),
  unpatchable: () =>
    t(
      'widgets.pipelineAiDraft.failure.unpatchable',
      'The saved text of this pipeline is written in a form that AI cannot change safely (anchors, merge keys, several documents or nodes written on one line). Edit it in the editor instead. Nothing was changed.',
    ),
  schemaUnavailable: () =>
    t('widgets.pipelineAiDraft.failure.schemaUnavailable', 'The server could not load the pipeline rules. Try again in a moment, and tell an administrator if it keeps happening.'),
  published: () =>
    t('widgets.pipelineAiDraft.failure.published', 'This version is published and cannot be edited. Make a draft version first, then edit that one.'),
  invalid: () =>
    t(
      'widgets.pipelineAiDraft.failure.invalid',
      'The model did not make a valid pipeline, even after one more try. Nothing was kept.',
    ),
  cutOff: () =>
    t('widgets.pipelineAiDraft.failure.cutOff', "The model's answer was cut off before it was complete. Nothing was kept. Try asking for a smaller change."),
  unparseable: () =>
    t(
      'widgets.pipelineAiDraft.failure.unparseable',
      "The model's answer could not be read as a pipeline. Nothing was kept. Try again, or say it in other words.",
    ),
  credentials: () =>
    t(
      'widgets.pipelineAiDraft.failure.credentials',
      'The request or the draft contains a password, key or token. Remove it and refer to a saved secret by its name instead.',
    ),
  outOfScope: () =>
    t(
      'widgets.pipelineAiDraft.failure.outOfScope',
      'This pipeline is too large to send whole, or the draft changed a node the model was not shown. Close this window, select the nodes to change on the canvas (click a node, or hold Shift and click several), then open Edit with AI again.',
    ),
  tooMany: () => t('widgets.pipelineAiDraft.failure.tooMany', 'The draft changes more than 16 nodes. Ask for a smaller change.'),
  request: () => t('widgets.pipelineAiDraft.failure.request', 'The request is not complete. Describe what you want and try again.'),
  budget: () => t('widgets.pipelineAiDraft.failure.budget', "This project's AI budget for the period is used up. Nothing was drafted."),
  unavailable: () => t('widgets.pipelineAiDraft.failure.unavailable', 'AI drafts are not available on this deployment.'),
  gateway: () => t('widgets.pipelineAiDraft.failure.gateway', 'The AI service did not answer. Try again in a moment.'),
  notFound: () => t('widgets.pipelineAiDraft.failure.notFound', 'The pipeline or its version was not found, or you cannot see it.'),
  forbidden: () => t('widgets.pipelineAiDraft.failure.forbidden', 'You may not draft changes for this pipeline.'),
  streamCut: () => t('widgets.pipelineAiDraft.failure.streamCut', 'The connection closed before the draft was complete. Nothing was kept. Try again.'),
  network: () => t('widgets.pipelineAiDraft.failure.network', 'The request did not reach the server. Check your connection and try again.'),
  other: () => t('widgets.pipelineAiDraft.failure.other', 'The draft could not be made.'),
};

/** A conflict is a fact about the saved version, not a fault of the request. */
const WARNING_KINDS: ReadonlySet<DraftFailureKind> = new Set(['selectFewer', 'baseUnreadable', 'unpatchable', 'moved', 'published', 'outOfScope', 'tooMany', 'request']);

export function DraftFailureNotice({ failure }: DraftFailureNoticeProps): ReactNode {
  const kind = failureKind(failure);
  const issues = failureIssues(failure);
  return (
    <Alert severity={WARNING_KINDS.has(kind) ? 'warning' : 'error'} data-testid="draft-failure" data-failure-kind={kind} sx={{ marginTop: 1 }}>
      <Typography variant="bodyMedium">{MESSAGE[kind]()}</Typography>
      {kind === 'other' && failure.message !== '' && (
        <Typography variant="bodySmall" sx={{ marginTop: 0.5 }}>
          {failure.message}
        </Typography>
      )}
      {issues.length > 0 && (
        <Box sx={{ marginTop: 1 }}>
          <Typography variant="labelMedium">{t('widgets.pipelineAiDraft.failure.issuesTitle', 'Rules that failed')}</Typography>
          <Box component="ul" data-testid="draft-failure-issues" sx={{ margin: 0, paddingLeft: 2.5 }}>
            {issues.map((issue, index) => (
              <Typography
                key={`${String(index)}|${issue.code}|${issue.node_id ?? ''}|${issue.field ?? ''}|${issue.message}`}
                component="li"
                variant="bodySmall"
                sx={{ wordBreak: 'break-word' }}
              >
                <strong>{issue.code}</strong>
                {issue.node_id === undefined ? '' : ` · ${t('widgets.pipelineAiDraft.failure.issueNode', 'Node {{node}}', { node: markInvisible(issue.node_id) })}`}
                {` · ${markInvisible(issue.message)}`}
              </Typography>
            ))}
          </Box>
        </Box>
      )}
    </Alert>
  );
}

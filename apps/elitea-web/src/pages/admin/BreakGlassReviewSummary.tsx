/**
 * The head of a break-glass review (ADR-0059 decision 5, "Review after use";
 * R3.11, issue 2542): who held the elevation, at which level, on which path,
 * why, from when to when; the reviewers recorded when it ended and any change
 * made to one of them while the review was pending; and, once written, the
 * attestation.
 *
 * An `unreviewed_no_reviewer` elevation is shown read-only: a global
 * administrator acknowledges it with the operator command, not here.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Paper from '@mui/material/Paper';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { ElevationReview, ElevationReviewAttestation } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { formatTimestamp } from './auditFormat';
import { elevationLevelLabel, elevationReasonLabel } from './breakGlassCopy';
import {
  elevationEndLabel,
  elevationPathLabel,
  elevationStateLabel,
  reviewOutcomeLabel,
  reviewerChangeLabel,
} from './breakGlassReviewCopy';

function Fact({ label, value, testId }: { readonly label: string; readonly value: string; readonly testId?: string }) {
  return (
    <Box sx={{ minWidth: 0 }}>
      <Typography variant="bodySmall" color="role.text" component="p">
        {label}
      </Typography>
      <Typography variant="bodyMedium" component="p" sx={{ overflowWrap: 'anywhere' }} data-testid={testId}>
        {value}
      </Typography>
    </Box>
  );
}

const factsSx = {
  display: 'grid',
  gridTemplateColumns: 'repeat(auto-fill, minmax(12rem, 1fr))',
  gap: 1.5,
} as const;

function ElevationFacts({ review }: { readonly review: ElevationReview }) {
  const { elevation } = review;
  return (
    <Paper variant="outlined" sx={{ padding: 2 }} data-testid="break-glass-review-elevation">
      <Stack spacing={1.5}>
        <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, alignItems: 'center' }}>
          <Typography variant="headingSmall" component="h2" sx={{ overflowWrap: 'anywhere' }}>
            {elevation.person.name || elevation.person.email}
          </Typography>
          <Chip size="small" label={elevationStateLabel(elevation.state)} data-testid="break-glass-review-state" />
        </Box>
        <Typography variant="bodyMedium" sx={{ overflowWrap: 'anywhere', whiteSpace: 'pre-wrap' }}>
          {elevation.reason ?? t('pages.admin.breakGlass.request.reasonWithheld', 'The reason is not shown to you.')}
        </Typography>
        <Box sx={factsSx}>
          <Fact
            label={t('pages.admin.breakGlass.review.level', 'Level')}
            value={elevationLevelLabel(elevation.level ?? '')}
          />
          <Fact
            label={t('pages.admin.breakGlass.review.path', 'Path')}
            value={elevationPathLabel(elevation.path)}
            testId="break-glass-review-path"
          />
          <Fact
            label={t('pages.admin.breakGlass.review.reasonCode', 'Reason')}
            value={elevationReasonLabel(elevation.reason_code)}
          />
          <Fact
            label={t('pages.admin.breakGlass.review.ticket', 'Ticket')}
            value={elevation.ticket ?? t('pages.admin.breakGlass.request.noTicket', 'none')}
          />
          <Fact
            label={t('pages.admin.breakGlass.review.approver', 'Approver')}
            value={elevation.approver?.name ?? elevationPathLabel(elevation.path)}
          />
          <Fact
            label={t('pages.admin.breakGlass.review.started', 'Started')}
            value={formatTimestamp(elevation.started_at)}
          />
          <Fact label={t('pages.admin.breakGlass.review.ended', 'Ended')} value={formatTimestamp(elevation.ended_at)} />
          <Fact
            label={t('pages.admin.breakGlass.review.endReason', 'Why it ended')}
            value={elevation.end_reason === null ? '—' : elevationEndLabel(elevation.end_reason)}
          />
        </Box>
      </Stack>
    </Paper>
  );
}

function Reviewers({ review }: { readonly review: ElevationReview }) {
  return (
    <Stack spacing={1} component="section" data-testid="break-glass-review-reviewers">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.breakGlass.review.reviewers', 'Reviewers')}
      </Typography>
      <Typography variant="bodySmall" color="role.text">
        {review.reviewers.length === 0
          ? t(
              'pages.admin.breakGlass.review.noReviewers',
              'Nobody independent could review this elevation when it ended.',
            )
          : t('pages.admin.breakGlass.review.reviewersRecorded', 'Recorded when the elevation ended: {{names}}.', {
              names: review.reviewers.map((person) => person.name || person.email).join(', '),
            })}
      </Typography>
      {review.reviewer_changes.map((change) => (
        <Alert
          key={`${String(change.person.id)}-${change.at}`}
          severity="warning"
          data-testid="break-glass-review-reviewer-change"
        >
          {t(
            'pages.admin.breakGlass.review.reviewerChanged',
            '{{person}}: {{action}} by {{actor}} on {{at}} while the review was pending. They can still review it.',
            {
              person: change.person.name || change.person.email,
              action: reviewerChangeLabel(change.action),
              actor: change.actor.name || change.actor.email,
              at: formatTimestamp(change.at),
            },
          )}
        </Alert>
      ))}
    </Stack>
  );
}

function Attestation({ review }: { readonly review: ElevationReviewAttestation }) {
  return (
    <Alert
      severity={review.outcome === 'unauthorized' ? 'error' : 'success'}
      data-testid="break-glass-review-attestation"
      data-outcome={review.outcome}
    >
      <Stack spacing={0.5}>
        <span>
          {t('pages.admin.breakGlass.review.recorded', '{{outcome}}, recorded by {{reviewer}} on {{at}}.', {
            outcome: reviewOutcomeLabel(review.outcome),
            reviewer: review.reviewer.name || review.reviewer.email,
            at: formatTimestamp(review.reviewed_at),
          })}
        </span>
        {review.note === null || review.note === '' ? null : (
          <Box component="span" sx={{ whiteSpace: 'pre-wrap' }}>
            {review.note}
          </Box>
        )}
        {review.replacement_issued === null ? null : (
          <span data-testid="break-glass-review-replacement">
            {review.replacement_issued
              ? t('pages.admin.breakGlass.review.replacementYes', 'A replacement sealed credential was issued.')
              : t('pages.admin.breakGlass.review.replacementNo', 'No replacement sealed credential was issued.')}
          </span>
        )}
      </Stack>
    </Alert>
  );
}

export function BreakGlassReviewSummary({ review }: { readonly review: ElevationReview }): ReactNode {
  return (
    <Stack spacing={2}>
      <ElevationFacts review={review} />
      {review.elevation.state === 'unreviewed_no_reviewer' ? (
        <Alert severity="warning" data-testid="break-glass-review-unreviewed">
          {t(
            'pages.admin.breakGlass.review.unreviewed',
            'Nobody independent reviewed this elevation by its deadline, and the record keeps saying so. A global administrator acknowledges it with a note through the operator command.',
          )}
        </Alert>
      ) : null}
      {review.review === null ? null : <Attestation review={review.review} />}
      <Reviewers review={review} />
    </Stack>
  );
}

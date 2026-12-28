/**
 * Console › Security › Break-glass › one review (ADR-0059 decision 5, "Review
 * after use"; R3.11, issue 2542), at `/break-glass/reviews/$elevationId`.
 *
 * Every ended elevation is reviewed by a person who was not involved. The
 * page puts on one screen what the reviewer needs: the elevation, its
 * reviewers, the changes made under it (identity trust repaired on the
 * sealed path first, then the flagged ones), the provisional grants with a
 * confirm control each, the outcome form and, after `unauthorized`, the
 * revert list.
 *
 * The route (`GET .../review`) refuses the holder, the requester and the
 * approver (`elevation_reviewer_involved`): for them the page says why and
 * shows the outcome control disabled. Whether anyone else may record the
 * review is the route's `can_review`.
 */
import { useState, type ReactNode } from 'react';

import { Link as RouterLink, useParams } from '@tanstack/react-router';

import Alert from '@mui/material/Alert';
import LinearProgress from '@mui/material/LinearProgress';
import Link from '@mui/material/Link';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { ElevationReview } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { useAdminWritable } from './adminWriteAccess';
import { ADMIN_ITEM } from './adminItemIds';
import { BreakGlassReviewChanges } from './BreakGlassReviewChanges';
import { BreakGlassReviewForm } from './BreakGlassReviewForm';
import { BreakGlassReviewSummary } from './BreakGlassReviewSummary';
import { BreakGlassRevertTable } from './BreakGlassReverts';
import { elevationFailureReason, elevationRefusalCode } from './api/adminBreakGlassApi';
import { useElevationReview, useRecordElevationReview } from './api/adminBreakGlassReviewApi';

/** Why the caller cannot record this review, or `undefined` when they can. */
function blockedReason(review: ElevationReview): string | undefined {
  if (review.can_review) return undefined;
  if (review.review !== null) {
    return t(
      'pages.admin.breakGlass.review.blocked.reviewed',
      'This elevation is reviewed. The outcome cannot change.',
    );
  }
  if (review.elevation.state !== 'review_pending') {
    return t('pages.admin.breakGlass.review.blocked.notPending', 'This elevation does not wait for a review.');
  }
  return t(
    'pages.admin.breakGlass.review.blocked.notReviewer',
    'You were not among the reviewers recorded when the elevation ended, so you can read this review but not record it.',
  );
}

function Reverts({ review }: { readonly review: ElevationReview }) {
  if (review.reverts.length === 0 && review.review?.outcome !== 'unauthorized') return null;
  return (
    <Stack spacing={1} component="section" data-testid="break-glass-review-reverts">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.breakGlass.reverts.title', 'Revert list')}
      </Typography>
      <Typography variant="bodySmall" color="role.text">
        {t(
          'pages.admin.breakGlass.review.revertsHelp',
          'The review found the elevation unauthorized. The platform administrators undo each flagged change and mark it handled.',
        )}
      </Typography>
      {review.reverts.length === 0 ? (
        <Typography variant="bodySmall">{t('pages.admin.breakGlass.reverts.empty', 'Nothing to revert.')}</Typography>
      ) : (
        <BreakGlassRevertTable rows={review.reverts} />
      )}
    </Stack>
  );
}

interface LoadedReviewProps {
  readonly elevationId: string;
  readonly review: ElevationReview;
  /** When the page's read of the review last answered (react-query's `dataUpdatedAt`). */
  readonly readAt: number;
  readonly offset: number;
  readonly onOffset: (offset: number) => void;
}

function LoadedReview({ elevationId, review, readAt, offset, onOffset }: LoadedReviewProps): ReactNode {
  const access = useAdminWritable(ADMIN_ITEM.breakGlass);
  const record = access.guard(useRecordElevationReview(elevationId));
  // The answer is the review as the route reads it: shown until a read made
  // after it catches up, so the form never re-opens in between.
  const shown = record.data !== undefined && readAt < record.submittedAt ? record.data : review;
  const sealed = shown.elevation.path === 'sealed';
  return (
    <Stack spacing={3}>
      <BreakGlassReviewSummary review={shown} />
      <BreakGlassReviewChanges changes={shown.changes} sealed={sealed} offset={offset} onOffset={onOffset} />
      <BreakGlassReviewForm
        // A recorded review starts a fresh, disabled form.
        key={shown.review === null ? 'open' : 'recorded'}
        grants={shown.provisional_grants}
        sealed={sealed}
        blocked={blockedReason(shown)}
        busy={record.isPending}
        error={record.isError ? elevationFailureReason(record.error) : undefined}
        onSubmit={(body) => record.mutate(body)}
      />
      <Reverts review={shown} />
    </Stack>
  );
}

function ReviewBody({ elevationId }: { readonly elevationId: string }): ReactNode {
  const [offset, setOffset] = useState(0);
  const review = useElevationReview(elevationId, offset);
  if (review.data !== undefined) {
    return (
      <LoadedReview
        elevationId={elevationId}
        review={review.data}
        readAt={review.dataUpdatedAt}
        offset={offset}
        onOffset={setOffset}
      />
    );
  }
  if (review.isPending) return <LinearProgress />;
  if (elevationRefusalCode(review.error) === 'elevation_reviewer_involved') {
    // The holder, the requester and the approver: no review to read, and no outcome to record.
    return (
      <BreakGlassReviewForm
        grants={undefined}
        sealed={false}
        blocked={elevationFailureReason(review.error)}
        busy={false}
        error={undefined}
        onSubmit={() => undefined}
      />
    );
  }
  return (
    <Alert severity="error" data-testid="break-glass-review-load-error">
      {elevationFailureReason(review.error)}
    </Alert>
  );
}

function BreakGlassReviewPage(): ReactNode {
  // The route's one parameter (`router.tsx`).
  const { elevationId } = useParams({ strict: false }) as { readonly elevationId?: string };
  return (
    <DrawerPage sx={{ padding: { xs: 2, sm: 3 }, gap: 2 }} data-testid="break-glass-review">
      <Typography variant="headingLarge" component="h1">
        {t('pages.admin.breakGlass.review.title', 'Break-glass review')}
      </Typography>
      <AdminViewOnlyNotice />
      {elevationId === undefined ? null : <ReviewBody key={elevationId} elevationId={elevationId} />}
      <Link component={RouterLink} to="/security/break-glass" data-testid="break-glass-review-back">
        {t('pages.admin.breakGlass.review.back', 'All elevations')}
      </Link>
    </DrawerPage>
  );
}

export function AdminBreakGlassReview(): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.breakGlass}>
      <BreakGlassReviewPage />
    </AdminWritable>
  );
}

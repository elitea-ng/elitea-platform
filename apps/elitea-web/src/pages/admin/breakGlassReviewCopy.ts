/**
 * The words of the break-glass review (ADR-0059 decision 5, "Review after
 * use"; R3.11, issue 2542): the states of an elevation, its paths, why it
 * ended, the two outcomes and the reviewer changes. The codes are the
 * ledger's (`internal/adminaccess/elevation.go`, `elevation_review.go`); an
 * unknown code reads as itself, never as nothing.
 */
import { t } from '@/shared/i18n';

const STATES: Readonly<Record<string, () => string>> = {
  requested: () => t('pages.admin.breakGlass.state.requested', 'Waiting for approval'),
  approved: () => t('pages.admin.breakGlass.state.approved', 'Approved, not started'),
  denied: () => t('pages.admin.breakGlass.state.denied', 'Denied'),
  request_expired: () => t('pages.admin.breakGlass.state.requestExpired', 'Expired unanswered'),
  active: () => t('pages.admin.breakGlass.state.active', 'Active'),
  ended: () => t('pages.admin.breakGlass.state.ended', 'Ended'),
  expired: () => t('pages.admin.breakGlass.state.expired', 'Ran out'),
  review_pending: () => t('pages.admin.breakGlass.state.reviewPending', 'Waiting for review'),
  reviewed: () => t('pages.admin.breakGlass.state.reviewed', 'Reviewed'),
  unreviewed_no_reviewer: () => t('pages.admin.breakGlass.state.unreviewedNoReviewer', 'No independent reviewer'),
};

export function elevationStateLabel(state: string): string {
  return STATES[state]?.() ?? state;
}

/** The states whose elevation has a review to open: it ended and its reviewers were recorded. */
export const REVIEWABLE_STATES: ReadonlySet<string> = new Set(['review_pending', 'reviewed', 'unreviewed_no_reviewer']);

const PATHS: Readonly<Record<string, () => string>> = {
  approved: () => t('pages.admin.breakGlass.path.approved', 'Approved by a second person'),
  self: () => t('pages.admin.breakGlass.path.self', 'Approval switched off'),
  sealed: () => t('pages.admin.breakGlass.path.sealed', 'Sealed sign-in'),
};

export function elevationPathLabel(path: string): string {
  return PATHS[path]?.() ?? path;
}

const END_REASONS: Readonly<Record<string, () => string>> = {
  holder: () => t('pages.admin.breakGlass.end.holder', 'Ended by the holder'),
  approver: () => t('pages.admin.breakGlass.end.approver', 'Ended by an approver'),
  operator: () => t('pages.admin.breakGlass.end.operator', 'Ended by an operator'),
  expired: () => t('pages.admin.breakGlass.end.expired', 'Its time ran out'),
  logout: () => t('pages.admin.breakGlass.end.logout', 'The holder signed out'),
  session_revoked: () => t('pages.admin.breakGlass.end.sessionRevoked', 'The session was revoked'),
  user_suspended: () => t('pages.admin.breakGlass.end.userSuspended', 'The holder was suspended'),
  user_deleted: () => t('pages.admin.breakGlass.end.userDeleted', 'The holder was deleted'),
  scim_deactivated: () => t('pages.admin.breakGlass.end.scimDeactivated', 'The holder was deactivated by SCIM'),
};

export function elevationEndLabel(reason: string): string {
  return END_REASONS[reason]?.() ?? reason;
}

export function reviewOutcomeLabel(outcome: string): string {
  switch (outcome) {
    case 'justified':
      return t('pages.admin.breakGlass.review.outcome.justified', 'Justified');
    case 'unauthorized':
      return t('pages.admin.breakGlass.review.outcome.unauthorized', 'Unauthorized');
    default:
      return outcome;
  }
}

export function reviewerChangeLabel(action: string): string {
  switch (action) {
    case 'role_removed':
      return t('pages.admin.breakGlass.review.reviewerChange.roleRemoved', 'review role removed');
    case 'suspended':
      return t('pages.admin.breakGlass.review.reviewerChange.suspended', 'suspended');
    case 'deleted':
      return t('pages.admin.breakGlass.review.reviewerChange.deleted', 'deleted');
    default:
      return action;
  }
}

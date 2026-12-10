/**
 * How one entry of the access history reads as a row (ADR-0059 decision 8;
 * R3.17, issue 2621; R4.3, issue 3188). The server's union of four kinds becomes one shape the
 * table renders. Every word for a server value falls back to the value as the
 * server wrote it, and an entry of a kind a later server adds still has a row:
 * nothing the server counted is dropped.
 */
import type {
  AdministrationAccessHistoryEntry,
  AdministrationAccessReviewExportEntry,
  AdministrationCentralOverrideEntry,
  AdministrationElevationHistoryEntry,
  AdministrationRoleGrant,
} from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { adminRoleLabel } from './adminRoleCopy';
import { reasonCodeLabel } from './adminReasonCodeLabel';
import type { AccessHistoryPerson } from './api/adminAccessHistoryApi';

/** A line under a row's text; `timed` marks one that holds a time. */
export interface AccessHistoryLine {
  readonly text: string;
  readonly timed?: boolean;
}

export interface AccessHistoryRow {
  readonly key: string;
  /** One of `AccessHistoryKind`, or the word of a kind this build does not know. */
  readonly kind: string;
  /** RFC 3339, as the server wrote it; empty when the entry has none. */
  readonly at: string;
  /** Whom the entry is about; null for a central override, which is about a project. */
  readonly subject: AccessHistoryPerson | null;
  readonly subjectText: string | null;
  readonly change: string;
  readonly details: readonly AccessHistoryLine[];
  /** Who did it; null when no person did (bootstrap, migration). */
  readonly actor: AccessHistoryPerson | null;
  /**
   * The person the server's person filter keeps this entry for: the account
   * whose role changed, the person elevated, or the writer of a central
   * override. Never a grant's actor or an elevation's other people.
   */
  readonly filterPerson: AccessHistoryPerson | null;
  readonly source: string;
  readonly reason: readonly string[];
}

function labelled(labels: Readonly<Record<string, () => string>>, value: string): string {
  return labels[value]?.() ?? value;
}

export function kindLabel(kind: string): string {
  return labelled(
    {
      role_grant: () => t('pages.admin.accessHistory.kind.roleGrant', 'Role change'),
      elevation: () => t('pages.admin.accessHistory.kind.elevation', 'Elevation'),
      central_override: () => t('pages.admin.accessHistory.kind.centralOverride', 'Central override'),
      access_review_export: () => t('pages.admin.accessHistory.kind.accessReviewExport', 'Access review export'),
    },
    kind,
  );
}

const SOURCES: Readonly<Record<string, () => string>> = {
  console: () => t('pages.admin.accessHistory.source.console', 'Console'),
  api: () => t('pages.admin.accessHistory.source.api', 'Token or API client'),
  scim: () => t('pages.admin.accessHistory.source.scim', 'SCIM'),
  migration: () => t('pages.admin.accessHistory.source.migration', 'Migration'),
  bootstrap: () => t('pages.admin.accessHistory.source.bootstrap', 'First sign-in (bootstrap)'),
  operator: () => t('pages.admin.accessHistory.source.operator', 'Operator command'),
  review: () => t('pages.admin.accessHistory.source.review', 'Break-glass review'),
};

const PATHS: Readonly<Record<string, () => string>> = {
  approved: () => t('pages.admin.accessHistory.path.approved', 'Approval by a second person'),
  self: () => t('pages.admin.accessHistory.path.self', 'Approval switched off'),
  sealed: () => t('pages.admin.accessHistory.path.sealed', 'Sealed credential'),
};

const STATES: Readonly<Record<string, () => string>> = {
  requested: () => t('pages.admin.accessHistory.state.requested', 'requested'),
  approved: () => t('pages.admin.accessHistory.state.approved', 'approved, not started'),
  denied: () => t('pages.admin.accessHistory.state.denied', 'denied'),
  request_expired: () => t('pages.admin.accessHistory.state.requestExpired', 'request expired'),
  active: () => t('pages.admin.accessHistory.state.active', 'active'),
  ended: () => t('pages.admin.accessHistory.state.ended', 'ended'),
  expired: () => t('pages.admin.accessHistory.state.expired', 'expired'),
  review_pending: () => t('pages.admin.accessHistory.state.reviewPending', 'awaiting review'),
  reviewed: () => t('pages.admin.accessHistory.state.reviewed', 'reviewed'),
  unreviewed_no_reviewer: () => t('pages.admin.accessHistory.state.unreviewed', 'not reviewed, no reviewer'),
};

const END_REASONS: Readonly<Record<string, () => string>> = {
  holder: () => t('pages.admin.accessHistory.end.holder', 'by the holder'),
  approver: () => t('pages.admin.accessHistory.end.approver', 'by an approver'),
  operator: () => t('pages.admin.accessHistory.end.operator', 'by an operator command'),
  expired: () => t('pages.admin.accessHistory.end.expired', 'time ran out'),
  logout: () => t('pages.admin.accessHistory.end.logout', 'sign-out'),
  session_revoked: () => t('pages.admin.accessHistory.end.sessionRevoked', 'session revoked'),
  user_suspended: () => t('pages.admin.accessHistory.end.userSuspended', 'account suspended'),
  user_deleted: () => t('pages.admin.accessHistory.end.userDeleted', 'account deleted'),
  scim_deactivated: () => t('pages.admin.accessHistory.end.scimDeactivated', 'deactivated by SCIM'),
};

/** A day and time in the viewer's locale and time zone. */
export function historyTime(at: string): string {
  return new Date(at).toLocaleString();
}

function line(text: string): AccessHistoryLine {
  return { text };
}

function timedLine(text: string): AccessHistoryLine {
  return { text, timed: true };
}

/** A person by name, else address, else id: a deleted account keeps only the id. */
function person(id: number, name: string | null, email: string | null): AccessHistoryPerson {
  return { id, label: name || email || t('pages.admin.accessHistory.userId', 'User #{{id}}', { id }) };
}

function optionalPerson(id: number | null, name: string | null, email: string | null): AccessHistoryPerson | null {
  return id === null ? null : person(id, name, email);
}

function grantRow(entry: AdministrationRoleGrant): AccessHistoryRow {
  const values = { role: entry.role_name };
  const subject = person(entry.user_id, entry.user_name, entry.user_email);
  return {
    key: `role_grant-${entry.id}`,
    kind: 'role_grant',
    at: entry.occurred_at,
    subject,
    filterPerson: subject,
    subjectText: null,
    change:
      entry.action === 'revoked'
        ? t('pages.admin.accessHistory.change.revoked', 'Removed the role {{role}}', values)
        : t('pages.admin.accessHistory.change.granted', 'Assigned the role {{role}}', values),
    details: entry.source_ref === null ? [] : [line(entry.source_ref)],
    actor: optionalPerson(entry.actor_user_id, entry.actor_name, entry.actor_email),
    source: labelled(SOURCES, entry.source),
    reason: entry.reason === null ? [] : [entry.reason],
  };
}

/** The steps an elevation has taken: who answered it, when it ran, and its review. */
function elevationSteps(entry: AdministrationElevationHistoryEntry): AccessHistoryLine[] {
  const steps = [
    timedLine(
      t('pages.admin.accessHistory.step.requested', 'Requested {{at}}', { at: historyTime(entry.requested_at) }),
    ),
  ];
  const answered = optionalPerson(entry.approver_user_id, entry.approver_name, entry.approver_email);
  if (answered !== null) {
    steps.push(line(t('pages.admin.accessHistory.step.answered', 'Answered by {{who}}', { who: answered.label })));
  }
  if (entry.started_at !== null) {
    steps.push(
      timedLine(t('pages.admin.accessHistory.step.started', 'Started {{at}}', { at: historyTime(entry.started_at) })),
    );
  }
  if (entry.ended_at !== null) {
    steps.push(
      timedLine(
        t('pages.admin.accessHistory.step.ended', 'Ended {{at}}: {{why}}', {
          at: historyTime(entry.ended_at),
          why: labelled(END_REASONS, entry.end_reason ?? ''),
        }),
      ),
    );
  }
  if (entry.review_state !== null) {
    steps.push(
      line(
        t('pages.admin.accessHistory.step.review', 'Review: {{state}}', {
          state: labelled(STATES, entry.review_state),
        }),
      ),
    );
  }
  return steps;
}

function elevationRow(entry: AdministrationElevationHistoryEntry): AccessHistoryRow {
  const state = labelled(STATES, entry.state);
  const subject = person(entry.user_id, entry.user_name, entry.user_email);
  return {
    key: `elevation-${entry.id}`,
    kind: 'elevation',
    at: entry.occurred_at,
    subject,
    filterPerson: subject,
    subjectText: null,
    change:
      entry.level === null
        ? t('pages.admin.accessHistory.change.elevation', 'Break-glass elevation: {{state}}', { state })
        : t('pages.admin.accessHistory.change.elevationAt', 'Break-glass elevation to {{level}}: {{state}}', {
            level: adminRoleLabel(entry.level),
            state,
          }),
    details: elevationSteps(entry),
    actor: person(entry.actor_user_id, entry.actor_name, entry.actor_email),
    source: labelled(PATHS, entry.path),
    // The server sends the text to a break-glass reviewer only.
    reason: [
      reasonCodeLabel(entry.reason_code),
      entry.reason ?? t('pages.admin.accessHistory.reasonWithheld', 'The text is shown to a break-glass reviewer.'),
    ],
  };
}

function overrideRow(entry: AdministrationCentralOverrideEntry): AccessHistoryRow {
  const elevated =
    entry.elevation_id === null ? [] : [line(t('pages.admin.accessHistory.underElevation', 'Made under an elevation'))];
  const writer = optionalPerson(entry.actor_user_id, entry.actor_name, entry.actor_email);
  return {
    key: `central_override-${entry.id}`,
    kind: 'central_override',
    at: entry.occurred_at,
    subject: null,
    subjectText:
      entry.project_id === null
        ? null
        : t('pages.admin.accessHistory.project', 'Project {{id}}', { id: entry.project_id }),
    change: t('pages.admin.accessHistory.change.override', 'Changed a project they are not a member of'),
    details: [line(entry.action), ...elevated],
    actor: writer,
    filterPerson: writer,
    source: entry.source === null ? '' : labelled(SOURCES, entry.source),
    reason: entry.reason_code === null ? [] : [reasonCodeLabel(entry.reason_code)],
  };
}

const REVIEW_SETS: Readonly<Record<string, () => string>> = {
  role_holders: () => t('pages.admin.accessHistory.reviewSet.roleHolders', 'Role holders'),
  role_history: () => t('pages.admin.accessHistory.reviewSet.roleHistory', 'Role changes'),
  tokens: () => t('pages.admin.accessHistory.reviewSet.tokens', 'Tokens'),
  elevations: () => t('pages.admin.accessHistory.reviewSet.elevations', 'Elevations'),
};

/** The period of an export, each open end said so. */
function reviewPeriod(entry: AdministrationAccessReviewExportEntry): AccessHistoryLine {
  const open = t('pages.admin.accessHistory.periodOpen', 'open');
  return timedLine(
    t('pages.admin.accessHistory.period', 'Period: {{from}} to {{to}}', {
      from: entry.period_from === null ? open : historyTime(entry.period_from),
      to: entry.period_to === null ? open : historyTime(entry.period_to),
    }),
  );
}

function accessReviewRow(entry: AdministrationAccessReviewExportEntry): AccessHistoryRow {
  const runner = optionalPerson(entry.actor_user_id, entry.actor_name, entry.actor_email);
  const sets = entry.sets.map((count) =>
    line(
      t('pages.admin.accessHistory.reviewSetRows', '{{set}}: {{count}} rows', {
        set: labelled(REVIEW_SETS, count.set),
        count: count.rows,
      }),
    ),
  );
  return {
    key: `access_review_export-${entry.id}`,
    kind: 'access_review_export',
    at: entry.occurred_at,
    subject: null,
    subjectText: null,
    change:
      entry.format === null
        ? t('pages.admin.accessHistory.change.accessReview', 'Exported the access review')
        : t('pages.admin.accessHistory.change.accessReviewAs', 'Exported the access review as {{format}}', {
            format: entry.format.toUpperCase(),
          }),
    details: [...sets, reviewPeriod(entry)],
    actor: runner,
    filterPerson: runner,
    source: entry.source === null ? '' : labelled(SOURCES, entry.source),
    reason: [],
  };
}

/** The row of an entry of a kind a later server added: what every entry has, and no more. */
function unknownRow(entry: {
  readonly kind?: unknown;
  readonly id?: unknown;
  readonly occurred_at?: unknown;
}): AccessHistoryRow {
  const kind = String(entry.kind);
  return {
    key: `${kind}-${String(entry.id)}`,
    kind,
    at: typeof entry.occurred_at === 'string' ? entry.occurred_at : '',
    subject: null,
    subjectText: null,
    change: t(
      'pages.admin.accessHistory.change.unknown',
      'This version of the console cannot show this entry. Reload the page.',
    ),
    details: [],
    actor: null,
    filterPerson: null,
    source: '',
    reason: [],
  };
}

export function accessHistoryRow(entry: AdministrationAccessHistoryEntry): AccessHistoryRow {
  switch (entry.kind) {
    case 'role_grant':
      return grantRow(entry);
    case 'elevation':
      return elevationRow(entry);
    case 'central_override':
      return overrideRow(entry);
    case 'access_review_export':
      return accessReviewRow(entry);
    default:
      return unknownRow(entry);
  }
}

/**
 * The choices of the person filter: the chosen person, the role holders and the
 * people the filter keeps a loaded row for, once each, by label.
 */
export function accessHistoryPeople(
  chosen: AccessHistoryPerson | null,
  holders: readonly AccessHistoryPerson[],
  rows: readonly AccessHistoryRow[],
): readonly AccessHistoryPerson[] {
  const byId = new Map<number, AccessHistoryPerson>();
  for (const candidate of [chosen, ...holders, ...rows.map((row) => row.filterPerson)]) {
    if (candidate !== null && !byId.has(candidate.id)) byId.set(candidate.id, candidate);
  }
  return [...byId.values()].sort((a, b) => a.label.localeCompare(b.label));
}

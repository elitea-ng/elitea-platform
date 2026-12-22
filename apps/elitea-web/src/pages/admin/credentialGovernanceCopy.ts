/**
 * The names the credential governance Overview gives to a contract value
 * (ADR-0039 Amendment 2, issue 4133): a mode, a preflight check, a status, the
 * state of a change and a would-deny reason. A value this build does not know
 * is shown as the server sent it.
 */
import { t } from '@/shared/i18n';
import type { StatusTone } from '@/shared/ui/status-chip';

import type { GovernanceMode } from './api/credentialGovernanceApi';

/** The note a change needs, in characters. */
export const NOTE_MIN = 10;
export const NOTE_MAX = 1000;

export function modeLabel(mode: string): string {
  switch (mode) {
    case 'off':
      return t('pages.admin.credentialGovernance.mode.off', 'Off');
    case 'audit':
      return t('pages.admin.credentialGovernance.mode.audit', 'Audit only');
    case 'enforce':
      return t('pages.admin.credentialGovernance.mode.enforce', 'Enforce');
    default:
      return mode;
  }
}

export function modeMeaning(mode: GovernanceMode): string {
  switch (mode) {
    case 'off':
      return t(
        'pages.admin.credentialGovernance.meaning.off',
        'New runs take the legacy path. Nothing is checked or recorded for governance.',
      );
    case 'audit':
      return t(
        'pages.admin.credentialGovernance.meaning.audit',
        'New runs take the legacy path and are never refused. What Enforce would refuse is recorded as would-deny events.',
      );
    case 'enforce':
      return t(
        'pages.admin.credentialGovernance.meaning.enforce',
        'New runs are pinned to the governed profile. A run whose credentials are not governed is refused.',
      );
  }
}

export function modeTone(mode: string): StatusTone {
  switch (mode) {
    case 'enforce':
      return 'success';
    case 'audit':
      return 'warning';
    default:
      return 'neutral';
  }
}

export function checkLabel(id: string): string {
  switch (id) {
    case 'policy_revision_valid':
      return t('pages.admin.credentialGovernance.check.policy_revision_valid', 'The policy revision is valid');
    case 'secret_store_ready':
      return t('pages.admin.credentialGovernance.check.secret_store_ready', 'The secret store is ready');
    case 'audit_outbox_ready':
      return t('pages.admin.credentialGovernance.check.audit_outbox_ready', 'The security audit outbox is ready');
    case 'user_identity_verifier':
      return t(
        'pages.admin.credentialGovernance.check.user_identity_verifier',
        'A user identity verifier is configured',
      );
    case 'governed_workers_present':
      return t('pages.admin.credentialGovernance.check.governed_workers_present', 'Governed workers are running');
    case 'active_bindings_exist':
      return t('pages.admin.credentialGovernance.check.active_bindings_exist', 'An agent identity is active');
    case 'would_deny_recent':
      return t('pages.admin.credentialGovernance.check.would_deny_recent', 'Would-deny events of the last 7 days');
    case 'paused_legacy_runs':
      return t('pages.admin.credentialGovernance.check.paused_legacy_runs', 'Runs paused on the legacy path');
    case 'governed_runs_in_flight':
      return t('pages.admin.credentialGovernance.check.governed_runs_in_flight', 'Governed runs in flight');
    default:
      return id;
  }
}

export function statusLabel(status: string): string {
  switch (status) {
    case 'pass':
      return t('pages.admin.credentialGovernance.status.pass', 'Passed');
    case 'fail':
      return t('pages.admin.credentialGovernance.status.fail', 'Failed');
    case 'warning':
      return t('pages.admin.credentialGovernance.status.warning', 'Warning');
    case 'info':
      return t('pages.admin.credentialGovernance.status.info', 'Information');
    default:
      return status;
  }
}

export function statusTone(status: string): StatusTone {
  switch (status) {
    case 'pass':
      return 'success';
    case 'fail':
      return 'danger';
    case 'warning':
      return 'warning';
    default:
      return 'neutral';
  }
}

export function changeStateLabel(state: string): string {
  switch (state) {
    case 'pending':
      return t('pages.admin.credentialGovernance.changeState.pending', 'Waiting for a second person');
    case 'applied':
      return t('pages.admin.credentialGovernance.changeState.applied', 'Applied');
    case 'declined':
      return t('pages.admin.credentialGovernance.changeState.declined', 'Declined');
    case 'cancelled':
      return t('pages.admin.credentialGovernance.changeState.cancelled', 'Cancelled');
    case 'expired':
      return t('pages.admin.credentialGovernance.changeState.expired', 'Expired');
    default:
      return state;
  }
}

export function changeStateTone(state: string): StatusTone {
  switch (state) {
    case 'applied':
      return 'success';
    case 'pending':
      return 'warning';
    default:
      return 'neutral';
  }
}

function identityReasonLabel(reason: string): string | undefined {
  switch (reason) {
    case 'binding_not_active':
      return t(
        'pages.admin.credentialGovernance.reason.binding_not_active',
        'The agent version has no active identity',
      );
    case 'binding_digest_mismatch':
      return t(
        'pages.admin.credentialGovernance.reason.binding_digest_mismatch',
        'The identity pins another definition than the version has',
      );
    case 'credential_reference_required':
      return t(
        'pages.admin.credentialGovernance.reason.credential_reference_required',
        'A toolkit names no credential reference',
      );
    case 'credential_reference_invalid':
      return t(
        'pages.admin.credentialGovernance.reason.credential_reference_invalid',
        'A credential reference is not valid',
      );
    case 'credential_reference_ambiguous':
      return t(
        'pages.admin.credentialGovernance.reason.credential_reference_ambiguous',
        'A toolkit names more than one credential reference',
      );
    case 'credential_reference_not_found':
      return t(
        'pages.admin.credentialGovernance.reason.credential_reference_not_found',
        'A credential reference does not exist',
      );
    default:
      return undefined;
  }
}

function toolkitReasonLabel(reason: string): string | undefined {
  switch (reason) {
    case 'credential_reference_not_active':
      return t(
        'pages.admin.credentialGovernance.reason.credential_reference_not_active',
        'A credential reference is not active',
      );
    case 'toolkit_not_bound':
      return t('pages.admin.credentialGovernance.reason.toolkit_not_bound', 'A toolkit is not pinned to the identity');
    case 'toolkit_digest_mismatch':
      return t(
        'pages.admin.credentialGovernance.reason.toolkit_digest_mismatch',
        'A toolkit changed after it was pinned',
      );
    case 'credential_grant_missing':
      return t(
        'pages.admin.credentialGovernance.reason.credential_grant_missing',
        'No credential use grant covers a toolkit',
      );
    case 'private_credential_not_governed':
      return t(
        'pages.admin.credentialGovernance.reason.private_credential_not_governed',
        'A private credential is not governed',
      );
    case 'credential_reference_unresolved':
      return t(
        'pages.admin.credentialGovernance.reason.credential_reference_unresolved',
        'A credential reference could not be resolved',
      );
    default:
      return undefined;
  }
}

/** The reason codes of a would-deny, in words; an unknown code is shown as sent. */
export function reasonLabel(reason: string): string {
  return identityReasonLabel(reason) ?? toolkitReasonLabel(reason) ?? reason;
}

/** True when the move is to a mode that checks more than the current one. */
export function isRise(from: string, to: GovernanceMode): boolean {
  const order = ['off', 'audit', 'enforce'];
  return order.indexOf(to) > order.indexOf(from);
}

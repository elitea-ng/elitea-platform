/**
 * The rules and words the three governed agent pages share (ADR-0039, issue
 * 4133): which action a state allows, why Approve is closed to the person who
 * proposed the record, and how a form's text becomes a request value. The
 * server decides every one of these again.
 */
import { t } from '@/shared/i18n';
import type { StatusTone } from '@/shared/ui/status-chip';

import type { GovernanceAction } from './api/adminAgentGovernanceApi';
import { adminUiUserId } from './adminUiConfig';
import { parseObjectId, wireId } from '@elitea/client-core/ids';

export const GOVERNANCE_STATES = ['proposed', 'active', 'suspended', 'revoked'] as const;

const STATE_TONE: Readonly<Record<string, StatusTone>> = {
  proposed: 'warning',
  active: 'success',
  suspended: 'danger',
};

export function governanceStateTone(state: string): StatusTone {
  return STATE_TONE[state] ?? 'neutral';
}

/** The state in words; a state this build does not know is shown as the server sent it. */
export function governanceStateLabel(state: string): string {
  switch (state) {
    case 'proposed':
      return t('pages.admin.agentGovernance.state.proposed', 'Awaiting approval');
    case 'active':
      return t('pages.admin.agentGovernance.state.active', 'Active');
    case 'suspended':
      return t('pages.admin.agentGovernance.state.suspended', 'Suspended');
    case 'revoked':
      return t('pages.admin.agentGovernance.state.revoked', 'Revoked');
    case 'expired':
      return t('pages.admin.agentGovernance.state.expired', 'Expired');
    default:
      return state;
  }
}

export function governanceActionLabel(action: GovernanceAction): string {
  switch (action) {
    case 'approve':
      return t('pages.admin.agentGovernance.action.approve', 'Approve');
    case 'suspend':
      return t('pages.admin.agentGovernance.action.suspend', 'Suspend');
    case 'revoke':
      return t('pages.admin.agentGovernance.action.revoke', 'Revoke');
    case 'repin':
      return t('pages.admin.agentGovernance.action.repin', 'Re-pin');
  }
}

/** The actions the server accepts from a state (Transition in the domain packages); revoked is final. */
export function governanceActions(state: string): readonly Exclude<GovernanceAction, 'repin'>[] {
  switch (state) {
    case 'proposed':
    case 'suspended':
      return ['approve', 'revoke'];
    case 'active':
      return ['suspend', 'revoke'];
    case 'expired':
      return ['revoke'];
    default:
      return [];
  }
}

/** Approval needs a second person: the reason Approve is off for the one who proposed the record. */
export function ownProposalReason(proposer: string): string | undefined {
  const me = adminUiUserId();
  if (me === undefined || me !== proposer) return undefined;
  return t('pages.admin.agentGovernance.ownProposal', 'You proposed this. A different administrator must approve it.');
}

export function governanceTime(value: string | null): string {
  if (value === null) return '';
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? value : parsed.toLocaleString();
}

/* ── form values ───────────────────────────────────────────────────────── */

/** The id of a project, agent, version or toolkit as typed (digits or a GUID), or `undefined`. */
export function objectIdText(text: string): number | undefined {
  const id = parseObjectId(text.trim());
  return id === null ? undefined : wireId(id);
}

/** A user id as typed: a positive whole number, or `undefined`. */
export function positiveId(text: string): number | undefined {
  const trimmed = text.trim();
  if (!/^[1-9]\d*$/.test(trimmed)) return undefined;
  const value = Number(trimmed);
  return Number.isSafeInteger(value) ? value : undefined;
}

/** Scopes typed one per line (spaces and commas separate too), without repeats. */
export function scopeList(text: string): string[] {
  return [...new Set(text.split(/[\s,]+/).filter((entry) => entry !== ''))];
}

const MAX_SCOPES = 64;
const MAX_SCOPE_BYTES = 256;

/** Whether the server's bounds on a scope list hold. */
export function scopesFit(scopes: readonly string[]): boolean {
  const encoder = new TextEncoder();
  return scopes.length <= MAX_SCOPES && scopes.every((scope) => encoder.encode(scope).length <= MAX_SCOPE_BYTES);
}

/** A datetime-local value as an instant in the future; `undefined` when it is empty, invalid or past. */
export function futureInstant(local: string, now: number = Date.now()): string | undefined {
  const at = Date.parse(local);
  return Number.isNaN(at) || at <= now ? undefined : new Date(at).toISOString();
}

/** A sha256 as the contract takes it: 64 hex characters, never the zero digest. */
export function definitionDigest(text: string): string | undefined {
  const digest = text.trim().toLowerCase();
  return /^[0-9a-f]{64}$/.test(digest) && !/^0+$/.test(digest) ? digest : undefined;
}

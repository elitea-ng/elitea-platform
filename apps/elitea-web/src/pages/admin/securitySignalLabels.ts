/**
 * What a security signal is about, in words (ADR-0058 decision 3, E5.4a,
 * issue 2406). The ONE place the list and the drawer of the Signals tab
 * decide how an actor and an origin read, so the privacy wording cannot
 * drift between them:
 *
 *   - an actor with role `affected` met the thing in its run: it is
 *     labelled "affected" and is never shown as the source;
 *   - a finding in the actor's own content (provenance `self_supplied`, or a
 *     server `content.jailbreak` whose actor is the subject: the caller's own
 *     turn) is labelled as the actor's own content;
 *   - origin `client_attested` reads as reported by the desktop app, origin
 *     `client` as reported by the browser or another client app. A server
 *     signal carries no origin label.
 *
 * The actor is shown exactly as the API returns it (a pseudonym or a
 * surrogate label); this module never resolves it.
 */
import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';
import { t } from '@/shared/i18n';

import type { SecuritySignalActor } from '@/shared/api/generated/model';
import { hasId, type ProjectId } from '@elitea/client-core/ids';

/** Where a list row shows its actor: the source column, the affected column, or neither. */
export type ActorPlacement = 'source' | 'affected' | 'other';

/** The column an actor of `role` belongs in. A role this build does not know is never the source. */
export function actorPlacement(role: string): ActorPlacement {
  if (role === 'affected') return 'affected';
  return role === 'subject' ? 'source' : 'other';
}

/** The actor as the API names it: its type and its id (a surrogate for a person). */
export function actorText(actor: Pick<SecuritySignalActor, 'type' | 'id'>): string {
  return `${actor.type} ${actor.id}`;
}

export interface SignalAboutInput {
  readonly type: string;
  readonly origin: string;
  readonly actorRole: string;
  /** The provenance's `self_supplied`; the list has no provenance, so undefined there. */
  readonly selfSupplied?: boolean | undefined;
}

/** One label of what a signal is about; `key` is stable for tests and React keys. */
export interface SignalAboutLabel {
  readonly key: 'affected' | 'source' | 'role' | 'own-content' | 'desktop' | 'client';
  readonly text: string;
}

/** Whether the finding was in the actor's own content. */
function ownContent(input: SignalAboutInput): boolean {
  if (input.selfSupplied === true) return true;
  return input.type === 'content.jailbreak' && input.origin === 'server' && input.actorRole === 'subject';
}

function roleLabel(role: string): SignalAboutLabel {
  switch (actorPlacement(role)) {
    case 'affected':
      return {
        key: 'affected',
        text: t('pages.admin.securitySignals.label.affected', "Affected: the actor's run met this; not the source"),
      };
    case 'source':
      return { key: 'source', text: t('pages.admin.securitySignals.label.source', 'Source: the actor did this') };
    case 'other':
    default:
      return { key: 'role', text: t('pages.admin.securitySignals.label.role', 'Actor role: {{role}}', { role }) };
  }
}

/** Who reported the signal, when it was not the server; null for a server signal. */
function originLabel(origin: string): SignalAboutLabel | null {
  if (origin === 'client_attested') {
    return { key: 'desktop', text: t('pages.admin.securitySignals.label.desktop', 'Reported by the desktop app') };
  }
  if (origin === 'client') {
    return {
      key: 'client',
      text: t('pages.admin.securitySignals.label.client', 'Reported by the browser or a client app'),
    };
  }
  return null;
}

/** The labels of a signal, in reading order: the actor's role, its own content, who reported it. */
export function signalAboutLabels(input: SignalAboutInput): SignalAboutLabel[] {
  const labels = [roleLabel(input.actorRole)];
  if (ownContent(input)) {
    labels.push({
      key: 'own-content',
      text: t('pages.admin.securitySignals.label.ownContent', "In the actor's own content"),
    });
  }
  const origin = originLabel(input.origin);
  if (origin !== null) labels.push(origin);
  return labels;
}

/** A value this build does not know is shown as it is, never as a known one. */
function unknownValue(value: string): string {
  return t('pages.admin.securitySignals.unknownValue', 'Unknown ({{value}})', { value });
}

/**
 * The signal types of agentic administration (ADR-0064, taxonomy 1.22.0),
 * in words. Every other type is shown by its name, as before.
 */
function signalTypeLabel(type: string): string | undefined {
  switch (type) {
    case 'access.agent_admin_client_authorized':
      return t('pages.admin.securitySignals.type.agentAdminClientAuthorized', 'A person authorized an administration client');
    case 'access.agent_admin_refused':
      return t('pages.admin.securitySignals.type.agentAdminRefused', 'An administration client call was refused');
    case 'access.agent_admin_critical_applied':
      return t('pages.admin.securitySignals.type.agentAdminCriticalApplied', 'A critical plan was applied from a client');
    case 'access.agent_admin_confirmation_declined':
      return t('pages.admin.securitySignals.type.agentAdminConfirmationDeclined', 'A confirmation was declined');
    case 'derived.agent_admin_refusal_burst':
      return t('pages.admin.securitySignals.type.agentAdminRefusalBurst', 'Many refused calls from one person and client');
    default:
      return undefined;
  }
}

/** The type as the drawer shows it: its label and its name, or its name alone. */
export function signalTypeText(type: string): string {
  const label = signalTypeLabel(type);
  return label === undefined ? type : `${label} (${type})`;
}

export function severityLabel(severity: string): string {
  switch (severity) {
    case 'critical':
      return t('pages.admin.securitySignals.severity.critical', 'Critical');
    case 'high':
      return t('pages.admin.securitySignals.severity.high', 'High');
    case 'medium':
      return t('pages.admin.securitySignals.severity.medium', 'Medium');
    case 'low':
      return t('pages.admin.securitySignals.severity.low', 'Low');
    case 'info':
      return t('pages.admin.securitySignals.severity.info', 'Info');
    default:
      return unknownValue(severity);
  }
}

export function triageLabel(state: string): string {
  switch (state) {
    case 'acknowledged':
      return t('pages.admin.securitySignals.triage.acknowledged', 'Acknowledged');
    case 'resolved':
      return t('pages.admin.securitySignals.triage.resolved', 'Resolved');
    case 'false_positive':
      return t('pages.admin.securitySignals.triage.falsePositive', 'False positive');
    case 'new':
      return t('pages.admin.securitySignals.triage.new', 'New');
    default:
      return unknownValue(state);
  }
}

export function confidenceLabel(confidence: string | null | undefined): string {
  switch (confidence) {
    case 'high':
      return t('pages.admin.securitySignals.confidence.high', 'High');
    case 'medium':
      return t('pages.admin.securitySignals.confidence.medium', 'Medium');
    case 'low':
      return t('pages.admin.securitySignals.confidence.low', 'Low');
    case null:
    case undefined:
      return t('pages.admin.securitySignals.confidence.none', 'Not rated');
    default:
      return unknownValue(confidence);
  }
}

export function signalProjectLabel(projectId: ProjectId | null | undefined): string {
  return !hasId(projectId)
    ? t('pages.admin.securitySignals.top.platform', 'Platform')
    : t('pages.admin.securitySignals.top.project', 'Project {{id}}', { id: projectId });
}

/** A time in the viewer's locale and time zone. */
export function signalTime(at: string): string {
  return new Date(at).toLocaleString();
}

/** How far either side of the signal's time the Audit Trail link reaches. */
const AUDIT_WINDOW_MS = 60 * 60_000;

/** The console's Audit Trail page, under the console's base path. */
const AUDIT_TRAIL_PATH = `${SECURITY_SIGNALS_CONSOLE.base}/audit`;

export interface AuditLinkInput {
  readonly project_id: ProjectId | null;
  readonly time: string;
  readonly correlation: { readonly trace_id: string | null };
}

/**
 * The Audit Trail filtered to the signal: by its trace id when it has one,
 * otherwise by its project (none for the platform partition) and the hour
 * either side of it. Both carry the window, so a signal older than today
 * still finds its rows (`useAdminAuditTrailPage` reads these parameters).
 */
export function auditTrailHref(signal: AuditLinkInput): string {
  const at = new Date(signal.time).getTime();
  const params = new URLSearchParams();
  const trace = signal.correlation.trace_id;
  if (trace) {
    params.set('trace_id', trace);
  } else if (hasId(signal.project_id)) {
    params.set('project_id', String(signal.project_id));
  }
  if (Number.isFinite(at)) {
    params.set('date_from', new Date(at - AUDIT_WINDOW_MS).toISOString());
    params.set('date_to', new Date(at + AUDIT_WINDOW_MS).toISOString());
  }
  return `${AUDIT_TRAIL_PATH}?${params.toString()}`;
}

/**
 * The fields of one signal's detail drawer (E5.4a, issue 2406), as label and
 * text pairs, in reading order: the signal, where it happened, the envelope
 * as stored, and the provenance. Pure functions over `SecuritySignalDetail`,
 * so the drawer renders what they return; a field the signal does not carry
 * is left out, never shown as empty.
 */
import { hasId } from '@elitea/client-core/ids';

import { t } from '@/shared/i18n';

import type { SecuritySignalDetail } from './api/securitySignalListApi';
import { confidenceLabel, severityLabel, signalProjectLabel, signalTime, signalTypeText } from './securitySignalLabels';

export interface SignalField {
  /** Stable for tests: `security-signal-field-<key>`. */
  readonly key: string;
  readonly label: string;
  readonly value: string;
  /** Set on the project field: the drawer shows the project's name, not the text. */
  readonly projectId?: string;
}

type Envelope = SecuritySignalDetail['signal'];
type Provenance = NonNullable<Envelope['provenance']>;

function field(key: string, label: string, value: string | number | boolean | null | undefined): SignalField[] {
  if (value === undefined || value === null || value === '') return [];
  return [{ key, label, value: typeof value === 'boolean' ? yesNo(value) : String(value) }];
}

function yesNo(value: boolean): string {
  return value ? t('pages.admin.securitySignals.field.yes', 'Yes') : t('pages.admin.securitySignals.field.no', 'No');
}

/** The signal itself: what, how bad, how sure, what the control did. */
export function signalFields(detail: SecuritySignalDetail): SignalField[] {
  return [
    ...field('type', t('pages.admin.securitySignals.field.type', 'Type'), signalTypeText(detail.type)),
    ...field('category', t('pages.admin.securitySignals.field.category', 'Category'), detail.category),
    ...field('severity', t('pages.admin.securitySignals.field.severity', 'Severity'), severityLabel(detail.severity)),
    ...field('confidence', t('pages.admin.securitySignals.field.confidence', 'Confidence'), confidenceLabel(detail.confidence)),
    ...field('disposition', t('pages.admin.securitySignals.field.disposition', 'What the control did'), detail.disposition),
    ...field('count', t('pages.admin.securitySignals.field.count', 'Occurrences'), detail.count),
    ...field('floor', t('pages.admin.securitySignals.field.floor', 'Floor type'), detail.floor),
    ...field('derived', t('pages.admin.securitySignals.field.derived', 'Derived by a rule'), detail.derived),
  ];
}

function targetText(target: SecuritySignalDetail['target']): string | undefined {
  if (target === null || target === undefined) return undefined;
  const release = target.release_id ? ` (${t('pages.admin.securitySignals.field.release', 'release {{id}}', { id: target.release_id })})` : '';
  return `${target.type ?? ''} ${target.id ?? ''}${release}`.trim();
}

/** Where and when: the project, the times, the target and the correlation ids. */
export function whereFields(detail: SecuritySignalDetail): SignalField[] {
  return [
    ...field('project', t('pages.admin.securitySignals.field.project', 'Project'), signalProjectLabel(detail.project_id)).map((entry) =>
      hasId(detail.project_id) ? { ...entry, projectId: String(detail.project_id) } : entry,
    ),
    ...field('time', t('pages.admin.securitySignals.field.time', 'Occurred'), signalTime(detail.time)),
    ...field('recorded', t('pages.admin.securitySignals.field.recorded', 'Recorded'), signalTime(detail.recorded_at)),
    ...field('target', t('pages.admin.securitySignals.field.target', 'Target'), targetText(detail.target)),
    ...field('execution', t('pages.admin.securitySignals.field.execution', 'Run'), detail.correlation.execution_id),
    ...field('conversation', t('pages.admin.securitySignals.field.conversation', 'Conversation'), detail.correlation.conversation_id),
    ...field('trace', t('pages.admin.securitySignals.field.trace', 'Trace'), detail.correlation.trace_id),
  ];
}

function detectorText(envelope: Envelope): string | undefined {
  const detector = envelope.detector;
  return detector === undefined ? undefined : `${detector.component} · ${detector.name} · ${detector.type}`;
}

/**
 * The envelope's own fields, as the ledger chained them. Never the
 * evidence reference: it is a capability that only feeds the resolve
 * call, so it is not displayed, copied, titled or put in an address.
 */
export function envelopeFields(envelope: Envelope): SignalField[] {
  return [
    ...field('taxonomy', t('pages.admin.securitySignals.field.taxonomy', 'Taxonomy version'), envelope.taxonomy_version),
    ...field('defaultSeverity', t('pages.admin.securitySignals.field.defaultSeverity', 'Default severity'), envelope.default_severity),
    ...field('detector', t('pages.admin.securitySignals.field.detector', 'Detector'), detectorText(envelope)),
    ...field('attribution', t('pages.admin.securitySignals.field.attribution', 'Attribution'), envelope.attribution),
    ...field('labels', t('pages.admin.securitySignals.field.labels', 'Labels'), (envelope.labels ?? []).join(' · ')),
    ...field('firstSeen', t('pages.admin.securitySignals.field.firstSeen', 'First seen'), envelope.first_seen),
    ...field('lastSeen', t('pages.admin.securitySignals.field.lastSeen', 'Last seen'), envelope.last_seen),
    ...field('api', t('pages.admin.securitySignals.field.api', 'Route or operation'), envelope.api),
    ...field('endpoint', t('pages.admin.securitySignals.field.endpoint', 'Reporting service'), envelope.src_endpoint?.svc_name),
    ...field('evidenceDigest', t('pages.admin.securitySignals.field.evidenceDigest', 'Evidence digest'), envelope.evidence?.digest),
    ...field('dedup', t('pages.admin.securitySignals.field.dedup', 'Deduplication key'), envelope.dedup_key),
  ];
}

/** Where the content came from. Empty when the signal carries no provenance. */
export function provenanceFields(provenance: Provenance | undefined): SignalField[] {
  if (provenance === undefined) return [];
  return [
    ...field('kind', t('pages.admin.securitySignals.field.provenanceKind', 'Kind'), provenance.kind),
    ...field('toolkit', t('pages.admin.securitySignals.field.toolkit', 'Toolkit'), provenance.toolkit),
    ...field('mcp', t('pages.admin.securitySignals.field.mcpServer', 'MCP server'), provenance.mcp_server),
    ...field('document', t('pages.admin.securitySignals.field.document', 'Document'), provenance.document_id),
    ...field('host', t('pages.admin.securitySignals.field.host', 'Host'), provenance.url_host),
    ...field('author', t('pages.admin.securitySignals.field.author', 'Author'), provenance.author),
    ...field('selfSupplied', t('pages.admin.securitySignals.field.selfSupplied', "The actor's own content"), provenance.self_supplied),
    ...field('claimed', t('pages.admin.securitySignals.field.claimed', 'Stated by a client, not resolved'), provenance.claimed),
    ...field('digest', t('pages.admin.securitySignals.field.digest', 'Content digest'), provenance.digest),
  ];
}

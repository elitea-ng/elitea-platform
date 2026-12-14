/**
 * The request bodies of the export sink forms (ADR-0058 section 6; E4.17
 * issue 2666, E4.13b issue 2664), the backfill rules and the mixed identity
 * mode warning. Pure, so each is unit tested (`adminSinkForm.test.ts`).
 *
 * A secret goes into a body only when it was typed: an untouched field
 * sends no key, so the sealed value stays. The HMAC key document and the
 * header object are built here from what was typed; the value is never
 * kept after the body is built (the dialog drops the form on close).
 */
import { parseProjectIds } from './adminMicrosoftAppForm';
import {
  isHeaderSecret,
  MAX_REASON_LENGTH,
  OAUTH2,
  secretsFor,
  SPLUNK_HEC,
  takesBatchBytes,
  takesEgressAllowlist,
  type IdentityMode,
  type SinkSecretName,
} from './adminSinkCatalog';
import {
  filledHeaders,
  needsReidentifyReason,
  secretEditable,
  splitWords,
  type SinkForm,
  type SinkFormContext,
  type SinkRecord,
} from './adminSinkForm';

/** The option keys the form owns; every other stored option is carried over unchanged. */
const FORM_OPTION_KEYS = ['egressAllowlist', 'ack', 'index', 'tokenUrl', 'clientId', 'scope', 'clientAuth'] as const;

function formOptions(form: SinkForm): Record<string, unknown> {
  const options: Record<string, unknown> = {};
  const allowlist = splitWords(form.egressAllowlist);
  if (takesEgressAllowlist(form.type) && allowlist.length > 0) options.egressAllowlist = allowlist;
  if (form.format === SPLUNK_HEC) {
    options.ack = form.hecAck;
    if (form.hecIndex.trim() !== '') options.index = form.hecIndex.trim();
  }
  if (form.authMode === OAUTH2) {
    options.tokenUrl = form.oauthTokenUrl.trim();
    options.clientId = form.oauthClientId.trim();
    if (form.oauthScope.trim() !== '') options.scope = form.oauthScope.trim();
    options.clientAuth = form.oauthClientAuth;
  }
  return options;
}

/** The stored options without the keys the form owns, then the form's. */
function mergedOptions(form: SinkForm, stored: SinkRecord['options']): Record<string, unknown> {
  const kept: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(stored ?? {})) {
    if (!(FORM_OPTION_KEYS as readonly string[]).includes(key)) kept[key] = value;
  }
  return { ...kept, ...formOptions(form) };
}

function secretValue(form: SinkForm, name: SinkSecretName, now: Date): string {
  if (isHeaderSecret(name)) {
    return JSON.stringify(Object.fromEntries(filledHeaders(form).map((header) => [header.name.trim(), header.value])));
  }
  if (name === 'hmac_keys') {
    const secret = form.secrets.hmac_keys ?? '';
    return JSON.stringify({ keys: [{ id: form.hmacKeyId.trim(), secret, created: now.toISOString() }] });
  }
  return form.secrets[name] ?? '';
}

/** The secrets typed for the auth mode; a stored secret not being replaced sends nothing. */
export function typedSecrets(form: SinkForm, editing: SinkRecord | undefined, now: Date): Record<string, string> {
  const { required, optional } = secretsFor(form.authMode, form.oauthClientAuth);
  const out: Record<string, string> = {};
  for (const name of [...required, ...optional]) {
    if (!secretEditable(form, editing, name)) continue;
    const typed = isHeaderSecret(name) ? filledHeaders(form).length > 0 : (form.secrets[name] ?? '') !== '';
    if (typed) out[name] = secretValue(form, name, now);
  }
  return out;
}

function filterOf(form: SinkForm, withProjects: boolean): Record<string, unknown> {
  const filter: Record<string, unknown> = {
    sources: splitWords(form.sources),
    categories: splitWords(form.categories),
    types: splitWords(form.types),
  };
  if (form.minSeverity !== '') filter.min_severity = form.minSeverity;
  if (withProjects) filter.projects = parseProjectIds(form.projects) ?? [];
  return filter;
}

function reasonOf(form: SinkForm): { reason?: string } {
  const reason = form.reason.trim();
  return reason === '' ? {} : { reason };
}

function secretsOf(secrets: Record<string, string>): { secrets?: Record<string, string> } {
  return Object.keys(secrets).length === 0 ? {} : { secrets };
}

/**
 * The create body. The identity mode is ALWAYS sent: what the form shows is
 * what the sink gets, never a default the server picks.
 */
export function sinkCreateBody(form: SinkForm, ctx: SinkFormContext, now: Date): Record<string, unknown> {
  const project = ctx.profile.kind === 'project';
  const bytes = form.maxBatchBytes.trim();
  return {
    name: form.name,
    type: form.type,
    target: form.target.trim(),
    format: form.format,
    framing: form.framing,
    ...(bytes === '' || !takesBatchBytes(form.type) ? {} : { max_batch_bytes: Number(bytes) }),
    auth_mode: form.authMode,
    options: formOptions(form),
    enabled: form.enabled,
    filter: filterOf(form, !project),
    content_level: form.contentLevel,
    identity_mode: form.identityMode,
    ...secretsOf(typedSecrets(form, undefined, now)),
    ...reasonOf(form),
  };
}

/**
 * The update body. The name and the type do not change. The identity mode
 * is sent only when it changed, so an unchanged `identified` sink is not
 * asked for a reason again.
 */
export function sinkUpdateBody(form: SinkForm, ctx: SinkFormContext, now: Date): Record<string, unknown> {
  const editing = ctx.editing;
  const project = ctx.profile.kind === 'project';
  return {
    target: form.target.trim(),
    format: form.format,
    framing: form.framing,
    auth_mode: form.authMode,
    options: mergedOptions(form, editing?.options),
    enabled: form.enabled,
    filter: filterOf(form, !project),
    // Sent only when it changed: an unchanged level above a ceiling lowered
    // since is neither lowered nor re-asserted.
    ...(editing?.content_level === form.contentLevel ? {} : { content_level: form.contentLevel }),
    ...(editing?.identity_mode === form.identityMode ? {} : { identity_mode: form.identityMode }),
    ...secretsOf(typedSecrets(form, editing, now)),
    ...(needsReidentifyReason(form, ctx) || form.reason.trim() !== '' ? reasonOf(form) : {}),
  };
}

/* ── the mixed identity mode warning ───────────────────────────────────── */

/**
 * Whether, after this save, the deployment's platform sinks (operator and
 * administrator) would hold both identity modes: the warning of ADR-0058
 * decision 7. `platformModes` are the stored sinks' modes, the edited sink
 * left out by the caller.
 */
export function identityModesMixed(platformModes: readonly string[], formMode: IdentityMode): boolean {
  const modes = new Set([...platformModes, formMode]);
  return modes.has('identified') && modes.has('pseudonymous');
}

/* ── backfill ──────────────────────────────────────────────────────────── */

export interface BackfillForm {
  /** `yyyy-mm-ddThh:mm` in the browser's zone, from a datetime-local input. */
  readonly from: string;
  readonly reason: string;
}

/** The oldest start the route takes: now less `backfill_max_age_seconds`. */
export function backfillBound(now: Date, maxAgeSeconds: number): Date {
  return new Date(now.getTime() - maxAgeSeconds * 1000);
}

/** The refusals of the backfill route the form can tell before sending, by field. */
export function validateBackfill(
  form: BackfillForm,
  now: Date,
  maxAgeSeconds: number,
): Readonly<Record<string, string>> {
  const errors: Record<string, string> = {};
  const from = Date.parse(form.from);
  if (form.from === '' || Number.isNaN(from)) errors.from = 'invalid_request';
  else if (from > now.getTime()) errors.from = 'backfill_start_in_future';
  else if (from < backfillBound(now, maxAgeSeconds).getTime()) errors.from = 'backfill_start_too_old';
  if (form.reason.trim() === '') errors.reason = 'backfill_reason_required';
  else if (form.reason.length > MAX_REASON_LENGTH) errors.reason = 'backfill_reason_too_long';
  return errors;
}

/** The backfill body: the start as an instant, the reason as typed. */
export function backfillBody(form: BackfillForm): { from: string; reason: string } {
  return { from: new Date(Date.parse(form.from)).toISOString(), reason: form.reason.trim() };
}

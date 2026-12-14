/**
 * Pure form logic of the export sink dialogs (ADR-0058 section 6; the
 * administrator form E4.17 issue 2666, the project form E4.13b issue 2664),
 * split from the dialog so each rule is tested without rendering.
 *
 * The SERVER decides (`internal/auditexport`): this module mirrors its
 * stable refusal codes so the form never sends what the route would refuse,
 * and shapes the request body.
 *
 * ## Secrets are write-only
 *
 * A stored secret is never read back: the record names the secrets that are
 * set (`secrets`), nothing more. A secret field starts empty, and an empty
 * field sends nothing, so the sealed value is kept. A value is sent only
 * when the administrator typed one (a new sink, or "Replace").
 *
 * ## The identity mode is never a hidden default
 *
 * A new sink starts at the deployment default mode, shown on the form, and
 * the create body always carries it. `identified` under a pseudonymous
 * deployment default needs a reason (and `security.signals.reidentify` on
 * the server, which answers `reidentify_forbidden` without it).
 */
import { parseProjectIds } from './adminMicrosoftAppForm';
import {
  authModesFor,
  framingsFor,
  isHeaderSecret,
  MAX_BATCH_BYTES,
  MAX_REASON_LENGTH,
  MAX_STATIC_HEADERS,
  MIN_BATCH_BYTES,
  OAUTH2,
  secretsFor,
  SPLUNK_HEC,
  takesBatchBytes,
  takesEgressAllowlist,
  typeDefaults,
  type ContentLevel,
  type IdentityMode,
  type OAuthClientAuth,
  type SinkProfile,
  type SinkSecretName,
  type SinkType,
} from './adminSinkCatalog';

export interface SinkHeader {
  readonly name: string;
  readonly value: string;
}

/** What the dialog's inputs hold. */
export interface SinkForm {
  readonly name: string;
  readonly type: SinkType;
  readonly target: string;
  readonly format: string;
  readonly framing: string;
  /** Digits, or empty for the default. */
  readonly maxBatchBytes: string;
  readonly authMode: string;
  /** Hosts, `*.` wildcards or CIDR blocks, space or comma separated. */
  readonly egressAllowlist: string;
  /** `splunk_hec`: `required` or `off`; empty until chosen (it has no default). */
  readonly hecAck: string;
  readonly hecIndex: string;
  readonly oauthTokenUrl: string;
  readonly oauthClientId: string;
  readonly oauthScope: string;
  readonly oauthClientAuth: OAuthClientAuth;
  /** Write-only text secrets by name; empty means nothing typed. */
  readonly secrets: Readonly<Partial<Record<SinkSecretName, string>>>;
  readonly hmacKeyId: string;
  /** Write-only header rows of `static_headers` or `otlp_headers`. */
  readonly headers: readonly SinkHeader[];
  /** Stored secrets the administrator chose to replace. */
  readonly replacing: readonly SinkSecretName[];
  readonly enabled: boolean;
  readonly identityMode: IdentityMode;
  readonly reason: string;
  readonly sources: string;
  readonly minSeverity: string;
  readonly categories: string;
  readonly projects: string;
  readonly types: string;
  readonly contentLevel: ContentLevel;
}

/** The fields of a stored sink the form reads: the administrator and the project record share them. */
export interface SinkRecord {
  readonly id: string;
  readonly name: string;
  readonly type: string;
  readonly target: string;
  readonly format: string;
  readonly framing: string;
  readonly max_batch_bytes?: number | null | undefined;
  readonly auth_mode: string;
  readonly options?: Readonly<Record<string, unknown>> | undefined;
  readonly enabled: boolean;
  readonly identity_mode: string;
  readonly content_level: string;
  readonly filter: {
    readonly sources?: readonly string[] | undefined;
    readonly min_severity?: string | undefined;
    readonly categories?: readonly string[] | undefined;
    readonly projects?: readonly number[] | undefined;
    readonly types?: readonly string[] | undefined;
  };
  readonly secrets: readonly { readonly name: string; readonly set: boolean }[];
}

/** A new sink at the deployment's (or the ceiling's) identity mode. */
export function emptySinkForm(profile: SinkProfile, identityMode: IdentityMode): SinkForm {
  const type = profile.types[0] ?? 'webhook';
  const defaults = typeDefaults(type, profile);
  return {
    name: '',
    type,
    target: '',
    ...defaults,
    maxBatchBytes: '',
    egressAllowlist: '',
    hecAck: '',
    hecIndex: '',
    oauthTokenUrl: '',
    oauthClientId: '',
    oauthScope: '',
    oauthClientAuth: 'client_secret',
    secrets: {},
    hmacKeyId: 'k1',
    headers: [{ name: '', value: '' }],
    replacing: [],
    enabled: true,
    identityMode,
    reason: '',
    sources: '',
    minSeverity: '',
    categories: '',
    projects: '',
    types: '',
    contentLevel: profile.contentLevels[0] ?? 'metadata',
  };
}

function optionText(options: SinkRecord['options'], key: string): string {
  const value = options?.[key];
  if (typeof value === 'string') return value;
  return Array.isArray(value) ? value.filter((item) => typeof item === 'string').join(', ') : '';
}

/** The form of a stored sink. Every secret field starts empty: it is never read back. */
export function sinkFormOf(sink: SinkRecord, profile: SinkProfile): SinkForm {
  const base = emptySinkForm(profile, sink.identity_mode === 'identified' ? 'identified' : 'pseudonymous');
  const options = sink.options;
  return {
    ...base,
    name: sink.name,
    type: profile.types.find((type) => type === sink.type) ?? base.type,
    target: sink.target,
    format: sink.format,
    framing: sink.framing,
    maxBatchBytes: sink.max_batch_bytes == null ? '' : String(sink.max_batch_bytes),
    authMode: sink.auth_mode,
    egressAllowlist: optionText(options, 'egressAllowlist'),
    hecAck: optionText(options, 'ack'),
    hecIndex: optionText(options, 'index'),
    oauthTokenUrl: optionText(options, 'tokenUrl'),
    oauthClientId: optionText(options, 'clientId'),
    oauthScope: optionText(options, 'scope'),
    oauthClientAuth:
      optionText(options, 'clientAuth') === 'client_assertion_certificate'
        ? 'client_assertion_certificate'
        : 'client_secret',
    enabled: sink.enabled,
    sources: (sink.filter.sources ?? []).join(', '),
    minSeverity: sink.filter.min_severity ?? '',
    categories: (sink.filter.categories ?? []).join(', '),
    projects: (sink.filter.projects ?? []).join(', '),
    types: (sink.filter.types ?? []).join(', '),
    contentLevel: profile.contentLevels.find((level) => level === sink.content_level) ?? base.contentLevel,
  };
}

/** A type change resets what the new type cannot take; a format change keeps framing and auth valid. */
export function withType(form: SinkForm, type: SinkType, profile: SinkProfile): SinkForm {
  return { ...form, type, ...typeDefaults(type, profile) };
}

export function withFormat(form: SinkForm, format: string): SinkForm {
  const framings = framingsFor(form.type, format);
  const authModes = authModesFor(form.type, format);
  return {
    ...form,
    format,
    framing: framings.includes(form.framing) ? form.framing : (framings[0] ?? 'envelope'),
    authMode: authModes.includes(form.authMode) ? form.authMode : (authModes[0] ?? 'hmac'),
  };
}

/** Space or comma separated words, without blanks. */
export function splitWords(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((word) => word.trim())
    .filter((word) => word !== '');
}

/** The stable refusal codes of the routes the form can tell before sending, by field. */
export type SinkFormErrors = Readonly<Partial<Record<string, string>>>;

/** What the form validates against: the deployment default and the secrets already stored. */
export interface SinkFormContext {
  readonly profile: SinkProfile;
  readonly deploymentIdentityMode: IdentityMode;
  /** `undefined` for a new sink. */
  readonly editing: SinkRecord | undefined;
}

/** Whether a stored secret is set on the sink being edited. */
export function storedSecret(editing: SinkRecord | undefined, name: SinkSecretName): boolean {
  return editing?.secrets.some((secret) => secret.name === name && secret.set) ?? false;
}

/** Whether the field of a secret is open for a value: a new sink, an unset secret, or "Replace". */
export function secretEditable(form: SinkForm, editing: SinkRecord | undefined, name: SinkSecretName): boolean {
  return !storedSecret(editing, name) || form.replacing.includes(name);
}

/** The header rows with a name; blank rows are ignored. */
export function filledHeaders(form: SinkForm): SinkHeader[] {
  return form.headers.filter((header) => header.name.trim() !== '' || header.value !== '');
}

function secretTyped(form: SinkForm, name: SinkSecretName): boolean {
  return isHeaderSecret(name) ? filledHeaders(form).length > 0 : (form.secrets[name] ?? '') !== '';
}

function headerError(form: SinkForm): string | undefined {
  const headers = filledHeaders(form);
  if (headers.length > MAX_STATIC_HEADERS) return 'static_headers_too_many';
  return headers.some((header) => !/^[A-Za-z0-9!#$%&'*+.^_`|~-]+$/.test(header.name.trim()) || header.value === '')
    ? 'sink_secret_invalid'
    : undefined;
}

function textSecretError(name: SinkSecretName, value: string): string | undefined {
  if (name === 'hec_token')
    return value.length < 8 || value.length > 4096 || /\s/.test(value) ? 'sink_secret_invalid' : undefined;
  if (name === 'oauth_client_secret')
    return value.length < 8 || value.length > 4096 ? 'sink_secret_invalid' : undefined;
  // The signing key's MinSecretBytes (auditexport/keys.go).
  if (name === 'hmac_keys') return new TextEncoder().encode(value).length < 32 ? 'sink_secret_invalid' : undefined;
  return undefined;
}

function secretErrors(form: SinkForm, ctx: SinkFormContext): Record<string, string> {
  const errors: Record<string, string> = {};
  const { required, optional } = secretsFor(form.authMode, form.oauthClientAuth);
  for (const name of [...required, ...optional]) {
    if (!secretEditable(form, ctx.editing, name)) continue;
    if (!secretTyped(form, name)) {
      if (required.includes(name)) errors[`secret.${name}`] = 'sink_secret_required';
      continue;
    }
    const invalid = isHeaderSecret(name) ? headerError(form) : textSecretError(name, form.secrets[name] ?? '');
    if (invalid !== undefined) errors[`secret.${name}`] = invalid;
  }
  if (
    required.includes('hmac_keys') &&
    secretEditable(form, ctx.editing, 'hmac_keys') &&
    form.hmacKeyId.trim() === ''
  ) {
    errors['secret.hmac_keys'] = 'sink_secret_invalid';
  }
  return errors;
}

const INVALID = 'invalid_sink_definition';

/** The target parsed as a URL, or undefined when it is not one. */
function parsedTarget(target: string): URL | undefined {
  try {
    return new URL(target);
  } catch {
    return undefined;
  }
}

/** An OTLP gRPC target given as host:port, without a scheme. */
function bareTargetError(target: string): string | undefined {
  return /[\s@]/.test(target) ? INVALID : undefined;
}

/** Whether the URL holds credentials, a query or a fragment, which the route refuses. */
function urlCarriesExtras(url: URL, target: string): boolean {
  return url.username !== '' || url.password !== '' || target.includes('?') || target.includes('#');
}

/** The target as the route reads it: an http(s) URL without credentials, a query or a fragment. */
function targetError(form: SinkForm): string | undefined {
  const target = form.target.trim();
  if (target === '') return INVALID;
  if (form.type === 'otlp' && !target.includes('://')) return bareTargetError(target);
  const url = parsedTarget(target);
  if (url === undefined || urlCarriesExtras(url, target)) return INVALID;
  const scheme = url.protocol.replace(':', '');
  const schemes = form.type === 'syslog' ? ['syslog+tls'] : ['http', 'https'];
  if (!schemes.includes(scheme)) return INVALID;
  const needsAllowlist = scheme === 'http' && takesEgressAllowlist(form.type);
  return needsAllowlist && splitWords(form.egressAllowlist).length === 0 ? 'sink_http_needs_allowlist' : undefined;
}

function nameError(form: SinkForm, ctx: SinkFormContext): string | undefined {
  if (ctx.editing !== undefined) return undefined;
  return new RegExp(`^[a-z0-9_]{1,${ctx.profile.maxNameLength}}$`).test(form.name) ? undefined : 'sink_name_invalid';
}

/** The batch limit: only on create, only for a type that takes it, within the route's bounds. */
function batchBytesError(form: SinkForm, ctx: SinkFormContext): string | undefined {
  const bytes = form.maxBatchBytes.trim();
  if (bytes === '' || ctx.editing !== undefined) return undefined;
  const value = Number(bytes);
  const inRange = Number.isInteger(value) && value >= MIN_BATCH_BYTES && value <= MAX_BATCH_BYTES;
  return takesBatchBytes(form.type) && inRange ? undefined : INVALID;
}

function hecAckError(form: SinkForm): string | undefined {
  const chosen = form.hecAck === 'required' || form.hecAck === 'off';
  return form.format === SPLUNK_HEC && !chosen ? 'hec_ack_required' : undefined;
}

function oauthError(form: SinkForm): string | undefined {
  if (form.authMode !== OAUTH2) return undefined;
  return form.oauthTokenUrl.trim() === '' || form.oauthClientId.trim() === '' ? INVALID : undefined;
}

/** The type's catalogue: a format, framing and auth mode the type (and format) takes. */
function catalogueErrors(form: SinkForm, ctx: SinkFormContext): Record<string, string | undefined> {
  return {
    format: ctx.profile.formats(form.type).includes(form.format) ? undefined : INVALID,
    framing: framingsFor(form.type, form.format).includes(form.framing) ? undefined : INVALID,
    authMode: authModesFor(form.type, form.format).includes(form.authMode) ? undefined : INVALID,
  };
}

/** Drops the fields without an error. */
function defined(errors: Record<string, string | undefined>): Record<string, string> {
  const kept: Record<string, string> = {};
  for (const [field, code] of Object.entries(errors)) if (code !== undefined) kept[field] = code;
  return kept;
}

function definitionErrors(form: SinkForm, ctx: SinkFormContext): Record<string, string> {
  return defined({
    name: nameError(form, ctx),
    target: targetError(form),
    ...catalogueErrors(form, ctx),
    hecAck: hecAckError(form),
    oauth: oauthError(form),
    maxBatchBytes: batchBytesError(form, ctx),
    projects: parseProjectIds(form.projects) === undefined ? 'invalid_request' : undefined,
  });
}

/** Whether the change names `identified` where the deployment default is pseudonymous: it needs a reason. */
export function needsReidentifyReason(form: SinkForm, ctx: SinkFormContext): boolean {
  if (form.identityMode !== 'identified' || ctx.deploymentIdentityMode !== 'pseudonymous') return false;
  return ctx.editing?.identity_mode !== 'identified';
}

function identityErrors(form: SinkForm, ctx: SinkFormContext): Record<string, string> {
  const errors: Record<string, string> = {};
  if (!ctx.profile.identityModes.includes(form.identityMode)) errors.identityMode = 'sink_above_identity_ceiling';
  if (!ctx.profile.contentLevels.includes(form.contentLevel)) errors.contentLevel = 'sink_above_content_ceiling';
  if (needsReidentifyReason(form, ctx) && form.reason.trim() === '') errors.reason = 'reidentify_reason_required';
  if (form.reason.length > MAX_REASON_LENGTH) errors.reason = 'sink_reason_too_long';
  return errors;
}

/** Every refusal the form can tell before sending, by field; empty when the body may go. */
export function validateSinkForm(form: SinkForm, ctx: SinkFormContext): SinkFormErrors {
  return { ...definitionErrors(form, ctx), ...secretErrors(form, ctx), ...identityErrors(form, ctx) };
}

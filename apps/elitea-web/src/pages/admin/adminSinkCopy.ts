/**
 * The words of the export sink forms (ADR-0058 section 6; E4.17 issue 2666,
 * E4.13b issue 2664): option labels, and one sentence per stable refusal
 * code the routes answer (v2.yaml `AuditExportSinkError.code`) or the form
 * tells before sending. A refusal is shown with its code, so an operator
 * can find it in the runbook; a code this build does not know shows the
 * server's own sentence.
 */
import { t } from '@/shared/i18n';

const AUTH_MODES: Readonly<Record<string, () => string>> = {
  hmac: () => t('pages.admin.sinkForm.auth.hmac', 'HMAC signature'),
  static_header: () => t('pages.admin.sinkForm.auth.staticHeader', 'Static headers'),
  static_header_hmac: () => t('pages.admin.sinkForm.auth.staticHeaderHmac', 'Static headers and HMAC signature'),
  hec_token: () => t('pages.admin.sinkForm.auth.hecToken', 'Splunk HEC token'),
  oauth2_client_credentials: () => t('pages.admin.sinkForm.auth.oauth2', 'OAuth2 client credentials'),
  headers: () => t('pages.admin.sinkForm.auth.headers', 'OTLP headers'),
  tls: () => t('pages.admin.sinkForm.auth.tls', 'TLS (optional client certificate)'),
};

export function authModeLabel(mode: string): string {
  return AUTH_MODES[mode]?.() ?? mode;
}

const SECRETS: Readonly<Record<string, () => string>> = {
  hmac_keys: () => t('pages.admin.sinkForm.secret.hmacKeys', 'HMAC key'),
  static_headers: () => t('pages.admin.sinkForm.secret.staticHeaders', 'Static headers'),
  otlp_headers: () => t('pages.admin.sinkForm.secret.otlpHeaders', 'OTLP headers'),
  hec_token: () => t('pages.admin.sinkForm.secret.hecToken', 'HEC token'),
  oauth_client_secret: () => t('pages.admin.sinkForm.secret.oauthClientSecret', 'OAuth2 client secret'),
  oauth_client_key: () => t('pages.admin.sinkForm.secret.oauthClientKey', 'Client assertion key and certificate (PEM)'),
  client_key: () => t('pages.admin.sinkForm.secret.clientKey', 'Client key and certificate (PEM)'),
};

export function secretLabel(name: string): string {
  return SECRETS[name]?.() ?? name;
}

const CONTENT_LEVELS: Readonly<Record<string, () => string>> = {
  metadata: () => t('pages.admin.sinkForm.content.metadata', 'Metadata only'),
  reference: () => t('pages.admin.sinkForm.content.reference', 'Metadata and signed references'),
  excerpt: () => t('pages.admin.sinkForm.content.excerpt', 'Metadata, references and excerpts'),
};

export function contentLevelLabel(level: string): string {
  return CONTENT_LEVELS[level]?.() ?? level;
}

/** One sentence per stable code. */
const REFUSALS: Readonly<Record<string, () => string>> = {
  administrator_sinks_disabled: () =>
    t(
      'pages.admin.sinkForm.refusal.administratorSinksDisabled',
      'Administrator sinks are switched off by the operator (main.auditExport.administratorSinks.enabled).',
    ),
  project_sinks_disabled: () =>
    t('pages.admin.sinkForm.refusal.projectSinksDisabled', 'The platform does not allow project export sinks.'),
  reidentify_forbidden: () =>
    t(
      'pages.admin.sinkForm.refusal.reidentifyForbidden',
      'An identified sink under a pseudonymous deployment default needs the security.signals.reidentify permission from your standing roles.',
    ),
  reidentify_reason_required: () =>
    t(
      'pages.admin.sinkForm.refusal.reidentifyReasonRequired',
      'Give the reason this receiver needs identified events.',
    ),
  sink_reason_too_long: () =>
    t('pages.admin.sinkForm.refusal.reasonTooLong', 'The reason is longer than 500 characters.'),
  sink_target_not_allowed: () =>
    t(
      'pages.admin.sinkForm.refusal.targetNotAllowed',
      'The target is not on the operator allowlist (main.auditExport.allowedTargets).',
    ),
  sink_credential_not_approved: () =>
    t(
      'pages.admin.sinkForm.refusal.credentialNotApproved',
      'The operator has not approved this credential for the shared target.',
    ),
  sink_name_invalid: () =>
    t('pages.admin.sinkForm.refusal.nameInvalid', 'Use lower-case letters, digits and underscores only.'),
  sink_name_taken: () => t('pages.admin.sinkForm.refusal.nameTaken', 'A sink with this name exists.'),
  sink_secret_required: () =>
    t('pages.admin.sinkForm.refusal.secretRequired', 'This authentication mode needs this secret.'),
  sink_secret_invalid: () =>
    t('pages.admin.sinkForm.refusal.secretInvalid', 'This secret is not in the form the sink sends with.'),
  static_headers_too_many: () =>
    t('pages.admin.sinkForm.refusal.headersTooMany', 'A sink sends one to four static headers.'),
  invalid_sink_definition: () =>
    t('pages.admin.sinkForm.refusal.invalidDefinition', 'This value is not valid for the sink type and format.'),
  sink_http_needs_allowlist: () =>
    t(
      'pages.admin.sinkForm.refusal.httpNeedsAllowlist',
      'A plain http receiver must be named in the egress allowlist; otherwise use https.',
    ),
  hec_ack_required: () =>
    t(
      'pages.admin.sinkForm.refusal.hecAckRequired',
      'Splunk HEC needs the acknowledgement stated: required (Splunk Enterprise) or off (Splunk Cloud Platform).',
    ),
  sink_above_identity_ceiling: () =>
    t(
      'pages.admin.sinkForm.refusal.aboveIdentityCeiling',
      'This identity mode is above the platform ceiling for project sinks.',
    ),
  sink_above_content_ceiling: () =>
    t(
      'pages.admin.sinkForm.refusal.aboveContentCeiling',
      'This content level is above the platform ceiling for project sinks.',
    ),
  sink_type_immutable: () => t('pages.admin.sinkForm.refusal.typeImmutable', 'The type of a sink does not change.'),
  sink_not_administrator: () =>
    t('pages.admin.sinkForm.refusal.notAdministrator', 'An operator sink is changed in the chart values, not here.'),
  sink_not_found: () => t('pages.admin.sinkForm.refusal.notFound', 'The sink no longer exists.'),
  sink_store_unavailable: () => t('pages.admin.sinkForm.refusal.storeUnavailable', 'The sink store is not available.'),
  sink_secret_key_unavailable: () =>
    t('pages.admin.sinkForm.refusal.secretKeyUnavailable', 'The deployment holds no key to seal sink secrets.'),
  invalid_request: () => t('pages.admin.sinkForm.refusal.invalidRequest', 'This value is not valid.'),
  backfill_reason_required: () =>
    t('pages.admin.sinkForm.refusal.backfillReasonRequired', 'A backfill needs a reason.'),
  backfill_reason_too_long: () =>
    t('pages.admin.sinkForm.refusal.backfillReasonTooLong', 'The reason is longer than 500 characters.'),
  backfill_start_too_old: () =>
    t(
      'pages.admin.sinkForm.refusal.backfillTooOld',
      'The start is older than the backfill bound (main.auditExport.backfillMaxAge).',
    ),
  backfill_start_in_future: () => t('pages.admin.sinkForm.refusal.backfillInFuture', 'The start is in the future.'),
  backfill_sink_not_started: () =>
    t(
      'pages.admin.sinkForm.refusal.backfillNotStarted',
      'The sink has not sent anything yet, so there is nothing to send again.',
    ),
};

/** The sentence for a code, with the code: `undefined` for a code this build does not know. */
export function refusalSentence(code: string): string | undefined {
  const sentence = REFUSALS[code]?.();
  return sentence === undefined ? undefined : `${sentence} (${code})`;
}

/** A route refusal as shown: the known sentence with its code, else the server's sentence with its code. */
export function routeRefusalText(
  code: string | undefined,
  serverSentence: string | undefined,
  fallback: string,
): string {
  if (code !== undefined) return refusalSentence(code) ?? `${serverSentence ?? fallback} (${code})`;
  return serverSentence ?? fallback;
}

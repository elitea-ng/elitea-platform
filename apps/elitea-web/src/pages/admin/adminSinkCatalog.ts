/**
 * What an export sink form may offer (ADR-0058 section 6; E4.17 issue 2666,
 * E4.13b issue 2664), restated from the server's sink type registry
 * (`services/elitea-main/internal/auditexport/sink_types.go`, `auth.go`,
 * `hec.go`, `oauth2.go`) so the form never offers a combination the server
 * would refuse:
 *
 * - each type's formats, framings and authentication modes (the first is the
 *   default);
 * - format `splunk_hec` writes its own body (framing `envelope` only) and
 *   takes auth mode `hec_token` only, and no other format takes `hec_token`;
 * - the sealed secrets each auth mode reads, by name.
 *
 * Two profiles: the administrator form (every type) and the project form,
 * a webhook of format `elitea` or `ocsf` whose identity mode and content
 * level are capped by the platform ceilings (E4.13a).
 */

export type SinkType = 'otlp' | 'webhook' | 'syslog';
export type IdentityMode = 'identified' | 'pseudonymous';
export type ContentLevel = 'metadata' | 'reference' | 'excerpt';
export type OAuthClientAuth = 'client_secret' | 'client_assertion_certificate';

/** The sealed secret names of v2.yaml `AuditExportSinkSecrets`. */
export type SinkSecretName =
  | 'hmac_keys'
  | 'static_headers'
  | 'otlp_headers'
  | 'hec_token'
  | 'oauth_client_secret'
  | 'oauth_client_key'
  | 'client_key';

export const SPLUNK_HEC = 'splunk_hec';
const HEC_TOKEN = 'hec_token';
export const OAUTH2 = 'oauth2_client_credentials';

/** The most static headers one sink sends (`static_headers`: one to four). */
export const MAX_STATIC_HEADERS = 4;

export const MIN_BATCH_BYTES = 16_384;
export const MAX_BATCH_BYTES = 4_194_304;
export const MAX_REASON_LENGTH = 500;

export const SEVERITIES = ['info', 'low', 'medium', 'high', 'critical'] as const;
const CONTENT_LEVELS: readonly ContentLevel[] = ['metadata', 'reference', 'excerpt'];
const IDENTITY_MODES: readonly IdentityMode[] = ['identified', 'pseudonymous'];

interface TypeSpec {
  readonly formats: readonly string[];
  readonly framings: readonly string[];
  readonly authModes: readonly string[];
}

const WEBHOOK_AUTH = ['hmac', 'static_header', 'static_header_hmac', OAUTH2] as const;

const TYPES: Readonly<Record<SinkType, TypeSpec>> = {
  webhook: {
    formats: ['elitea', 'ocsf', SPLUNK_HEC],
    framings: ['envelope', 'json_array', 'ndjson'],
    authModes: [...WEBHOOK_AUTH, HEC_TOKEN],
  },
  otlp: { formats: ['elitea'], framings: ['envelope'], authModes: ['headers'] },
  syslog: { formats: ['cef', 'json'], framings: ['octet_counting'], authModes: ['tls'] },
};

/** What one form may offer. */
export interface SinkProfile {
  readonly kind: 'administrator' | 'project';
  readonly types: readonly SinkType[];
  /** The longest name the route takes (`^[a-z0-9_]{1,N}$`). */
  readonly maxNameLength: number;
  /** The identity modes offered; the project form stops at the ceiling. */
  readonly identityModes: readonly IdentityMode[];
  readonly contentLevels: readonly ContentLevel[];
  /** The project form offers no `splunk_hec` (the route answers project_sink_unsupported). */
  readonly formats: (type: SinkType) => readonly string[];
}

export const ADMIN_SINK_PROFILE: SinkProfile = {
  kind: 'administrator',
  types: ['webhook', 'otlp', 'syslog'],
  maxNameLength: 64,
  identityModes: IDENTITY_MODES,
  contentLevels: CONTENT_LEVELS,
  formats: (type) => TYPES[type].formats,
};

/** The identity modes at or below a ceiling: `pseudonymous` is below `identified`. */
function identityModesUpTo(ceiling: IdentityMode): IdentityMode[] {
  return ceiling === 'identified' ? ['pseudonymous', 'identified'] : ['pseudonymous'];
}

/** The content levels at or below a ceiling. */
function contentLevelsUpTo(ceiling: ContentLevel): ContentLevel[] {
  return CONTENT_LEVELS.slice(0, CONTENT_LEVELS.indexOf(ceiling) + 1);
}

/** The project form under the platform ceilings (`GET /projects/{id}/audit_export/settings`). */
export function projectSinkProfile(identityCeiling: IdentityMode, contentCeiling: ContentLevel): SinkProfile {
  return {
    kind: 'project',
    types: ['webhook'],
    maxNameLength: 40,
    identityModes: identityModesUpTo(identityCeiling),
    contentLevels: contentLevelsUpTo(contentCeiling),
    formats: () => ['elitea', 'ocsf'],
  };
}

export function isContentLevel(value: string): value is ContentLevel {
  return (CONTENT_LEVELS as readonly string[]).includes(value);
}

export function isSinkType(value: string): value is SinkType {
  return value === 'webhook' || value === 'otlp' || value === 'syslog';
}

/** The framings a type takes with a format: `splunk_hec` writes its own body. */
export function framingsFor(type: SinkType, format: string): readonly string[] {
  return format === SPLUNK_HEC ? ['envelope'] : TYPES[type].framings;
}

/** The auth modes a type takes with a format: `hec_token` is `splunk_hec`'s only, and only its. */
export function authModesFor(type: SinkType, format: string): readonly string[] {
  if (type !== 'webhook') return TYPES[type].authModes;
  return format === SPLUNK_HEC ? [HEC_TOKEN] : WEBHOOK_AUTH;
}

/** Whether the type takes `max_batch_bytes` (the webhook only). */
export function takesBatchBytes(type: SinkType): boolean {
  return type === 'webhook';
}

/** Whether the type reads `options.egressAllowlist` (the webhook: a plain-http receiver needs it). */
export function takesEgressAllowlist(type: SinkType): boolean {
  return type === 'webhook';
}

/**
 * The sealed secrets a definition reads: `required` must be set (typed now,
 * or stored already), `optional` may be. The pseudonym key is generated
 * when absent and is not on the form.
 */
export function secretsFor(
  authMode: string,
  clientAuth: OAuthClientAuth,
): { readonly required: readonly SinkSecretName[]; readonly optional: readonly SinkSecretName[] } {
  switch (authMode) {
    case 'hmac':
      return { required: ['hmac_keys'], optional: [] };
    case 'static_header':
      return { required: ['static_headers'], optional: [] };
    case 'static_header_hmac':
      return { required: ['static_headers', 'hmac_keys'], optional: [] };
    case HEC_TOKEN:
      return { required: ['hec_token'], optional: [] };
    case OAUTH2:
      return { required: [clientAuth === 'client_secret' ? 'oauth_client_secret' : 'oauth_client_key'], optional: [] };
    case 'headers':
      return { required: [], optional: ['otlp_headers'] };
    case 'tls':
      return { required: [], optional: ['client_key'] };
    default:
      return { required: [], optional: [] };
  }
}

/** Whether a secret is a header list (edited as name and value rows). */
export function isHeaderSecret(name: SinkSecretName): boolean {
  return name === 'static_headers' || name === 'otlp_headers';
}

/** The first format, framing and auth mode of a type: what a type change resets to. */
export function typeDefaults(
  type: SinkType,
  profile: SinkProfile,
): { format: string; framing: string; authMode: string } {
  const format = profile.formats(type)[0] ?? 'elitea';
  return {
    format,
    framing: framingsFor(type, format)[0] ?? 'envelope',
    authMode: authModesFor(type, format)[0] ?? 'hmac',
  };
}

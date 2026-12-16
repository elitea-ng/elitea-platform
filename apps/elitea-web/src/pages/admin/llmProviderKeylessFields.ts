/**
 * The fields a keyless (workload identity) credential carries instead of a
 * stored key, with the formats the server and gateway check on save. Keys are
 * the gateway's `credentialData` names.
 */
import { t } from '@/shared/i18n';

import type { LlmProviderType } from './api/adminLlmProvidersApi';

export interface ProviderField {
  /** The `data` key. The gateway's name, never a prettier one. */
  readonly key: string;
  readonly label: string;
  /**
   * A secret is never read back, so on an edit an untouched secret field sends
   * nothing and the stored value survives.
   */
  readonly secret: boolean;
  readonly required: boolean;
  readonly placeholder?: string;
  /** Rendered as a multi-line field — a service-account document, not a token. */
  readonly multiline?: boolean;
  /**
   * `boolean` renders a checkbox and sends a JSON boolean. The gateway decodes
   * such a field into a Go `bool`, so the string "true" would fail the decode
   * and drop the whole credential row. The form state holds "true"/"false",
   * which is also how the listing's `settings` reports it.
   */
  readonly kind?: 'text' | 'boolean';
  /** Shown under the control. */
  readonly helperText?: string;
  /** A non-empty value must match this; the gateway and server check the same shape. */
  readonly pattern?: RegExp;
  /** Said under the control when `pattern` does not match. */
  readonly invalidText?: string;
}

/** `api_base` is common to every provider, and is never secret. */
export function endpointField(required: boolean, placeholder: string): ProviderField {
  return {
    key: 'api_base',
    label: t('pages.admin.llmProviders.field.apiBase', 'Endpoint (api_base)'),
    secret: false,
    required,
    placeholder,
  };
}


const GUID = /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/;

function guidField(key: string, label: string, helperText: string): ProviderField {
  return {
    key,
    label,
    secret: false,
    required: false,
    helperText,
    pattern: GUID,
    invalidText: t('pages.admin.llmProviders.invalid.guid', 'Enter a GUID, like 00000000-0000-0000-0000-000000000000.'),
  };
}

export const AWS_REGION_FIELD: ProviderField = {
  key: 'aws_region_name',
  label: t('pages.admin.llmProviders.field.awsRegion', 'AWS region'),
  secret: false,
  required: true,
  placeholder: 'us-east-1',
  pattern: /^(?!cn-)[a-z]{2}(-gov)?-[a-z]+-\d$/,
  invalidText: t('pages.admin.llmProviders.invalid.awsRegion', 'Enter a region like us-east-1. China regions are not supported.'),
};

/** What each keyless type asks for, in place of its stored key. */
export const WORKLOAD_IDENTITY_FIELDS: Readonly<Partial<Record<LlmProviderType, readonly ProviderField[]>>> = {
  amazon_bedrock: [
    AWS_REGION_FIELD,
    {
      key: 'aws_role_arn',
      label: t('pages.admin.llmProviders.field.awsRoleArn', 'IAM role ARN'),
      secret: false,
      required: false,
      placeholder: 'arn:aws:iam::123456789012:role/elitea-bedrock',
      helperText: t(
        'pages.admin.llmProviders.field.awsRoleArnHelp',
        'Required unless the gateway runs on EKS with IRSA or Pod Identity and should use its own role.',
      ),
      pattern: /^arn:aws(-us-gov)?:iam::\d{12}:role\/[\w+=,.@/-]{1,512}$/,
      invalidText: t('pages.admin.llmProviders.invalid.awsRoleArn', 'Enter a role ARN like arn:aws:iam::123456789012:role/name.'),
    },
    {
      key: 'aws_role_session_name',
      label: t('pages.admin.llmProviders.field.awsRoleSessionName', 'Role session name'),
      secret: false,
      required: false,
      placeholder: 'elitea-llm-gateway',
      pattern: /^[\w+=,.@-]{2,64}$/,
      invalidText: t(
        'pages.admin.llmProviders.invalid.awsRoleSessionName',
        'Use 2 to 64 letters, digits or + = , . @ _ -.',
      ),
    },
  ],
  azure_open_ai: [
    endpointField(true, 'https://<resource>.openai.azure.com'),
    {
      key: 'api_version',
      label: t('pages.admin.llmProviders.field.apiVersion', 'API version'),
      secret: false,
      required: false,
      placeholder: '2024-02-01',
    },
    guidField(
      'azure_tenant_id',
      t('pages.admin.llmProviders.field.azureTenantId', 'Tenant ID'),
      t(
        'pages.admin.llmProviders.field.azureTenantIdHelp',
        'Needed when the gateway runs outside AKS. On AKS it defaults to the workload identity webhook value.',
      ),
    ),
    guidField(
      'azure_client_id',
      t('pages.admin.llmProviders.field.azureClientId', 'Client ID'),
      t(
        'pages.admin.llmProviders.field.azureClientIdHelp',
        'Needed when the gateway runs outside AKS. With a managed identity, empty uses the system-assigned one.',
      ),
    ),
  ],
  vertex_ai: [
    {
      key: 'vertex_project',
      label: t('pages.admin.llmProviders.field.vertexProject', 'Google Cloud project'),
      secret: false,
      required: true,
    },
    {
      key: 'vertex_location',
      label: t('pages.admin.llmProviders.field.vertexLocation', 'Location'),
      secret: false,
      required: true,
      placeholder: 'us-central1',
    },
    {
      key: 'vertex_workload_identity_provider',
      label: t('pages.admin.llmProviders.field.vertexWifProvider', 'Workload identity provider'),
      secret: false,
      required: false,
      placeholder: 'projects/123456789/locations/global/workloadIdentityPools/<pool>/providers/<provider>',
      helperText: t(
        'pages.admin.llmProviders.field.vertexWifProviderHelp',
        'Needed when the gateway runs outside GKE. Leave empty on GKE.',
      ),
      // The server's pattern: an optional //iam.googleapis.com/ prefix (the
      // full resource name the Google console shows) and its id shape.
      pattern:
        /^(\/\/iam\.googleapis\.com\/)?projects\/\d{1,20}\/locations\/global\/workloadIdentityPools\/[a-z0-9-]{4,32}\/providers\/[a-z0-9-]{4,32}$/,
      invalidText: t(
        'pages.admin.llmProviders.invalid.vertexWifProvider',
        'Enter projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>.',
      ),
    },
    {
      key: 'vertex_service_account',
      label: t('pages.admin.llmProviders.field.vertexServiceAccount', 'Service account to impersonate'),
      secret: false,
      required: false,
      placeholder: 'name@project.iam.gserviceaccount.com',
      pattern: /^[a-z0-9-]{1,63}@[a-z0-9-]{1,63}\.iam\.gserviceaccount\.com$/,
      invalidText: t(
        'pages.admin.llmProviders.invalid.vertexServiceAccount',
        'Enter a service account email ending in .iam.gserviceaccount.com.',
      ),
    },
  ],
};

export const TOKEN_AUDIENCE_FIELD: ProviderField = {
  key: 'token_audience',
  label: t('pages.admin.llmProviders.field.tokenAudience', 'Token audience'),
  secret: false,
  required: false,
  helperText: t(
    'pages.admin.llmProviders.field.tokenAudienceHelp',
    'Optional. The audience of the Google ID token sent to DIAL. Empty uses the endpoint origin.',
  ),
};

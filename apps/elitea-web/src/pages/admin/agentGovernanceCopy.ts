/**
 * The names the governed agent pages give to a contract value or a record
 * (ADR-0039, issue 4133). A value this build does not know is shown as the
 * server sent it.
 */
import { t } from '@/shared/i18n';

import type { AgentIdentityBinding, CredentialReferenceChoice, ExternalAgentIdentity } from './api/adminAgentGovernanceApi';

export const IDENTITY_MODES = ['dedicated_agent', 'runtime_domain_binding', 'elitea_native'] as const;

export function identityModeLabel(mode: string): string {
  switch (mode) {
    case 'dedicated_agent':
      return t('pages.admin.agentIdentities.mode.dedicated', 'Dedicated agent identity');
    case 'runtime_domain_binding':
      return t('pages.admin.agentIdentities.mode.runtimeDomain', 'Runtime domain identity');
    case 'elitea_native':
      return t('pages.admin.agentIdentities.mode.native', 'Platform-issued identity');
    default:
      return mode;
  }
}

/** A binding in one line, for a choice list and a confirmation: the records carry no agent name. */
export function identityName(row: AgentIdentityBinding): string {
  return t('pages.admin.agentIdentities.name', 'Agent {{agent}}, version {{version}}, project {{project}} ({{id}})', {
    agent: row.application_id,
    version: row.application_version_id,
    project: row.tenant_project_id,
    id: row.id,
  });
}

/** An external identity as provider, provider id and state. */
export function externalIdentityName(row: ExternalAgentIdentity): string {
  const subject = row.external_id ?? row.id;
  return `${row.provider} · ${subject} · ${row.state}`;
}

/** A credential reference as provider and target. Its locator is never shown. */
export function referenceName(row: CredentialReferenceChoice): string {
  return `${row.provider_type} · ${row.target_identity} · ${row.state}`;
}

export const GRANT_CAPABILITIES = ['use', 'reveal', 'manage', 'probe', 'approve'] as const;

export function capabilityLabel(capability: string): string {
  switch (capability) {
    case 'use':
      return t('pages.admin.credentialGrants.capability.use', 'Use');
    case 'reveal':
      return t('pages.admin.credentialGrants.capability.reveal', 'Reveal');
    case 'manage':
      return t('pages.admin.credentialGrants.capability.manage', 'Manage');
    case 'probe':
      return t('pages.admin.credentialGrants.capability.probe', 'Test the connection');
    case 'approve':
      return t('pages.admin.credentialGrants.capability.approve', 'Approve');
    default:
      return capability;
  }
}

/**
 * An obligation of a stored grant. The form offers `audit.sync` alone: the
 * credential broker cannot fulfil `require.approval`, and denies every use of
 * a grant that carries it.
 */
export function obligationLabel(obligation: string): string {
  switch (obligation) {
    case 'audit.sync':
      return t('pages.admin.credentialGrants.obligation.audit', 'Audit record written with each use');
    case 'require.approval':
      return t('pages.admin.credentialGrants.obligation.approval', 'Needs a person’s approval: each use is refused in this release');
    default:
      return obligation;
  }
}

export const MANDATE_KINDS = ['autonomous', 'delegated_background'] as const;

export function mandateKindLabel(kind: string): string {
  switch (kind) {
    case 'autonomous':
      return t('pages.admin.agentMandates.kind.autonomous', 'On its own authority');
    case 'delegated_background':
      return t('pages.admin.agentMandates.kind.delegated', 'For a user, in the background');
    default:
      return kind;
  }
}

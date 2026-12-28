/**
 * The console item ids a page passes to the read-only wrapper (ADR-0059
 * decision 6; R3.4b, issue 2613): the server's ids
 * (`internal/adminaccess/console.go`), so the level a page reads is the one
 * the capability document gives that item. A Configuration tab that stands
 * for its own item (R3.5a, issue 2535; R3.6, issue 2537) reads that item.
 */
import type { AdminConsoleAction } from './api/adminConsoleApi';

/**
 * The actions narrower than their page's item, for `useAdminActionControl`:
 * the capability document's action ids (`internal/adminaccess/console_actions.go`),
 * which name no permission (R4.9, issue 2623).
 */
export const ADMIN_ACTION = {
  usersManage: 'users_manage',
  roleCreate: 'role_create',
  roleRename: 'role_rename',
  roleDelete: 'role_delete',
  rolePermissionsEdit: 'role_permissions_edit',
  projectCreate: 'project_create',
  projectDelete: 'project_delete',
  projectsEdit: 'projects_edit',
  toolkitTypeManage: 'toolkit_type_manage',
  mcpCatalogueManage: 'mcp_catalogue_manage',
  retentionManage: 'retention_manage',
  legalHoldManage: 'legal_hold_manage',
  operationsManage: 'operations_manage',
  descriptorActivate: 'descriptor_activate',
  nativeClients: 'native_clients_manage',
  microsoftApps: 'microsoft_apps_manage',
  /** A guardrail row of Model limits and rules (the server also accepts the legacy governance name). */
  guardrailsManage: 'guardrails_manage',
  schedulesEdit: 'schedules_edit',
  secretsCreate: 'secrets_create',
  secretsEdit: 'secrets_edit',
  secretsDelete: 'secrets_delete',
  /** The Export tab of Security signals: the sink read, test and re-drive (no item carries it). */
  securityExportManage: 'security_export_manage',
  /** A rule's edit and reset on the Rules tab of Security signals (the item is read-level). */
  securitySignalsManage: 'security_signals_manage',
  /** A security signal's triage state and responses (the Security signals item is read-level). */
  securitySignalsReview: 'security_signals_review',
  /** Suspend agent from a signal drawer, with the review action. */
  safetySuspend: 'safety_suspend',
  /** The central evidence read of a non-member from a signal drawer. */
  runsEvidenceRead: 'runs_evidence_read',
  /** Open user from a signal drawer (no built-in role holds it). */
  securitySignalsReidentify: 'security_signals_reidentify',
  /** Throttle user from a signal drawer, with the review action (llm.policy.manage). */
  llmPolicyManage: 'llm_policy_manage',
  /** Propose and cancel a change of the credential governance mode (no item carries it). */
  credentialGovernanceModeManage: 'credential_governance_mode_manage',
  /** Confirm and decline a change of the credential governance mode (no item carries it). */
  credentialGovernanceModeApprove: 'credential_governance_mode_approve',
} as const satisfies Record<string, AdminConsoleAction>;

export const ADMIN_ITEM = {
  users: 'users',
  access: 'access',
  identityProviders: 'identity-providers',
  /** Not a page: the trust half of Identity providers and SCIM (R3.6). */
  identityTrust: 'identity-trust',
  scim: 'scim',
  projects: 'projects',
  appRequests: 'app-requests',
  providersModels: 'providers-models',
  modelsPricing: 'models-pricing',
  toolPrices: 'tool-prices',
  llmGovernance: 'llm-governance',
  budgetsAlerts: 'budgets-alerts',
  /** The registry, and its tabs: agent identities, grants and mandates (issue 4133). */
  agentRegistry: 'agent-registry',
  connectorRequests: 'connector-requests',
  delegationReview: 'delegation-review',
  toolkits: 'toolkits',
  credentialInventory: 'credential-inventory',
  permissionTrimming: 'permission-trimming',
  killSwitch: 'kill-switch',
  /** The Agent rules page: the small agent sections of Configuration (#4201). */
  agentPolicies: 'agent-policies',
  /** Break-glass request, approval and start (R3.10a), and the banner's End now (R3.10b). */
  breakGlass: 'break-glass',
  dataRetention: 'data-retention',
  configuration: 'configuration',
  branding: 'branding',
  email: 'email',
  aiInstructions: 'ai-instructions',
  schedulesTasks: 'schedules-tasks',
  serviceDescriptors: 'service-descriptors',
  secrets: 'secrets',
  clientApplications: 'client-applications',
} as const;

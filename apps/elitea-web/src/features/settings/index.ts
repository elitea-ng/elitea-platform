/**
 * Public API — spec §3.3: named exports only, curated (§3.5 budget: ≤20).
 *
 * `src/features/settings/` backs the settings domain's page-level
 * compositions in `src/pages/settings/` (Wave-2 unit A9, relocated here
 * from `src/routes/_shell/settings/` — see that unit's report). One
 * OBJECT BUNDLE per subdomain (same pattern established by
 * `widgets/chat-box`'s `participantSources`/`voiceHooks`/
 * `agentEditorHooks`) keeps the ~26 symbols pages/settings/** actually
 * needs down to a handful of slots — each bundle costs exactly 1 slot
 * regardless of property count.
 */
import { useUsersActions } from './lib/users/useUsersActions';
import { UsersPageContent } from './ui/users/UsersPageContent';

import { ServicePromptsBody } from './ui/system-prompts/ServicePromptsBody';
export type { PromptConfig } from './ui/system-prompts/ServicePrompts.types';

import { SecretsTable } from './ui/secrets/SecretsTable';
import { SecretsLoadError } from './ui/secrets/SecretsLoadError';
import { SecretValueCell } from './ui/secrets/SecretValueCell';
import { useSecretPermissions } from './lib/secrets/useSecretPermissions';

import { useWebhookPermissions } from './lib/webhooks/useWebhookPermissions';
import { generateWebhookSecret } from './lib/webhooks/webhookHelpers';
import { WebhookFormDialog } from './ui/webhooks/WebhookFormDialog';
export type { WebhookFormValues } from './ui/webhooks/WebhookFormDialog';
import { WebhookSecretDialog } from './ui/webhooks/WebhookSecretDialog';
import { WebhooksTable } from './ui/webhooks/WebhooksTable';
export type { WebhookViewRow } from './ui/webhooks/WebhooksTable';
// WebhookDeliveriesPanel is mounted BY WebhooksTable itself (the row expand
// toggle), not by pages/settings/Webhooks.tsx directly — it is exported here
// anyway, in the same bundle, so a future consumer (an admin-wide deliveries
// view, say) does not need a second entry point for #876's second half.
import { WebhookDeliveriesPanel } from './ui/webhooks/WebhookDeliveriesPanel';

import { useHttpActionRulePermissions } from './lib/http-actions/useHttpActionRulePermissions';
import { HttpActionRuleFormDialog } from './ui/http-actions/HttpActionRuleFormDialog';
export type { HttpActionRuleFormValues } from './ui/http-actions/HttpActionRuleFormDialog';
import { HttpActionRulesTable } from './ui/http-actions/HttpActionRulesTable';

import { useDbActionRulePermissions } from './lib/db-actions/useDbActionRulePermissions';
import { DbActionRuleFormDialog } from './ui/db-actions/DbActionRuleFormDialog';
import { DbActionRulesTable } from './ui/db-actions/DbActionRulesTable';


import { ProjectContextBody, ProjectContextToasts } from './ui/project-context/ProjectContextBody';
import { ProjectAIConfigurationSection } from './ui/project-general/ProjectAIConfigurationSection';
import { hasSavedProjectContext } from './lib/project-context/hasSavedContent';
import { readMarkdownImport } from './lib/project-context/readMarkdownImport';
import { ProjectContextEmptyState } from './ui/project-context/ProjectContextEmptyState';
import { ProjectParamsHeader } from './ui/project-context/ProjectParamsHeader';
import { projectContextStyles } from './ui/project-context/ProjectContext.styles';
// Type-only, so it costs no export slot (same as `PromptConfig` above). The
// page that persists an icon needs the shape the dialog emits.
export type { SelectedProjectIcon } from './ui/project-context/ProjectIconDialog';

import { formatLastLogin, selectLastLogin } from './lib/profile/lastLogin';
import { useDefaultModel } from './lib/profile/useDefaultModel';
import { ProfileFormContent } from './ui/profile/ProfileFormContent';
import { ProfileIdentity } from './ui/profile/ProfileIdentity';
import { ProfileValidationSchema, deserializeProfileFormData, serializeProfileFormData } from './lib/profile/profileUtils';
export type { ProfileFormValues } from './lib/profile/profileUtils';

import { ENVIRONMENT_FIELD_DEFAULTS, ENVIRONMENT_FIELD_ORDER, ENVIRONMENT_SECTION } from './lib/environment/environment.constants';
import { buildFieldDefinition, parseFieldValue, validateFieldValue } from './lib/environment/environmentField.helpers';
import { EnvironmentFieldRow } from './ui/environment/EnvironmentFieldRow';
export type { EnvironmentFieldDefinition } from './lib/environment/environmentField.helpers';
export type { ModelRow, ProviderGroup, ProviderRow, Purpose } from './lib/ai-configuration/providerModel';
export type { AddChoice } from './ui/ai-configuration/AddDialog';
export type { AddKind, PageActions } from './ui/ai-configuration/providerActions';
export type { RemoveTarget } from './ui/ai-configuration/RemoveDialog';

import { PreferencesFormContent } from './ui/preferences/PreferencesFormContent';

import { AIPersonalityFormContent } from './ui/ai-personality/AIPersonalityFormContent';
import { SettingsFormProvider } from './ui/ai-personality/SettingsFormProvider';
import { MemoryFormContent } from './ui/memory/MemoryFormContent';

import { AddDialog } from './ui/ai-configuration/AddDialog';
import { HowToCallDialog } from './ui/ai-configuration/HowToCallDialog';
import { ProjectConnectionPanel, useUserApiUrl } from './ui/ai-configuration/ProjectConnectionPanel';
import { ProviderDefaults } from './ui/ai-configuration/ProviderDefaults';
import { ProviderList } from './ui/ai-configuration/ProviderList';
import { ProviderToolbar } from './ui/ai-configuration/ProviderToolbar';
import { RemoveDialog } from './ui/ai-configuration/RemoveDialog';
import { RequestModelConnection } from './ui/ai-configuration/RequestModelConnection';
import { countByPurpose, groupByProvider } from './lib/ai-configuration/providerModel';
import { useConfigurationNavigation } from './lib/ai-configuration/useConfigurationNavigation';
import { useModelConfigurationLayer } from './lib/ai-configuration/useModelConfigurationLayer';
import { useProviderPage } from './lib/ai-configuration/useProviderPage';
import { useModelsQuery } from './api/ai-configuration/api';

/** Users tab (`pages/settings/Users.tsx`). */
export const usersFeature = { useUsersActions, UsersPageContent };

/** System-prompts tab (`pages/settings/ServicePrompts.tsx`). */
export const servicePromptsFeature = { ServicePromptsBody };

/**
 * Secrets tab (`pages/settings/Secrets.tsx`).
 *
 * `SecretValueCell` is also consumed by `pages/admin/AdminSecretsTable.tsx`
 * (unit A14): the GLOBAL vault is a different store with a different API, but
 * the masked-value cell — reveal toggle, and a copy that re-fetches the
 * plaintext instead of reading the rendered text — is the same component.
 */
export const secretsFeature = { SecretsTable, SecretsLoadError, SecretValueCell, useSecretPermissions };

/** Webhooks tab (`pages/settings/Webhooks.tsx`, #876). */
export const webhooksFeature = {
  useWebhookPermissions,
  generateWebhookSecret,
  WebhookFormDialog,
  WebhookSecretDialog,
  WebhooksTable,
  WebhookDeliveriesPanel,
};

/** HTTP and DB action rules tabs (`pages/settings/HttpActions.tsx`, `DbActions.tsx`, T-5D / T-5E). */
export const actionRulesFeature = {
  http: { useHttpActionRulePermissions, HttpActionRuleFormDialog, HttpActionRulesTable },
  db: { useDbActionRulePermissions, DbActionRuleFormDialog, DbActionRulesTable },
};

/** Project-context tab (`pages/settings/ProjectContext.tsx`). */
export const projectContextFeature = { ProjectContextBody, ProjectContextEmptyState, ProjectContextToasts, ProjectParamsHeader, hasSavedProjectContext, projectContextStyles, readMarkdownImport };

/**
 * General tab (`pages/settings/ProjectGeneral.tsx`) — the PROJECT section's
 * first tab and the tab `/settings` opens on.
 *
 * `ProjectParamsHeader` is NOT re-exported here: it lives in the
 * project-context bundle because that is where the file sits, and General
 * reaches it through `projectContextFeature`. One export per component.
 */
export const projectGeneralFeature = { ProjectAIConfigurationSection };

/**
 * Profile + Personalization tabs (`pages/settings/Profile.tsx`,
 * `pages/settings/Personalization.tsx`).
 */
export const profileFeature = { useDefaultModel, ProfileFormContent, ProfileIdentity, ProfileValidationSchema, deserializeProfileFormData, serializeProfileFormData, formatLastLogin, selectLastLogin };

/** Preferences tab (`pages/settings/Preferences.tsx`). */
export const preferencesFeature = { PreferencesFormContent };

/**
 * AI-Personality tab (`pages/settings/AIPersonality.tsx`).
 *
 * `SettingsFormProvider` is the save mechanism Settings › Memory shares —
 * one fetch, one Formik host, one `PUT /social/author` — which is why it is
 * exported from this bundle rather than duplicated in `memoryFeature`.
 */
export const aiPersonalityFeature = { AIPersonalityFormContent, SettingsFormProvider };

/** Memory tab (`pages/settings/Memory.tsx`) — hosted by `aiPersonalityFeature.SettingsFormProvider`. */
export const memoryFeature = { MemoryFormContent };

/** Environment tab (`pages/settings/Environment.tsx`). */
export const environmentFeature = { ENVIRONMENT_FIELD_DEFAULTS, ENVIRONMENT_FIELD_ORDER, ENVIRONMENT_SECTION, buildFieldDefinition, parseFieldValue, validateFieldValue, EnvironmentFieldRow };

/**
 * AI Providers (`pages/settings/AIConfiguration.tsx`): the providers of the
 * project with their models, the defaults, and the dialogs that add, remove
 * and explain.
 *
 * `RequestModelConnection` is the user-facing half of the moderation flow: a
 * member who cannot create a configuration asks an operator for a provider or
 * a model, over the same `centry.moderation_state` wire the App Catalogue's
 * "Request Access" card uses.
 *
 * `ProjectConnectionPanel` (the project's address, id and call samples) takes
 * only a project id, so General can host it too.
 */
export const aiConfigurationFeature = {
  AddDialog,
  HowToCallDialog,
  ProjectConnectionPanel,
  ProviderDefaults,
  ProviderList,
  ProviderToolbar,
  RemoveDialog,
  RequestModelConnection,
  countByPurpose,
  groupByProvider,
  useConfigurationNavigation,
  useModelConfigurationLayer,
  useModelsQuery,
  useProviderPage,
  useUserApiUrl,
};

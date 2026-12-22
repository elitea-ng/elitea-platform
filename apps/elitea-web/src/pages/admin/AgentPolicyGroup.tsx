/**
 * One heading of the Agent policies page: its sections stacked, one form each,
 * and one Save and Discard for the group (`./useAgentPolicyGroup.ts`). Each
 * section is drawn by the shared `ConfigurationSectionPanel`, the same layout
 * the Configuration page uses.
 */
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { CATALOGUE_SECTION_ID, useCatalogueModeGuard } from './CatalogueModeGuard';
import { ConfigurationSectionPanel } from './ConfigurationSectionPanel';
import type { AdminConfigSection } from './api/adminConfigurationApi';
import { ADMIN_ITEM } from './adminItemIds';
import { useAgentPolicyGroup, type PolicyBlock, type PolicyGroupState } from './useAgentPolicyGroup';

export interface AgentPolicyGroupProps {
  readonly id: string;
  readonly label: string;
  readonly sections: readonly AdminConfigSection[];
}

function BlockBody({ block, state }: { readonly block: PolicyBlock; readonly state: PolicyGroupState }) {
  if (block.unavailableReason !== undefined) {
    return (
      <Alert severity="info" data-testid={`admin-agent-policy-unavailable-${block.section.id}`}>
        {block.unavailableReason}
      </Alert>
    );
  }
  if (block.error !== undefined) {
    return (
      <Alert severity="warning" data-testid={`admin-agent-policy-error-${block.section.id}`}>
        {block.error === 'load' ? t('pages.admin.configuration.error.load', 'Failed to load this section.') : block.error}
      </Alert>
    );
  }
  if (block.isLoading) {
    return (
      <Typography variant="bodyMedium" sx={{ color: 'role.textMuted' }}>
        {t('pages.admin.configuration.loading', 'Loading configuration…')}
      </Typography>
    );
  }
  return (
    <ConfigurationSectionPanel
      section={block.section}
      values={block.values}
      status={block.status}
      disabled={block.readOnly || state.isSaving}
      sectionReadOnly={block.sectionReadOnly}
      onChange={(key, next) => state.onFieldChange(block.section.id, key, next)}
    />
  );
}

function GroupActions({ state, save }: { readonly state: PolicyGroupState; readonly save: () => void }) {
  const idle = !state.canSave || state.isSaving;
  return (
    <Box sx={{ display: 'flex', gap: 1 }}>
      <Button
        size="small"
        variant="secondary"
        disabled={!state.blocks.some((block) => block.isDirty) || state.isSaving}
        onClick={state.onDiscard}
        sx={{ textTransform: 'none' }}
      >
        {t('pages.admin.configuration.discard', 'Discard')}
      </Button>
      <Button
        size="small"
        variant="elitea"
        color="primary"
        disabled={idle}
        onClick={save}
        sx={{ textTransform: 'none' }}
      >
        {state.isSaving ? t('pages.admin.configuration.saving', 'Saving…') : t('pages.admin.configuration.save', 'Save')}
      </Button>
    </Box>
  );
}

export function AgentPolicyGroup({ id, label, sections }: AgentPolicyGroupProps) {
  const state = useAgentPolicyGroup(sections, ADMIN_ITEM.agentPolicies);
  const catalogue = state.blocks.find((block) => block.section.id === CATALOGUE_SECTION_ID);
  // The connector catalogue warns before it switches to approved_only
  // while connectors in use have no approved request (#1501): the group save
  // asks first, exactly as the section's own save did on Configuration.
  const guard = useCatalogueModeGuard(
    catalogue?.section.id,
    catalogue?.values ?? {},
    catalogue?.isDirty === true,
    state.onSave,
  );
  return (
    <Box
      component="section"
      aria-labelledby={`admin-agent-policies-group-${id}`}
      data-testid={`admin-agent-policies-group-${id}`}
      sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}
    >
      <Typography id={`admin-agent-policies-group-${id}`} variant="headingMedium" component="h2">
        {label}
      </Typography>
      {state.saveError === undefined ? null : (
        <Alert severity="error" onClose={state.onDismissError} data-testid={`admin-agent-policies-error-${id}`}>
          {state.saveError}
        </Alert>
      )}
      {state.savedAt === undefined ? null : (
        <Alert severity="success" onClose={state.onDismissSaved} data-testid={`admin-agent-policies-saved-${id}`}>
          {t('pages.admin.agentPolicies.saved', 'Saved.')}
        </Alert>
      )}
      {state.blocks.map((block) => (
        <Box key={block.section.id} id={`admin-agent-policy-${block.section.id}`} data-testid={`admin-agent-policy-${block.section.id}`}>
          <Typography variant="headingSmall" component="h3" sx={{ marginBottom: 1 }}>
            {block.section.title}
          </Typography>
          <BlockBody block={block} state={state} />
        </Box>
      ))}
      {guard.warning}
      <GroupActions state={state} save={guard.onSave} />
      {guard.dialog}
    </Box>
  );
}

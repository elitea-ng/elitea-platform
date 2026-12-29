/**
 * The providers of the project as a list. Each provider is one block with its
 * mark, its name and address, whether it works, where it comes from and how
 * many models hang under it; opening it shows those models. A provider with a
 * broken model opens by itself, so the thing to fix is never behind a click.
 */
import { useState, type ReactNode } from 'react';

import type { Theme } from '@mui/material/styles';

import AddIcon from '@mui/icons-material/Add';
import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import RefreshIcon from '@mui/icons-material/Refresh';
import Box from '@mui/material/Box';
import ButtonBase from '@mui/material/ButtonBase';
import Collapse from '@mui/material/Collapse';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { GradientIconWrapper } from '@/shared/ui/GradientIconWrapper';
import { RowActions, type RowAction } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import type { ProviderGroup } from '../../lib/ai-configuration/providerModel';

import { ModelsTable } from './ModelsTable';
import type { PageActions } from './providerActions';
import { ProviderIcon } from './ProviderIcon';
import { ModelStatus, OriginTag, originHint } from './ProviderStatus';
import { cardRadiusSx } from './providerStyles';

function groupTitle(group: ProviderGroup): string {
  if (group.provider !== undefined) return group.provider.name;
  if (group.key === '') return t('ai-providers.provider.unlinked', 'Not linked to a provider');
  return t('ai-providers.provider.unknown', 'Provider not visible here: {{title}}', { title: group.key.replace(/^ref:/, '') });
}

function groupHint(group: ProviderGroup): string | undefined {
  if (group.provider !== undefined) {
    return [group.provider.typeLabel, group.provider.endpoint].filter((part) => part !== undefined && part !== '').join(' · ');
  }
  return group.key === ''
    ? t('ai-providers.provider.unlinkedHint', 'These models name no provider. Open a model and choose one.')
    : t('ai-providers.provider.unknownHint', 'The provider belongs to another project, or it was removed.');
}

function headerActions(group: ProviderGroup, actions: PageActions): RowAction[] {
  const { provider } = group;
  if (provider === undefined) return [];
  if (!provider.editable) {
    // Without the right nothing is offered; a provider of another project says why it stays as it is.
    return provider.readOnlyReason === 'origin'
      ? [{ kind: 'edit', onClick: () => undefined, disabled: true, disabledReason: originHint(provider.origin), 'data-testid': `provider-edit-${provider.id}` }]
      : [];
  }
  return [
    { kind: 'edit', onClick: () => actions.editProvider(provider), 'data-testid': `provider-edit-${provider.id}` },
    {
      kind: 'custom',
      label: t('ai-providers.action.check', 'Check connection'),
      icon: <RefreshIcon fontSize="small" />,
      onClick: () => actions.check(provider.id),
      'data-testid': `configuration-revalidate-${provider.id}`,
    },
    {
      kind: 'custom',
      label: t('ai-providers.action.addModel', 'Add a model'),
      icon: <AddIcon fontSize="small" />,
      onClick: () => actions.openAdd('model'),
      'data-testid': `provider-add-model-${provider.id}`,
    },
    { kind: 'delete', onClick: () => actions.removeProvider(group), 'data-testid': `provider-remove-${provider.id}` },
  ];
}

const isBroken = (group: ProviderGroup): boolean => group.provider?.status === 'failed' || group.provider?.status === 'unusable';

function Summary({ group }: { readonly group: ProviderGroup }): ReactNode {
  return (
    <Box sx={{ display: 'flex', alignItems: 'center', gap: 1.5, flexWrap: 'wrap' }}>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t('ai-providers.provider.models', 'Models: {{count}}', { count: group.models.length })}
      </Typography>
      {group.needAttention > 0 && !isBroken(group) ? (
        <StatusChip variant="text" tone="danger" label={t('ai-providers.provider.attention', 'Needs attention: {{count}}', { count: group.needAttention })} />
      ) : null}
      {group.provider === undefined ? null : <OriginTag origin={group.provider.origin} />}
    </Box>
  );
}

/** Below this width of the provider block (not of the window: the two menus take 468 px) the header stacks. */
const STACK = '@container provider (max-width: 720px)';

function ProviderBlock({ group, open, onToggle, actions, children }: {
  readonly group: ProviderGroup;
  readonly open: boolean;
  readonly onToggle: () => void;
  readonly actions: PageActions;
  readonly children: ReactNode;
}): ReactNode {
  const panelId = `provider-panel-${group.key === '' ? 'none' : group.key}`;
  const hint = groupHint(group);
  return (
    <Box
      sx={[{ border: 1, borderColor: 'role.border', backgroundColor: 'role.bg', overflow: 'hidden', containerType: 'inline-size', containerName: 'provider' }, cardRadiusSx]}
      data-testid={`provider-${group.key === '' ? 'none' : group.key}`}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 1, paddingRight: 2, [STACK]: { paddingRight: 0 } }}>
        <ButtonBase
          onClick={onToggle}
          aria-expanded={open}
          aria-controls={panelId}
          sx={{
            display: 'flex',
            flex: '1 1 20rem',
            minWidth: 0,
            justifyContent: 'flex-start',
            alignItems: 'center',
            gap: 2,
            padding: 2,
            textAlign: 'start',
            fontFamily: 'inherit',
            [STACK]: { flexWrap: 'wrap', rowGap: 1 },
          }}
        >
          <GradientIconWrapper size="2.5rem">
            <ProviderIcon iconType={group.provider?.iconKey ?? 'DEFAULT'} />
          </GradientIconWrapper>
          <Box sx={{ flex: '1 1 0', minWidth: 0, overflowWrap: 'anywhere', [STACK]: { order: 1 } }}>
            <Typography variant="headingSmall" component="h3" sx={{ color: 'role.text' }}>
              {groupTitle(group)}
            </Typography>
            {hint === undefined || hint === '' ? null : (
              <Typography variant="bodySmall" sx={{ color: 'role.textMuted', display: 'block' }}>
                {hint}
              </Typography>
            )}
            <Summary group={group} />
          </Box>
          {group.provider === undefined ? null : (
            <Box sx={{ minWidth: 0, flex: '0 1 22rem', overflowWrap: 'anywhere', [STACK]: { order: 3, flexBasis: '100%', paddingInlineStart: (theme: Theme) => `calc(2.5rem + ${theme.spacing(2)})` } }}>
              <ModelStatus row={group.provider} />
            </Box>
          )}
          <ExpandMoreIcon sx={{ flexShrink: 0, color: 'role.textMuted', transform: open ? 'rotate(180deg)' : 'none', transition: 'transform 0.2s', [STACK]: { order: 2 } }} />
        </ButtonBase>
        {group.provider === undefined ? null : (
          <Box sx={{ flexShrink: 0, [STACK]: { flexBasis: '100%', display: 'flex', justifyContent: 'flex-end', paddingInline: 2, paddingBottom: 1 } }}>
            <RowActions rowName={group.provider.name} actions={headerActions(group, actions)} data-testid={`provider-actions-${group.provider.id}`} />
          </Box>
        )}
      </Box>
      <Collapse in={open} unmountOnExit>
        <Box id={panelId} sx={{ borderTop: 1, borderColor: 'role.border' }}>
          {children}
        </Box>
      </Collapse>
    </Box>
  );
}

export interface ProviderListProps {
  readonly groups: readonly ProviderGroup[];
  readonly actions: PageActions;
  readonly canSetDefault: boolean;
  readonly checkingId: string | undefined;
  /** The configuration that was just saved: the provider that holds it opens. */
  readonly revealId: string | undefined;
  /** A search or a filter is active: every provider that matches opens. */
  readonly filtered: boolean;
}

function opensByItself(group: ProviderGroup, groups: readonly ProviderGroup[], props: Pick<ProviderListProps, 'revealId' | 'filtered'>): boolean {
  return (
    props.filtered ||
    group.needAttention > 0 ||
    group.provider?.status === 'failed' ||
    groups.length <= 2 ||
    (props.revealId !== undefined && (group.provider?.id === props.revealId || group.models.some((model) => model.id === props.revealId)))
  );
}

export function ProviderList(props: ProviderListProps): ReactNode {
  const { groups, actions, canSetDefault, checkingId } = props;
  const [toggled, setToggled] = useState<Readonly<Record<string, boolean>>>({});
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="provider-list">
      {groups.map((group) => {
        const open = toggled[group.key] ?? opensByItself(group, groups, props);
        return (
          <ProviderBlock key={group.key} group={group} open={open} actions={actions} onToggle={() => setToggled((previous) => ({ ...previous, [group.key]: !open }))}>
            {group.models.length === 0 ? (
              <Typography variant="bodySmall" sx={{ color: 'role.textMuted', padding: 2, display: 'block' }}>
                {t('ai-providers.provider.noModels', 'No models yet. Add one to use this provider.')}
              </Typography>
            ) : (
              <ModelsTable
                providerKey={group.key === '' ? 'none' : group.key}
                providerName={groupTitle(group)}
                rows={group.models}
                actions={actions}
                canSetDefault={canSetDefault}
                checkingId={checkingId}
                quiet={isBroken(group)}
              />
            )}
          </ProviderBlock>
        );
      })}
    </Box>
  );
}

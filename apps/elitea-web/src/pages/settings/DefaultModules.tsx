/**
 * Settings › General › Default Modules (#3716): one row per module with a
 * Chats and an Agents switch, as v1's `DefaultModulesSettings.jsx` draws it.
 * A new chat starts with the modules switched on for Chats (#3717,
 * `widgets/chat-box`' `useChatBoxInternalTools`); a new agent with the ones
 * switched on for Agents (`features/agents`' `useAgentEditorCreate`).
 * Existing chats and agents keep their own modules.
 *
 * The switches write the caller's OWN profile (`shared/api/defaultModules.ts`
 * says where and why the whole blob is sent), so the gate is the one v1 used,
 * `projectContext.edit`, not the project admin's.
 *
 * Rows are the modules this deployment offers (`useAvailableInternalTools`):
 * Agent & Pipeline Builder only when MCP is visible. A module the deployment
 * cannot run shows its switches off and disabled with the reason, as the
 * chat's Modules menu does; a default for it would never run.
 */
import { memo, useCallback, useMemo, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { useQueryClient } from '@tanstack/react-query';

import { agentEditorHooks } from '@/features/agents';
import {
  buildDefaultModuleUpdate,
  DEFAULT_MODULE_ORDER,
  defaultModuleKey,
  type DefaultModuleSurface,
  isDefaultModuleOn,
  useAuthorPersonalization,
} from '@/shared/api/defaultModules';
import { getGetCurrentAuthorQueryKey, updateCurrentAuthor } from '@/shared/api/generated/social/social';
import { t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';
import { TextWithLink } from '@/shared/ui/TextWithLink';

type Tool = ReturnType<typeof agentEditorHooks.useAvailableInternalTools>[number];

export interface DefaultModulesProps {
  /** `PERMISSIONS.projectContext.edit`. */
  readonly canEdit: boolean;
  /** The project whose Settings these are: the modules offered are the ones it can run, its own image model included. */
  readonly projectId?: string | undefined;
}

export const DefaultModules = memo(function DefaultModules({ canEdit, projectId }: DefaultModulesProps) {
  const queryClient = useQueryClient();
  const author = useAuthorPersonalization();
  const [isSaving, setIsSaving] = useState(false);
  const [saveFailed, setSaveFailed] = useState(false);
  const offered = agentEditorHooks.useAvailableInternalTools({ includeAgentOnly: false, projectId });
  const rows = useMemo(
    () => DEFAULT_MODULE_ORDER.flatMap((name) => offered.filter((tool) => tool.name === name)),
    [offered],
  );

  const handleToggle = useCallback(
    (toolName: string, surface: DefaultModuleSurface, checked: boolean) => {
      // A switch is disabled until the profile is read: a write built without it would erase the rest of the profile.
      if (!canEdit || isSaving || author === undefined) return;
      const write = async () => {
        setIsSaving(true);
        setSaveFailed(false);
        try {
          await updateCurrentAuthor(buildDefaultModuleUpdate(author, defaultModuleKey(toolName, surface), checked));
          await queryClient.invalidateQueries({ queryKey: getGetCurrentAuthorQueryKey() });
        } catch {
          // The switch reads the stored profile, so it is back where it was; say the change was not saved.
          setSaveFailed(true);
        } finally {
          setIsSaving(false);
        }
      };
      void write();
    },
    [author, canEdit, isSaving, queryClient],
  );

  const locked = !canEdit || isSaving || author === undefined;
  return (
    <Box sx={bodySx} data-testid="default-modules-table">
      {saveFailed ? (
        <Alert severity="error" data-testid="default-modules-save-error">
          {t('settings.projectGeneral.defaultModules.saveFailed', 'The default was not saved. Try again.')}
        </Alert>
      ) : null}
      <Typography variant="bodySmall" color="role.text" sx={noteSx}>
        {t('settings.projectGeneral.defaultModules.orchestratorNote', 'The Orchestrator always has Ask User and Python sandbox. In chats, their switches count only when the model answers without the Orchestrator.')}
      </Typography>
      <Box sx={headerRowSx}>
        <Typography variant="bodySmall" sx={headerLeftSx}>{t('settings.projectGeneral.defaultModules.module', 'Module')}</Typography>
        <Typography variant="bodySmall" sx={headerCellSx}>{t('settings.projectGeneral.defaultModules.chats', 'Chats')}</Typography>
        <Typography variant="bodySmall" sx={headerCellSx}>{t('settings.projectGeneral.defaultModules.agents', 'Agents')}</Typography>
      </Box>
      {rows.map((tool) => (
        <ModuleRow key={tool.name} tool={tool} author={author} locked={locked} onToggle={handleToggle} />
      ))}
    </Box>
  );
});

interface ModuleRowProps {
  readonly tool: Tool;
  readonly author: ReturnType<typeof useAuthorPersonalization>;
  readonly locked: boolean;
  readonly onToggle: (toolName: string, surface: DefaultModuleSurface, checked: boolean) => void;
}

function ModuleRow({ tool, author, locked, onToggle }: ModuleRowProps) {
  const { infoTooltip } = tool;
  return (
    <Box sx={dataRowSx} data-testid={`default-module-${tool.name}`}>
      <Box sx={moduleCellSx}>
        <Typography variant="headingSmall" color="role.text">{tool.title}</Typography>
        <Typography variant="bodySmall" component="div">
          {infoTooltip.linkUrl !== undefined && infoTooltip.linkText !== undefined ? (
            <TextWithLink text={infoTooltip.text} linkUrl={infoTooltip.linkUrl} linkText={infoTooltip.linkText} suffix={infoTooltip.suffix} />
          ) : (
            infoTooltip.text
          )}
        </Typography>
        {tool.unavailableReason === undefined ? null : (
          <Typography variant="bodySmall" color="role.text">{tool.unavailableReason}</Typography>
        )}
      </Box>
      {SURFACES.map((surface) => (
        <Box key={surface} sx={toggleCellSx}>
          <BaseSwitch
            checked={tool.available && isDefaultModuleOn(author, tool.name, surface)}
            onChange={(_event, checked) => onToggle(tool.name, surface, checked)}
            color="primary"
            disabled={locked || !tool.available}
            slotProps={{ input: { 'aria-label': switchLabel(tool.title, surface) } }}
            data-testid={`default-module-${tool.name}-${surface}`}
          />
        </Box>
      ))}
    </Box>
  );
}

function switchLabel(title: string, surface: DefaultModuleSurface): string {
  return surface === 'chat'
    ? t('settings.projectGeneral.defaultModules.chatSwitch', '{{module}} on by default for new chats', { module: title })
    : t('settings.projectGeneral.defaultModules.agentSwitch', '{{module}} on by default for new agents', { module: title });
}

const SURFACES: readonly DefaultModuleSurface[] = ['chat', 'agent'];

const COLUMNS = 'minmax(0, 1fr) 7.5rem 7.5rem';

const bodySx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2, width: '100%' };

const noteSx: SxProps<Theme> = { px: 3 };

const headerRowSx: SxProps<Theme> = (theme) => ({
  display: 'grid',
  gridTemplateColumns: COLUMNS,
  alignItems: 'center',
  gap: 2,
  px: 3,
  color: theme.vars.palette.role.text,
});

const headerLeftSx: SxProps<Theme> = { fontWeight: 500 };

const headerCellSx: SxProps<Theme> = { textAlign: 'center', fontWeight: 500 };

const dataRowSx: SxProps<Theme> = (theme) => ({
  display: 'grid',
  gridTemplateColumns: COLUMNS,
  alignItems: 'center',
  gap: 2,
  py: 2,
  px: 3,
  borderRadius: 'var(--el-shape-radiusMd, 8px)',
  backgroundColor: theme.vars.palette.background.userInputBackground,
});

const moduleCellSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 0.5, minWidth: 0 };

const toggleCellSx: SxProps<Theme> = { display: 'flex', justifyContent: 'center' };

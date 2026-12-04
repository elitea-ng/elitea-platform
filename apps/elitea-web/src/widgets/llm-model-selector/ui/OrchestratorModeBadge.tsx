/**
 * Option A Orchestrator indicator & toggle placed beside the composer's model
 * selector when no agent/pipeline is pinned. Uses ADR-0062 `role.*` semantic
 * tokens and numeric MUI spacing.
 */
import AutoAwesomeOutlinedIcon from '@mui/icons-material/AutoAwesomeOutlined';
import { Box, ButtonBase, Tooltip, Typography } from '@mui/material';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

export interface OrchestratorModeBadgeProps {
  readonly enabled: boolean;
  readonly onToggle: () => void;
  readonly disabled?: boolean | undefined;
}

export function OrchestratorModeBadge({
  enabled,
  onToggle,
  disabled = false,
}: OrchestratorModeBadgeProps): React.JSX.Element {
  const label = enabled
    ? t('widgets.llmModelSelector.orchestrator.active', 'Orchestrator')
    : t('widgets.llmModelSelector.orchestrator.raw', 'Direct LLM');

  const tooltip = enabled
    ? t(
        'widgets.llmModelSelector.orchestrator.activeTooltip',
        'Orchestrator mode is active: routes tasks across project agents, pipelines, skills, and toolkits. Click to switch to raw LLM chat.',
      )
    : t(
        'widgets.llmModelSelector.orchestrator.rawTooltip',
        'Orchestrator mode is off (raw plain-LLM chat). Click to enable Orchestrator mode.',
      );

  return (
    <Tooltip title={tooltip} arrow placement="top">
      <Box component="span" sx={wrapperSx}>
        <ButtonBase
          type="button"
          data-testid="chat-orchestrator-toggle"
          aria-pressed={enabled}
          aria-label={tooltip}
          disabled={disabled}
          onClick={onToggle}
          sx={(theme) => badgeSx(theme, enabled)}
        >
          <AutoAwesomeOutlinedIcon fontSize="small" sx={iconSx} />
          <Typography component="span" variant="labelSmall" sx={(theme) => labelSx(theme, enabled)}>
            {label}
          </Typography>
        </ButtonBase>
      </Box>
    </Tooltip>
  );
}

const wrapperSx = {
  display: 'inline-flex',
  alignItems: 'center',
  flexShrink: 0,
};

const iconSx = {
  flexShrink: 0,
};

function badgeSx(theme: Theme, enabled: boolean) {
  return {
    display: 'inline-flex',
    alignItems: 'center',
    gap: 0.5,
    px: { xs: 0.75, xl: 1 },
    py: 0.25,
    borderRadius: theme.vars.shape.radiusSm,
    border: 1,
    borderColor: enabled ? theme.vars.palette.role.ai : theme.vars.palette.role.border,
    backgroundColor: enabled ? theme.vars.palette.role.selected : theme.vars.palette.role.surface,
    color: enabled ? theme.vars.palette.role.ai : theme.vars.palette.role.textMuted,
    transition: theme.transitions.create(['background-color', 'border-color', 'color'], {
      duration: theme.transitions.duration.shortest,
    }),
    '&:hover': {
      backgroundColor: enabled ? theme.vars.palette.role.selected : theme.vars.palette.role.elevated,
    },
    '&.Mui-disabled': {
      opacity: 0.5,
    },
  };
}

function labelSx(theme: Theme, enabled: boolean) {
  return {
    display: { xs: 'none', xl: 'inline' },
    fontWeight: enabled ? 600 : 500,
    lineHeight: 1.2,
    whiteSpace: 'nowrap',
    color: enabled ? theme.vars.palette.role.ai : theme.vars.palette.role.textMuted,
  };
}

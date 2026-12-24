import type { MouseEvent, ReactNode } from 'react';

import PushPinIcon from '@mui/icons-material/PushPin';
import PushPinOutlinedIcon from '@mui/icons-material/PushPinOutlined';
import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';

import { isSetDefaultDisabled } from '@/entities/version';
import { t } from '@/shared/i18n';

import type { AgentPipelineVersionOption } from '../lib/types';

import { defaultPinSx, rowPinSx } from './AgentPipelineVersionSelector.styles';
import type { VersionId } from '@elitea/client-core/ids';

/**
 * The pin on a version row (#3894, as v1 has it): a filled pin marks the
 * default version, and every other version that may be pinned has a pin that
 * sets it as the default.
 *
 * The row-level pin is a pointer shortcut. It is `aria-hidden` and not
 * focusable on purpose: the row is a `role="menuitem"`, and a button inside
 * it would be axe's `nested-interactive`. Keyboard and screen-reader users
 * reach the same command through the "Set as default" item at the foot of the
 * menu (`AgentVersionMenuCommands`), which acts on the selected version.
 */
export function DefaultVersionPin(): ReactNode {
  return (
    <Tooltip title={t('agents.versionSelector.defaultVersionTooltip', 'Default version')} placement="top">
      <PushPinIcon
        data-testid="agent-version-default-marker"
        titleAccess={t('agents.versionSelector.defaultMarker', 'Default')}
        sx={defaultPinSx}
      />
    </Tooltip>
  );
}

export interface SetDefaultRowPinProps {
  readonly version: AgentPipelineVersionOption;
  readonly defaultVersionId: VersionId | undefined;
  readonly onSetDefaultVersion: (version: AgentPipelineVersionOption) => void;
}

/** The per-row "Set as default" pin; nothing when this version may not be pinned (it is the default, `base` with no default recorded, or published). */
export function SetDefaultRowPin({ version, defaultVersionId, onSetDefaultVersion }: SetDefaultRowPinProps): ReactNode {
  const disabled = isSetDefaultDisabled(
    {
      id: String(version.id),
      name: version.name,
      status: version.status ?? '',
      agentType: '',
      createdAt: version.created_at ?? '',
    },
    defaultVersionId === undefined ? undefined : String(defaultVersionId),
  );
  if (disabled) return null;
  // The row's ripple starts on mouse down.
  const stopRipple = (event: MouseEvent): void => event.stopPropagation();
  const handleClick = (event: MouseEvent): void => {
    // The row's own click would switch to this version.
    event.stopPropagation();
    onSetDefaultVersion(version);
  };
  return (
    <Tooltip title={t('agents.versionSelector.setDefault', 'Set as default')} placement="top">
      <Box component="span" aria-hidden data-testid="agent-version-row-set-default" onClick={handleClick} onMouseDown={stopRipple} sx={rowPinSx}>
        <PushPinOutlinedIcon />
      </Box>
    </Tooltip>
  );
}

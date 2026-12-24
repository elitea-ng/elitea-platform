import { memo, useCallback, type ReactNode, type SyntheticEvent } from 'react';

import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';
import type { SxProps, Theme } from '@mui/material/styles';

import { McpConnection } from '@/entities/mcp';
import { t } from '@/shared/i18n';
import { BaseBtn, BUTTON_VARIANTS } from '@/shared/ui/BaseBtn';
import { OfflineIcon } from '@/shared/ui/icons/offline-icon';

import type { PickerToolEntry, ToolkitListRow } from '../../lib/tool-picker/toolPicker.types';
import type { ProjectId } from '@elitea/client-core/ids';

export interface PickerMcpStatusProps {
  readonly mcp?: PickerToolEntry | ToolkitListRow | null | undefined;
  /** Override for client-side MCP token login state when known by the host. */
  readonly isLoggedIn?: boolean | undefined;
  /** Optional click handler for inline "Log in" (e.g. opening the host MCP auth modal). */
  readonly onLoginClick?: ((mcp: PickerToolEntry | ToolkitListRow) => void) | undefined;
  /** Optional custom login action slot (e.g. `McpLogInButton` injected from a higher layer). */
  readonly renderLoginAction?: ((mcp: PickerToolEntry | ToolkitListRow) => ReactNode) | undefined;
  /** The project the "Log in" of the connection slot loads the MCP's tools in. */
  readonly projectId?: ProjectId | undefined;
  readonly 'data-testid'?: string | undefined;
}

const rootSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing(0.5),
  flexShrink: 0,
});

const offlineSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  color: theme.vars.palette.icon.fill.attention,
  '& svg': { width: '1rem', height: '1rem' },
});

const loginBtnSx: SxProps<Theme> = (theme: Theme) => ({
  minWidth: 0,
  paddingBlock: 0,
  paddingInline: theme.spacing(0.5),
});

type PickerMcp = PickerToolEntry | ToolkitListRow;

interface OfflineMcpStatusProps {
  readonly mcp: PickerMcp;
  readonly onLoginClick?: PickerMcpStatusProps['onLoginClick'];
  readonly renderLoginAction?: PickerMcpStatusProps['renderLoginAction'];
  /** The connection slot's own Log in, used when the host passes neither of the two above. */
  readonly slotLoginAction?: ReactNode;
  readonly 'data-testid'?: string | undefined;
}

/** The offline icon of a disconnected MCP, with its inline "Log in". */
export function OfflineMcpStatus({
  mcp,
  onLoginClick,
  renderLoginAction,
  slotLoginAction,
  'data-testid': testId,
}: OfflineMcpStatusProps): ReactNode {
  const stopPropagation = useCallback((event: SyntheticEvent) => {
    event.stopPropagation();
  }, []);

  const handleLogin = useCallback(() => {
    onLoginClick?.(mcp);
  }, [mcp, onLoginClick]);

  const mcpName = mcp.name || 'MCP';
  const disconnectedTitle = t(
    'pipelines.toolPicker.mcpDisconnected',
    'The {{name}} server is disconnected. Log in to use it.',
    { name: mcpName },
  );

  let loginAction: ReactNode = slotLoginAction;
  if (renderLoginAction) {
    loginAction = renderLoginAction(mcp);
  } else if (onLoginClick) {
    loginAction = (
      <BaseBtn
        variant={BUTTON_VARIANTS.tertiary}
        onClick={handleLogin}
        sx={loginBtnSx}
        data-testid={testId ? `${testId}-login` : undefined}
      >
        {t('pipelines.toolPicker.mcpLogin', 'Log in')}
      </BaseBtn>
    );
  }

  return (
    <Box
      sx={rootSx}
      onClick={stopPropagation}
      onMouseDown={stopPropagation}
      onKeyDown={stopPropagation}
      data-testid={testId}
    >
      <Tooltip title={disconnectedTitle} placement="top">
        <Box sx={offlineSx}>
          <OfflineIcon />
        </Box>
      </Tooltip>
      {loginAction}
    </Box>
  );
}

/**
 * Connection state of an MCP with an inline "Log in", matching the tool card.
 *
 * Issue 3961: the server reports no connection state (`online` is null for
 * every MCP), so `online !== true` used to mark every MCP disconnected, a
 * connected one and one that needs no login included. The state now comes
 * from `entities/mcp`'s `McpConnection` slot (this browser's grant or
 * verified connection, as the MCP page shows it). Only an explicit
 * `online: false` still reads as disconnected without asking the slot.
 */
export const PickerMcpStatus = memo(function PickerMcpStatus({
  mcp,
  isLoggedIn = false,
  projectId,
  ...rest
}: PickerMcpStatusProps): ReactNode {
  if (!mcp || mcp.online === true || isLoggedIn) return null;
  if (mcp.online === false) return <OfflineMcpStatus mcp={mcp} {...rest} />;
  return (
    <McpConnection
      mcp={mcp}
      projectId={projectId}
    >
      {(state) => (state.isConnected === false ? <OfflineMcpStatus mcp={mcp} {...rest} slotLoginAction={state.loginAction} /> : null)}
    </McpConnection>
  );
});

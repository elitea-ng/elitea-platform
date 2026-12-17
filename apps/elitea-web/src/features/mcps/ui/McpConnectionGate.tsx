/**
 * Fills `entities/mcp`'s `McpConnectionContext` (issues 3959 and 3961): an
 * MCP's connection state in this browser, and its Log in and Log out actions,
 * for the screens that use an MCP (the agent Tools card, the chat participants
 * panel, the pipeline MCP node and pickers). `app/App.tsx` provides it.
 *
 * "Connected" is what the MCP page shows as "Connected!": a stored OAuth grant,
 * or the mark a successful tools load leaves for a server that needs no login
 * (`setConnectionVerified`). The server sends no connection state.
 *
 * Log in runs the same tools load the MCP page's Login runs
 * (`useGetRemoteMcpTools`): a server that needs OAuth answers with an
 * authorization challenge and the consent dialog opens; one that needs no
 * login answers with its tools and is marked connected. The socket connection
 * check `useMcpLogin` falls back to is not answered by this platform.
 */
import { useCallback, useMemo, useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Portal from '@mui/material/Portal';
import Snackbar from '@mui/material/Snackbar';

import type { McpConnectionProps, McpConnectionTarget } from '@/entities/mcp';
import { t } from '@/shared/i18n';

import { isPrebuildMcpType } from '../lib/storage';
import { useGetRemoteMcpTools, type UseGetRemoteMcpToolsOptions } from '../model/useGetRemoteMcpTools';
import type { McpLoginAuthConfig } from '../model/useMcpLogin';
import { useMcpTokenChange, type McpTokenChangeOptions } from '../model/useMcpTokenChange';

import { McpAuthModal } from './McpAuthModal';
import { McpLogInButton } from './McpLogInButton';
import { McpLogInLink } from './McpLogInLink';
import { McpLogoutButton } from './McpLogoutButton';

type LoginValues = NonNullable<UseGetRemoteMcpToolsOptions['values']>;

/**
 * The row as the login hooks read it. The rows the screens hold carry the
 * MCP's full stored settings (headers, client id, timeout); the slot's type
 * names only the URL, and the rest is passed through as it is.
 */
function toLoginValues(mcp: McpConnectionTarget): LoginValues {
  return {
    id: mcp.id === undefined ? undefined : String(mcp.id),
    type: mcp.type,
    name: mcp.name,
    ...(mcp.settings === undefined ? {} : { settings: mcp.settings }),
  };
}

interface McpConnectionLoginProps {
  readonly values: LoginValues;
  readonly projectId: string | number | undefined;
  readonly variant: 'button' | 'link';
  readonly tokenOptions: McpTokenChangeOptions;
}

const snackbarAnchor = { vertical: 'bottom', horizontal: 'center' } as const;

/** Mounted only while not connected: the tools load and its consent dialog are not set up for a connected MCP. */
function McpConnectionLogin({ values, projectId, variant, tokenOptions }: McpConnectionLoginProps): ReactNode {
  const [error, setError] = useState<string | undefined>(undefined);
  const clearError = useCallback(() => setError(undefined), []);
  const { fetchTools, isLoading, getModalProps } = useGetRemoteMcpTools({ values, projectId, onError: setError, onSuccess: clearError });
  const authConfig = useMemo<McpLoginAuthConfig>(
    () => ({
      onLogin: () => {
        setError(undefined);
        fetchTools();
      },
      isRunning: isLoading,
      tokenOptions,
    }),
    [fetchTools, isLoading, tokenOptions],
  );
  const modalProps = getModalProps();

  return (
    <>
      {variant === 'link' ? (
        <McpLogInLink values={values} projectId={projectId} authConfig={authConfig} />
      ) : (
        <McpLogInButton values={values} projectId={projectId} authConfig={authConfig} />
      )}
      {modalProps.open && <McpAuthModal {...modalProps} />}
      {/* Portalled: the link variant sits inside a sentence (a <p>). */}
      <Portal>
        <Snackbar open={error !== undefined} autoHideDuration={6000} onClose={clearError} anchorOrigin={snackbarAnchor}>
          <Alert onClose={clearError} severity="error" variant="filled">
            {t('mcps.connection.loginFailed', 'Could not connect to the MCP server: {{message}}', { message: error ?? '' })}
          </Alert>
        </Snackbar>
      </Portal>
    </>
  );
}

export function McpConnectionGate({ mcp, projectId, variant = 'button', children }: McpConnectionProps): ReactNode {
  const isPrebuild = isPrebuildMcpType(mcp.type);
  const url = mcp.settings?.url;
  const tokenOptions = useMemo<McpTokenChangeOptions>(() => (isPrebuild ? { toolkitType: mcp.type } : { serverUrl: url }), [isPrebuild, mcp.type, url]);
  const values = useMemo(() => toLoginValues(mcp), [mcp]);
  const { isLoggedIn } = useMcpTokenChange(tokenOptions);

  const loginAction = isLoggedIn ? null : <McpConnectionLogin values={values} projectId={projectId} variant={variant} tokenOptions={tokenOptions} />;
  const logoutAction = isLoggedIn ? <McpLogoutButton serverUrl={isPrebuild ? undefined : url} toolkitType={isPrebuild ? mcp.type : undefined} /> : null;

  return children({ isConnected: isLoggedIn, loginAction, logoutAction });
}

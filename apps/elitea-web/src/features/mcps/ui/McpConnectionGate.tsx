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
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';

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
import type { ProjectId } from '@elitea/client-core/ids';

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
  readonly projectId: ProjectId | undefined;
  readonly variant: 'button' | 'link';
  readonly tokenOptions: McpTokenChangeOptions;
}

interface McpConnectionLoginRunProps {
  /** Bumped on every click of Log in: each bump starts one tools load. */
  readonly attempt: number;
  readonly values: LoginValues;
  readonly projectId: ProjectId | undefined;
  readonly onRunningChange: (running: boolean) => void;
}

const snackbarAnchor = { vertical: 'bottom', horizontal: 'center' } as const;

/**
 * The tools load behind Log in, its consent dialog and its failure toast.
 * Mounted on the first click only, so a list of not-connected MCPs (the
 * pipeline pickers) sets up none of it per row. It stays mounted after that:
 * the load retries itself once the consent dialog succeeds.
 */
function McpConnectionLoginRun({ attempt, values, projectId, onRunningChange }: McpConnectionLoginRunProps): ReactNode {
  const [error, setError] = useState<string | undefined>(undefined);
  const clearError = useCallback(() => setError(undefined), []);
  const { fetchTools, isLoading, getModalProps } = useGetRemoteMcpTools({ values, projectId, onError: setError, onSuccess: clearError });
  const fetchToolsRef = useRef(fetchTools);
  fetchToolsRef.current = fetchTools;

  useEffect(() => {
    setError(undefined);
    fetchToolsRef.current();
  }, [attempt]);

  useEffect(() => {
    onRunningChange(isLoading);
  }, [isLoading, onRunningChange]);

  const modalProps = getModalProps();
  return (
    <>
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

/** Mounted only while not connected. */
function McpConnectionLogin({ values, projectId, variant, tokenOptions }: McpConnectionLoginProps): ReactNode {
  const [attempt, setAttempt] = useState(0);
  const [isRunning, setIsRunning] = useState(false);
  const authConfig = useMemo<McpLoginAuthConfig>(
    () => ({ onLogin: () => setAttempt((count) => count + 1), isRunning, tokenOptions }),
    [isRunning, tokenOptions],
  );

  return (
    <>
      {variant === 'link' ? (
        <McpLogInLink values={values} projectId={projectId} authConfig={authConfig} />
      ) : (
        <McpLogInButton values={values} projectId={projectId} authConfig={authConfig} />
      )}
      {attempt > 0 && <McpConnectionLoginRun attempt={attempt} values={values} projectId={projectId} onRunningChange={setIsRunning} />}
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

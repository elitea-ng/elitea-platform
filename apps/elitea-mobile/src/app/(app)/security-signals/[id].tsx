import { Stack, useLocalSearchParams } from 'expo-router';

import { speaksContract } from '@/api/discovery';
import { SECURITY_SIGNAL_CONTRACT, SECURITY_SIGNAL_COPY as COPY, SecuritySignalError, useSecuritySignal } from '@/api/queries/securitySignal';
import { SecuritySignalView, type SecuritySignalStatus } from '@/features/security/SecuritySignalView';
import { SIGNAL_ID, scopeOf, type SignalLink } from '@/linking/securitySignalLink';
import { useWorkspaceInfo } from '@/state/workspaceInfo';

const first = (value: string | string[] | undefined): string | undefined => (Array.isArray(value) ? value[0] : value);

/** The link the route was opened with, or null when it names no signal and scope the app reads. */
function linkOf(params: Record<string, string | string[] | undefined>): SignalLink | null {
  const id = first(params.id);
  const scope = scopeOf(first(params.scope), first(params.project));
  return typeof id === 'string' && SIGNAL_ID.test(id) && scope !== null ? { signalId: id.toLowerCase(), scope } : null;
}

/**
 * A security signal, read-only (ADR-0058 E5.16), opened from a `security_signal` notification
 * or its `elitea://security/signals/<id>?scope=…` link. It reads the central route for
 * `scope=central` and the project route for `scope=project&project=<id>`, never another one.
 * A viewer without the permission, or a signal that is gone, sees one "not available" state.
 */
export default function SecuritySignalScreen() {
  const params = useLocalSearchParams<{ id: string; scope?: string; project?: string }>();
  const link = linkOf(params);
  const workspace = useWorkspaceInfo();
  const supported = speaksContract(workspace?.discovery, SECURITY_SIGNAL_CONTRACT.major, SECURITY_SIGNAL_CONTRACT.minor);
  const query = useSecuritySignal(link, supported);

  let status: SecuritySignalStatus;
  if (link === null) status = { kind: 'unavailable', title: COPY.notAvailableTitle, message: COPY.notAvailable };
  else if (!supported) status = { kind: 'unavailable', title: COPY.notAvailableTitle, message: workspace === null ? COPY.offline : COPY.unsupported };
  else if (query.data) status = { kind: 'ready', signal: query.data };
  else if (query.error) {
    const message = query.error instanceof SecuritySignalError ? query.error.message : COPY.failed;
    status = { kind: 'unavailable', title: COPY.notAvailableTitle, message };
  } else status = { kind: 'loading' };

  return (
    <>
      <Stack.Screen options={{ title: COPY.title }} />
      <SecuritySignalView status={status} />
    </>
  );
}

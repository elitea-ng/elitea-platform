import { resolveTelemetryLevel } from '@elitea/client-core/telemetry';

import { displayHost } from '@/features/connect/connectFlow';
import { useManagedConfig } from '@/security/managedConfig';
import { usePolicy } from '@/security/policy';
import { useSession } from '@/state/session';
import { useLocalReport } from '@/telemetry/useLocalReport';

/** What the "Send report" control shows: nothing, a reason it is unavailable, or the report to preview. */
export type SendReportState =
  | { kind: 'none' }
  | { kind: 'forbidden' }
  | { kind: 'ready'; text: string; host: string | null };

/**
 * The state of "Send report" (ADR-0058 E9.14). Nothing without a kept report, without a workspace
 * signed in natively (the route refuses anything else) or before its policy is known (the error
 * screen can show before the workspace is selected). Under the workspace's `forbidden` policy the
 * report cannot be sent: the control says why instead of offering the button. At every other
 * policy, and at level `off`, the person may send: it is an explicit act.
 */
export function useSendReport(): SendReportState {
  const text = useLocalReport();
  const origin = useSession((s) => s.serverOrigin);
  const native = useSession((s) => s.credential?.kind === 'oauth' && !s.ending);
  const { policy, source } = usePolicy();
  const managed = useManagedConfig();
  if (text === null || origin === null || !native || source !== 'server') return { kind: 'none' };
  const resolved = resolveTelemetryLevel({ policy: policy.client_telemetry, userChoice: null, managedLevel: managed.telemetryLevel });
  if (resolved.control === 'hidden' && resolved.reason === 'forbidden') return { kind: 'forbidden' };
  return { kind: 'ready', text, host: displayHost(origin) };
}

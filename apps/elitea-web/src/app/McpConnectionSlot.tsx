/**
 * The app's `McpConnectionContext` value (issues 3959 and 3961): see
 * `entities/mcp`'s `mcpConnectionSlot.ts`. The gate and the MCP login code it
 * pulls in are kept out of the app's first paint, but their chunk is requested
 * as soon as the app loads (this module is imported by `App`), so a screen
 * rarely renders before it arrives. Until then a screen renders with an
 * unknown state (no status claim, no actions).
 *
 * The status is an optional affordance: if the chunk cannot load (a network
 * error, or a stale chunk after a deploy), every screen keeps the unknown
 * state rather than throwing to its error boundary.
 */
import { lazy, Suspense, type ReactNode } from 'react';

import { MCP_CONNECTION_UNKNOWN, type McpConnectionProps } from '@/entities/mcp';

function UnknownMcpConnection({ children }: McpConnectionProps): ReactNode {
  return children(MCP_CONNECTION_UNKNOWN);
}

type GateComponent = (props: McpConnectionProps) => ReactNode;

/** The slot over a loader of the gate; the load starts now, and a failed load yields the unknown state. */
export function createMcpConnectionSlot(load: () => Promise<{ readonly McpConnectionGate: GateComponent }>): GateComponent {
  const gateModule = load().then(
    (module) => ({ default: module.McpConnectionGate }),
    () => ({ default: UnknownMcpConnection }),
  );
  const McpConnectionGate = lazy(() => gateModule);
  return function McpConnectionSlot(props: McpConnectionProps): ReactNode {
    return (
      <Suspense fallback={props.children(MCP_CONNECTION_UNKNOWN)}>
        <McpConnectionGate {...props} />
      </Suspense>
    );
  };
}

export const McpConnectionSlot = createMcpConnectionSlot(() => import('@/features/mcps'));

/**
 * The app's `McpConnectionContext` value (issues 3959 and 3961): see
 * `entities/mcp`'s `mcpConnectionSlot.ts`. The gate and the MCP login code it
 * pulls in load on first use, not with the app's first paint; until then a
 * screen renders as with an unknown state (no status claim, no actions).
 */
import { lazy, Suspense, type ReactNode } from 'react';

import { MCP_CONNECTION_UNKNOWN, type McpConnectionProps } from '@/entities/mcp';

const McpConnectionGate = lazy(() => import('@/features/mcps').then((module) => ({ default: module.McpConnectionGate })));

export function McpConnectionSlot(props: McpConnectionProps): ReactNode {
  return (
    <Suspense fallback={props.children(MCP_CONNECTION_UNKNOWN)}>
      <McpConnectionGate {...props} />
    </Suspense>
  );
}

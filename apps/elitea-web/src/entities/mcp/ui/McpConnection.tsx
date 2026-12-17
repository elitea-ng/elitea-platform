import { useContext, type ReactNode } from 'react';

import { MCP_CONNECTION_UNKNOWN, McpConnectionContext, type McpConnectionProps } from './mcpConnectionSlot';

/** The slot, where the app filled it; else the unknown state (see `mcpConnectionSlot.ts`). */
export function McpConnection(props: McpConnectionProps): ReactNode {
  const Gate = useContext(McpConnectionContext);
  return Gate ? <Gate {...props} /> : props.children(MCP_CONNECTION_UNKNOWN);
}

/**
 * Public API — spec §3.3: named exports only, curated (§3.5 budget: ≤20).
 */
export type { McpServer, McpTokenInfo } from './model/types';
export { isMcpConnected, isMcpTokenExpired, needsProactiveRefresh } from './model/selectors';
export { MCP_CONNECTION_UNKNOWN, McpConnectionContext, type McpConnectionProps, type McpConnectionState, type McpConnectionTarget } from './ui/mcpConnectionSlot';
export { McpConnection } from './ui/McpConnection';

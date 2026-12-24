/**
 * An MCP's connection state in this browser, with its Log in and Log out
 * actions, as a slot (issues 3959 and 3961).
 *
 * The state and the actions live in `features/mcps` (the stored OAuth grant,
 * or the "connection verified" mark a successful tools load leaves for a
 * server that needs no login). The screens that show an MCP where it is used
 * are other features: the agent Tools card (`features/agents`), the chat
 * participants panel (`features/chat-participants`) and the pipeline MCP node
 * and pickers (`features/pipelines`). A feature cannot import another feature
 * (R-L1), so this entity names the contract and the app fills it once, in
 * `app/App.tsx` (the `ThreadGrantFieldContext` precedent).
 *
 * Where nothing fills it (a unit test of one of those screens), the state is
 * unknown: the screens show neither a status claim nor a Log in action. The
 * server reports no connection state for an MCP (`online` is always null), so
 * "not filled" must not read as "disconnected".
 */
import { createContext, type ComponentType, type ReactNode } from 'react';
import type { ProjectId } from '@elitea/client-core/ids';

/** The MCP toolkit row, as every screen that uses one already holds it. */
export interface McpConnectionTarget {
  readonly id?: string | number | undefined;
  readonly type?: string | undefined;
  readonly name?: string | undefined;
  readonly settings?: { readonly url?: string | undefined } | undefined;
}

export interface McpConnectionState {
  /**
   * An OAuth grant or a verified connection for this server is stored in this
   * browser. `undefined` while it is not known yet (the slot's code is still
   * loading): show no status claim then.
   */
  readonly isConnected: boolean | undefined;
  /** The "Log in" action; null while connected. */
  readonly loginAction: ReactNode;
  /** The "Log out" action; null while not connected. */
  readonly logoutAction: ReactNode;
}

export interface McpConnectionProps {
  readonly mcp: McpConnectionTarget;
  readonly projectId?: ProjectId | undefined;
  /** `link`: inline text, for a sentence ("… Reconnect it to use. Log in."). Default: a button. */
  readonly variant?: 'button' | 'link' | undefined;
  readonly children: (state: McpConnectionState) => ReactNode;
}

/** The state before the slot can tell: nothing known, no actions. */
export const MCP_CONNECTION_UNKNOWN: McpConnectionState = { isConnected: undefined, loginAction: null, logoutAction: null };

export const McpConnectionContext = createContext<ComponentType<McpConnectionProps> | null>(null);

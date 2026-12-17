/**
 * The MCP status, Log in and Log out of a chat participant row (issue 3959).
 *
 * An MCP toolkit row reads its connection state from `entities/mcp`'s
 * `McpConnection` slot, which the app fills from `features/mcps` (this feature
 * cannot import that one, R-L1). Not connected: the row's warning reads "The
 * <name> mcp server is disconnected. Reconnect it to use." with a Log in link.
 * Connected: a Log out action on hover. Any other row, and an MCP row whose
 * state is not known yet, renders as before.
 */
import type { ReactNode } from 'react';

import { McpConnection, type McpConnectionState, type McpConnectionTarget } from '@/entities/mcp';

import { ChatParticipantType } from '../../model/constants';

/** The `ParticipantItem` props the connection state sets. */
export interface ParticipantMcpRowProps {
  readonly remoteMcpLoggedOut?: boolean;
  readonly hasRemoteMcpLoggedIn?: boolean;
  readonly mcpLoginSlot?: ReactNode;
  readonly mcpLogoutSlot?: ReactNode;
}

type Row = Readonly<Record<string, unknown>>;

function asRow(value: unknown): Row | undefined {
  return typeof value === 'object' && value !== null ? (value as Row) : undefined;
}

function isMcpType(type: unknown): boolean {
  return typeof type === 'string' && (type === 'mcp' || type.startsWith('mcp_'));
}

function isMcpRow(participant: Row, details: Row | undefined, type: unknown): boolean {
  return asRow(participant.meta)?.mcp === true || asRow(details?.meta)?.mcp === true || isMcpType(type);
}

function optionalString(value: unknown): string | undefined {
  return typeof value === 'string' ? value : undefined;
}

/**
 * The MCP this toolkit row names, or undefined for any other row. The fetched
 * toolkit details carry the stored settings (URL, headers, client id); the
 * participant itself carries only the type and the server URL.
 */
export function participantMcpTarget(participant: Row, details: Row | undefined): McpConnectionTarget | undefined {
  if (participant.entity_name !== ChatParticipantType.Toolkits) return undefined;
  const entitySettings = asRow(participant.entity_settings);
  const type = details?.type ?? entitySettings?.toolkit_type;
  if (!isMcpRow(participant, details, type)) return undefined;
  const entityMeta = asRow(participant.entity_meta);
  const id = entityMeta?.id;
  return {
    id: typeof id === 'number' ? id : optionalString(id),
    type: optionalString(type),
    name: optionalString(entityMeta?.name),
    settings: asRow(details?.settings) ?? { url: optionalString(entitySettings?.mcp_server_url) },
  };
}

/** The row props for a known state; nothing while it is unknown. */
export function participantMcpRowProps(state: McpConnectionState): ParticipantMcpRowProps {
  if (state.isConnected === undefined) return {};
  if (state.isConnected) return { remoteMcpLoggedOut: false, hasRemoteMcpLoggedIn: true, mcpLogoutSlot: state.logoutAction };
  return { remoteMcpLoggedOut: true, hasRemoteMcpLoggedIn: false, mcpLoginSlot: state.loginAction };
}

export interface ParticipantMcpConnectionProps {
  readonly participant: Row;
  readonly details: Row | undefined;
  readonly children: (rowProps: ParticipantMcpRowProps) => ReactNode;
}

/** A remote MCP is keyed by its URL: without one (details not fetched yet, or failed), its state cannot be known. */
function canTell(mcp: McpConnectionTarget): boolean {
  return mcp.type !== 'mcp' || Boolean(mcp.settings?.url);
}

export function ParticipantMcpConnection({ participant, details, children }: ParticipantMcpConnectionProps): ReactNode {
  const mcp = participantMcpTarget(participant, details);
  if (mcp === undefined || !canTell(mcp)) return children({});
  const projectId = asRow(participant.entity_meta)?.project_id as string | number | undefined;
  return (
    <McpConnection
      mcp={mcp}
      projectId={projectId}
      variant="link"
    >
      {(state) => children(participantMcpRowProps(state))}
    </McpConnection>
  );
}

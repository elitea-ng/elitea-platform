import { render, screen } from '@testing-library/react';
import type { ComponentType } from 'react';
import { describe, expect, it, vi } from 'vitest';

import { MCP_CONNECTION_UNKNOWN, McpConnectionContext, type McpConnectionProps } from '@/entities/mcp';

import ParticipantActions from '../ParticipantActions/ParticipantActions';

import { ParticipantMcpConnection, participantMcpRowProps, participantMcpTarget } from './ParticipantMcpConnection';

const logout = <button type="button">Log out</button>;
const login = <button type="button">Log in.</button>;

describe('ParticipantMcpConnection (issue 3959)', () => {
  it('names the MCP from the fetched details, else from the participant', () => {
    const participant = {
      entity_name: 'toolkit',
      entity_meta: { id: '00000007-0000-4000-8001-000000000000', project_id: '00000005-0000-4000-8001-000000000000', name: 'Context7' },
      entity_settings: { toolkit_type: 'mcp', mcp_server_url: 'https://from-participant.example.com' },
    };
    expect(participantMcpTarget(participant, undefined)).toEqual({
      id: '00000007-0000-4000-8001-000000000000', type: 'mcp', name: 'Context7', settings: { url: 'https://from-participant.example.com' },
    });
    expect(participantMcpTarget(participant, { type: 'mcp', settings: { url: 'https://from-details.example.com', headers: {} } })?.settings).toEqual({
      url: 'https://from-details.example.com', headers: {},
    });
  });

  it('leaves alone a toolkit that is not an MCP, and any other row', () => {
    expect(participantMcpTarget({ entity_name: 'toolkit', entity_meta: { id: '00000001-0000-4000-8001-000000000000' }, entity_settings: { toolkit_type: 'github' } }, undefined)).toBeUndefined();
    expect(participantMcpTarget({ entity_name: 'application', entity_meta: { id: '00000001-0000-4000-8001-000000000000' }, entity_settings: { toolkit_type: 'mcp' } }, undefined)).toBeUndefined();
  });

  it('recognises a pre-built MCP and one its meta marks', () => {
    expect(participantMcpTarget({ entity_name: 'toolkit', entity_meta: { id: 'a' }, entity_settings: { toolkit_type: 'mcp_github' } }, undefined)?.type).toBe('mcp_github');
    expect(participantMcpTarget({ entity_name: 'toolkit', entity_meta: { id: '00000002-0000-4000-8001-000000000000' }, entity_settings: {}, meta: { mcp: true } }, undefined)).toBeDefined();
  });

  it('maps the connection state onto the row', () => {
    expect(participantMcpRowProps(MCP_CONNECTION_UNKNOWN)).toEqual({});
    expect(participantMcpRowProps({ isConnected: false, loginAction: login, logoutAction: null })).toEqual({ remoteMcpLoggedOut: true, hasRemoteMcpLoggedIn: false, mcpLoginSlot: login });
    expect(participantMcpRowProps({ isConnected: true, loginAction: null, logoutAction: logout })).toEqual({ remoteMcpLoggedOut: false, hasRemoteMcpLoggedIn: true, mcpLogoutSlot: logout });
  });

  it('a connected row offers Log out among its hover actions', () => {
    render(
      <ParticipantActions
        showButtons
        showEditButton={false}
        participant={{ entity_name: 'toolkit', entity_meta: { id: '00000007-0000-4000-8001-000000000000' } }}
        onDelete={vi.fn()}
        {...participantMcpRowProps({ isConnected: true, loginAction: null, logoutAction: logout })}
      />,
    );
    expect(screen.getByRole('button', { name: 'Log out' })).toBeInTheDocument();
  });

  it('claims nothing for a remote MCP whose URL is not known yet', () => {
    const asked = vi.fn();
    const Gate: ComponentType<McpConnectionProps> = ({ children }) => {
      asked();
      return children({ isConnected: false, loginAction: login, logoutAction: null });
    };
    const seen = vi.fn();
    render(
      <McpConnectionContext.Provider value={Gate}>
        <ParticipantMcpConnection participant={{ entity_name: 'toolkit', entity_meta: { id: '00000007-0000-4000-8001-000000000000' }, entity_settings: { toolkit_type: 'mcp' } }} details={undefined}>
          {(rowProps) => {
            seen(rowProps);
            return null;
          }}
        </ParticipantMcpConnection>
      </McpConnectionContext.Provider>,
    );
    expect(asked).not.toHaveBeenCalled();
    expect(seen).toHaveBeenCalledWith({});
  });
});

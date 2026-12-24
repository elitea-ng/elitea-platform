import { render, screen } from '@testing-library/react';
import { ThemeProvider } from '@mui/material/styles';
import { describe, expect, it } from 'vitest';

import { McpConnection, McpConnectionContext } from '@/entities/mcp';
import { SocketClientContext } from '@/shared/api/socket/client';
import { createTestSocketClient } from '@/shared/api/socket/testing';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { McpConnectionSlot } from './McpConnectionSlot';

/**
 * Issues 3959 and 3961: the composition root. The agent Tools card, the chat
 * participants panel and the pipeline MCP node read an MCP's connection state
 * through `entities/mcp`'s `McpConnection`; this is what `App` provides there.
 * Before it loads, the state is unknown; then `features/mcps`' gate answers.
 */
describe('McpConnectionSlot', () => {
  it('answers with the real gate once loaded, unknown until then', async () => {
    render(
      <ThemeProvider theme={buildEliteaTheme(DEFAULT_BRAND_PACK)} defaultMode={DEFAULT_COLOR_SCHEME}>
        <SocketClientContext.Provider value={createTestSocketClient()}>
          <McpConnectionContext.Provider value={McpConnectionSlot}>
            <McpConnection mcp={{ id: '00000001-0000-4000-8001-000000000000', type: 'mcp', name: 'Context7', settings: { url: 'https://slot.example.com/mcp' } }} projectId={'00000005-0000-4000-8001-000000000000'}>
              {(state) => (
                <div>
                  <span data-testid="connected">{String(state.isConnected)}</span>
                  {state.loginAction}
                </div>
              )}
            </McpConnection>
          </McpConnectionContext.Provider>
        </SocketClientContext.Provider>
      </ThemeProvider>,
    );

    expect(screen.getByTestId('connected')).toHaveTextContent('undefined');
    expect(await screen.findByRole('button', { name: 'Log in' })).toBeInTheDocument();
    expect(screen.getByTestId('connected')).toHaveTextContent('false');
  });
});

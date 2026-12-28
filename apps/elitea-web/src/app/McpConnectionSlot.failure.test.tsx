import { render, screen, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { McpConnection, McpConnectionContext } from '@/entities/mcp';

import { createMcpConnectionSlot } from './McpConnectionSlot';

/** A chunk that cannot load leaves every screen on the unknown state instead of throwing to its error boundary. */
describe('McpConnectionSlot when the MCP chunk fails to load', () => {
  it('keeps the unknown state and renders the screen', async () => {
    let settled = false;
    const slot = createMcpConnectionSlot(() =>
      Promise.reject(new Error('chunk failed to load')).finally(() => {
        settled = true;
      }),
    );
    render(
      <McpConnectionContext.Provider value={slot}>
        <McpConnection mcp={{ id: '00000001-0000-4000-8001-000000000000', type: 'mcp', settings: { url: 'https://slot.example.com/mcp' } }}>
          {(state) => <span data-testid="connected">{String(state.isConnected)}</span>}
        </McpConnection>
      </McpConnectionContext.Provider>,
    );

    await waitFor(() => expect(settled).toBe(true));
    await waitFor(() => expect(screen.getByTestId('connected')).toHaveTextContent('undefined'));
  });
});

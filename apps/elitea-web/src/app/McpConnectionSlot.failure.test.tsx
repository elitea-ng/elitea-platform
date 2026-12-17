import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { McpConnection, McpConnectionContext } from '@/entities/mcp';

vi.mock('@/features/mcps', () => {
  throw new Error('chunk failed to load');
});

/** A chunk that cannot load leaves every screen on the unknown state instead of throwing to its error boundary. */
describe('McpConnectionSlot when the MCP chunk fails to load', () => {
  it('keeps the unknown state and renders the screen', async () => {
    const { McpConnectionSlot } = await import('./McpConnectionSlot');
    render(
      <McpConnectionContext.Provider value={McpConnectionSlot}>
        <McpConnection mcp={{ id: 1, type: 'mcp', settings: { url: 'https://slot.example.com/mcp' } }}>
          {(state) => <span data-testid="connected">{String(state.isConnected)}</span>}
        </McpConnection>
      </McpConnectionContext.Provider>,
    );

    expect(screen.getByTestId('connected')).toHaveTextContent('undefined');
    await new Promise((resolve) => {
      setTimeout(resolve, 50);
    });
    expect(screen.getByTestId('connected')).toHaveTextContent('undefined');
  });
});

/**
 * The chat box takes its colours from the theme roles and its spacing from
 * the scale (ADR-0062 stage 4): the greeting of an empty chat, "To: X" above
 * the composer, the steering notice and offer, and the sign-in card of a run.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { SocketClientContext } from '@/shared/api/socket/client';
import { createTestSocketClient } from '@/shared/api/socket/testing';
import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { guid } from '@/test/guid';
import { rulesOf } from '@/test/rulesOf';

import { ChatBoxFloorTarget } from './ChatBoxFloorTarget';
import { ChatBoxSteeringNotice, ChatBoxSteeringOffer } from './ChatBoxQueuedMessages';
import { ChatEmptyGreeting } from './ChatEmptyGreeting';
import { LedgerSignIn } from './LedgerSignIn';

const expectColour = (element: Element, role: string): void => expect(rulesOf(element)).toMatch(new RegExp(`[^-]color: var\\(--el-palette-role-${role}\\)`));

/** The strip above the composer: its padding, the space under it, and the space between its parts. */
function expectStrip(strip: HTMLElement): void {
  const style = getComputedStyle(strip);
  expect([style.paddingTop, style.paddingBottom]).toEqual([spacingStep(1), spacingStep(1)]);
  expect([style.paddingLeft, style.paddingRight]).toEqual([spacingStep(1.5), spacingStep(1.5)]);
  expect(style.marginBottom).toBe(spacingStep(1));
  expect(style.gap).toBe(spacingStep(0.5));
}

describe('the greeting of an empty chat', () => {
  it('has the name in the text role, and the question and the welcome message in the muted one', () => {
    renderWithTheme(<ChatEmptyGreeting userName="Dana Owner" welcomeMessage="I sort invoices." />);
    expectColour(screen.getByText('Hello, Dana!'), 'text');
    expectColour(screen.getByText('What can I do for you today?'), 'textMuted');
    expectColour(screen.getByTestId('chat-agent-welcome-message'), 'textMuted');
  });
});

describe('the button that says who answers', () => {
  it('has the text role, with the border role around it', () => {
    const agents = [{ participantId: guid(1), name: 'Mira' }, { participantId: guid(2), name: 'Scribe' }];
    renderWithTheme(<ChatBoxFloorTarget agents={agents} meta={{}} target={undefined} participants={[]} onSelect={vi.fn()} onAddress={vi.fn()} />);
    const button = screen.getByTestId('chat-floor-target');
    expectColour(button, 'text');
    expect(rulesOf(button)).toContain('border: 0.0625rem solid var(--el-palette-role-border)');
  });
});

describe('the strips above the composer', () => {
  it('has the steering notice on the steps of the scale', () => {
    renderWithTheme(<ChatBoxSteeringNotice notice="The message waits." onDismiss={vi.fn()} />);
    expectStrip(screen.getByTestId('chat-steering-notice'));
    const row = screen.getByRole('button', { name: 'Close' }).parentElement as HTMLElement;
    expect(getComputedStyle(row).gap).toBe(spacingStep(1));
  });

  it('has the steering offer on the steps of the scale', () => {
    renderWithTheme(<ChatBoxSteeringOffer offer={{ responseMessageId: guid(3), text: 'one' }} onSend={vi.fn()} onDismiss={vi.fn()} />);
    expectStrip(screen.getByTestId('chat-steering-offer'));
  });
});

describe('the sign-in card of a run', () => {
  it('has one step between its parts and between its buttons', () => {
    const slot = { toolkitId: guid(41), toolkitType: 'mcp', serverUrl: 'https://mcp.example/mcp', message: 'Sign in to go on.', disabled: false, onAuthorized: vi.fn(), onSkip: vi.fn() };
    renderWithTheme(
      <QueryClientProvider client={new QueryClient()}>
        <SocketClientContext.Provider value={createTestSocketClient()}>
          <LedgerSignIn projectId={guid(2)} slot={slot} />
        </SocketClientContext.Provider>
      </QueryClientProvider>,
    );
    expect(getComputedStyle(screen.getByTestId('toolkit-authorization-panel')).gap).toBe(spacingStep(1));
    const buttons = screen.getByRole('button', { name: 'Skip' }).parentElement as HTMLElement;
    expect(getComputedStyle(buttons).gap).toBe(spacingStep(1));
  });
});

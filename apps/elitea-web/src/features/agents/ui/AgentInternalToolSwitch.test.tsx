import { describe, expect, it, vi } from 'vitest';
import { fireEvent, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithProviders } from '../__tests__/testUtils';

import { AgentInternalToolSwitch } from './AgentInternalToolSwitch';

describe('AgentInternalToolSwitch', () => {
  it('renders the title and the resolved icon', () => {
    renderWithProviders(
      <AgentInternalToolSwitch
        name="planner"
        title="Planner"
        icon="CalendarIcon"
        checked={false}
        onCheckedChange={vi.fn()}
      />,
    );
    expect(screen.getByText('Planner')).toBeInTheDocument();
  });

  it('renders without crashing for an unknown icon key', () => {
    renderWithProviders(
      <AgentInternalToolSwitch
        name="mystery_tool"
        title="Mystery tool"
        icon="NotARealIcon"
        checked={false}
        onCheckedChange={vi.fn()}
      />,
    );
    expect(screen.getByText('Mystery tool')).toBeInTheDocument();
  });

  it('reflects the checked prop', () => {
    renderWithProviders(
      <AgentInternalToolSwitch
        name="planner"
        title="Planner"
        icon="CalendarIcon"
        checked
        onCheckedChange={vi.fn()}
      />,
    );
    expect(screen.getByRole('switch')).toBeChecked();
  });

  it('calls onCheckedChange with the new value when toggled', () => {
    const onCheckedChange = vi.fn();
    renderWithProviders(
      <AgentInternalToolSwitch
        name="planner"
        title="Planner"
        icon="CalendarIcon"
        checked={false}
        onCheckedChange={onCheckedChange}
      />,
    );
    fireEvent.click(screen.getByRole('switch'));
    expect(onCheckedChange).toHaveBeenCalledWith(true);
  });

  it('disables the switch when disabled is true', () => {
    renderWithProviders(
      <AgentInternalToolSwitch
        name="planner"
        title="Planner"
        icon="CalendarIcon"
        checked={false}
        onCheckedChange={vi.fn()}
        disabled
      />,
    );
    expect(screen.getByRole('switch')).toBeDisabled();
  });

  it('keys the testid off the canonical name, not the display title', () => {
    renderWithProviders(
      <AgentInternalToolSwitch
        name="lazy_tools_mode"
        title="Smart Tools Selection"
        icon="ToolsIcon"
        checked={false}
        onCheckedChange={vi.fn()}
      />,
    );
    // The chat-stream journey picks one switch out of eight by this handle and
    // then asserts the SAME string survives into `meta.internal_tools`. Keyed
    // off the title it would read `internal-tool-smart-tools-selection` and
    // move the moment that copy is reworded or translated — a journey failure
    // about a word rather than about the feature.
    expect(screen.getByTestId('internal-tool-lazy_tools_mode')).toBeInTheDocument();
    expect(screen.queryByTestId('internal-tool-smart-tools-selection')).toBeNull();
  });

  it('renders an info tooltip when infoTooltip.text is supplied', () => {
    renderWithProviders(
      <AgentInternalToolSwitch
        name="planner"
        title="Planner"
        icon="CalendarIcon"
        checked={false}
        onCheckedChange={vi.fn()}
        infoTooltip={{ text: 'Runs code in a sandbox' }}
      />,
    );
    expect(screen.getByRole('button', { name: 'Runs code in a sandbox' })).toBeInTheDocument();
  });

  // Issue 3425: a tool the worker does not run cannot be turned on, but one already on can be
  // turned off, so an agent stored with Swarm Mode on can be fixed.
  it('keeps an unavailable tool off, and lets one already on be turned off', () => {
    const onCheckedChange = vi.fn();
    const { unmount } = renderWithProviders(
      <AgentInternalToolSwitch
        name="swarm"
        title="Swarm Mode"
        icon="SwarmIcon"
        checked={false}
        onCheckedChange={onCheckedChange}
        unavailableReason="Not available on the Rust worker"
      />,
    );
    expect(screen.getByRole('switch')).toBeDisabled();
    unmount();

    renderWithProviders(
      <AgentInternalToolSwitch
        name="swarm"
        title="Swarm Mode"
        icon="SwarmIcon"
        checked
        onCheckedChange={onCheckedChange}
        unavailableReason="Not available on the Rust worker"
      />,
    );
    expect(screen.getByRole('switch')).toBeEnabled();
    fireEvent.click(screen.getByRole('switch'));
    expect(onCheckedChange).toHaveBeenCalledWith(false);
  });

  it('says in the tooltip that an unavailable tool still on can be turned off', async () => {
    renderWithProviders(
      <AgentInternalToolSwitch
        name="swarm"
        title="Swarm Mode"
        icon="SwarmIcon"
        checked
        onCheckedChange={vi.fn()}
        unavailableReason="Not available on the Rust worker"
      />,
    );
    await userEvent.setup().hover(screen.getByRole('switch'));
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'Not available on the Rust worker. It is on for this agent: you can turn it off.',
    );
  });
});

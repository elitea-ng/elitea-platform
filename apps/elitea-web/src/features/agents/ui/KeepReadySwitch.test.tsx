import { describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithProviders } from '../__tests__/testUtils';

import { KeepReadySwitch } from './KeepReadySwitch';
import { ModuleKeepReady } from './ModuleKeepReady';

describe('KeepReadySwitch', () => {
  it('shows what it costs, in plain words, from the number it is given', () => {
    renderWithProviders(
      <KeepReadySwitch
        name="toolkit-x"
        displayName="Jira"
        checked={false}
        onCheckedChange={vi.fn()}
        tokens={1200}
      />,
    );
    expect(screen.getByTestId('keep-ready-toolkit-x-tokens')).toHaveTextContent('Adds about 1,200 tokens to every request.');
  });

  it('shows no cost when the server gave none', () => {
    renderWithProviders(
      <KeepReadySwitch
        name="toolkit-x"
        displayName="Jira"
        checked={false}
        onCheckedChange={vi.fn()}
      />,
    );
    expect(screen.queryByTestId('keep-ready-toolkit-x-tokens')).toBeNull();
  });

  it('reports a change', async () => {
    const onCheckedChange = vi.fn();
    renderWithProviders(
      <KeepReadySwitch
        name="toolkit-x"
        displayName="Jira"
        checked={false}
        onCheckedChange={onCheckedChange}
      />,
    );
    await userEvent.click(screen.getByRole('switch', { name: 'Keep Jira ready' }));
    expect(onCheckedChange).toHaveBeenCalledWith(true);
  });

  it('names the switch after what it keeps ready and ties it to the cost line', () => {
    renderWithProviders(
      <KeepReadySwitch
        name="toolkit-x"
        displayName="Jira"
        checked={false}
        onCheckedChange={vi.fn()}
        tokens={1200}
      />,
    );
    const toggle = screen.getByRole('switch', { name: 'Keep Jira ready' });
    expect(toggle).toHaveAccessibleDescription('Adds about 1,200 tokens to every request.');
  });

  it('says that the size is unknown, and does not claim a fit after an entry of unknown size', () => {
    renderWithProviders(
      <>
        <KeepReadySwitch
          name="remote"
          displayName="Remote"
          checked
          onCheckedChange={vi.fn()}
          sizeUnknown
        />
        <KeepReadySwitch
          name="later"
          displayName="Later"
          checked
          onCheckedChange={vi.fn()}
          tokens={100}
          fitUnknown
        />
      </>,
    );
    expect(screen.getByTestId('keep-ready-remote-size-unknown')).toBeInTheDocument();
    expect(screen.getByRole('switch', { name: 'Keep Remote ready' })).toHaveAccessibleDescription(/Size unknown/);
    expect(screen.getByTestId('keep-ready-later-fit-unknown')).toBeInTheDocument();
  });

  it('warns only when it is on and does not fit the model', () => {
    const { rerender } = renderWithProviders(
      <KeepReadySwitch
        name="toolkit-x"
        displayName="Jira"
        checked
        onCheckedChange={vi.fn()}
        doesNotFit
      />,
    );
    expect(screen.getByTestId('keep-ready-toolkit-x-warning')).toBeInTheDocument();
    rerender(
      <KeepReadySwitch
        name="toolkit-x"
        displayName="Jira"
        checked={false}
        onCheckedChange={vi.fn()}
        doesNotFit
      />,
    );
    expect(screen.queryByTestId('keep-ready-toolkit-x-warning')).toBeNull();
  });
});

describe('ModuleKeepReady', () => {
  const state = { modules: ['planner'], onChange: vi.fn(), tokens: { planner: 400, attachments: 300 }, doNotFit: new Set<string>(), fitUnknown: new Set<string>() };

  it('is offered for a module that is on and has a size, not for one that is off or has none', () => {
    renderWithProviders(
      <>
        <ModuleKeepReady name="planner" title="planner module" state={state} moduleOn />
        <ModuleKeepReady name="attachments" title="attachments module" state={state} moduleOn={false} />
        <ModuleKeepReady name="ask_user" title="ask_user module" state={state} moduleOn />
      </>,
    );
    expect(screen.getByTestId('keep-ready-module-planner')).toBeInTheDocument();
    expect(screen.queryByTestId('keep-ready-module-attachments')).toBeNull();
    expect(screen.queryByTestId('keep-ready-module-ask_user')).toBeNull();
  });

  it('adds and removes the module from the kept list, keeping the order of the others', async () => {
    const onChange = vi.fn();
    renderWithProviders(
      <>
        <ModuleKeepReady name="planner" title="planner module" state={{ ...state, onChange }} moduleOn />
        <ModuleKeepReady name="attachments" title="attachments module" state={{ ...state, onChange }} moduleOn />
      </>,
    );
    await userEvent.click(screen.getByTestId('keep-ready-module-attachments').querySelector('input') as HTMLElement);
    expect(onChange).toHaveBeenLastCalledWith(['planner', 'attachments']);
    await userEvent.click(screen.getByTestId('keep-ready-module-planner').querySelector('input') as HTMLElement);
    expect(onChange).toHaveBeenLastCalledWith([]);
  });

  it('is not offered at all without state', () => {
    renderWithProviders(
      <ModuleKeepReady name="planner" title="planner module" state={undefined} moduleOn />,
    );
    expect(screen.queryByTestId('keep-ready-module-planner')).toBeNull();
  });
});

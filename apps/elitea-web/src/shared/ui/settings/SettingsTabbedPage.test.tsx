import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { SettingsTabbedPage, type SettingsTabDefinition } from './SettingsTabbedPage';

const rendered: string[] = [];

function part(id: 'one' | 'two'): SettingsTabDefinition<'one' | 'two'> {
  return {
    id,
    label: `Part ${id}`,
    render: () => {
      rendered.push(id);
      return <p>{`body of ${id}`}</p>;
    },
  };
}

const TABS = [part('one'), part('two')];

function mount(active: 'one' | 'two', onSelect = vi.fn(), showStrip = true) {
  rendered.length = 0;
  renderWithTheme(
    <SettingsTabbedPage tabs={TABS} active={active} fallback={TABS[0]!} showStrip={showStrip} ariaLabel="Parts" onSelect={onSelect} />,
  );
  return onSelect;
}

describe('SettingsTabbedPage', () => {
  it('is the tab pattern: a named tablist, tabs with aria-selected, and the open one labels its tabpanel', () => {
    mount('two');
    expect(screen.getByRole('tablist', { name: 'Parts' })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Part two' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('tab', { name: 'Part one' })).toHaveAttribute('aria-selected', 'false');
    expect(screen.getByRole('tabpanel', { name: 'Part two' })).toHaveTextContent('body of two');
  });

  it('mounts only the open part, so the other one loads nothing', () => {
    mount('one');
    expect(rendered).toEqual(['one']);
    expect(screen.queryByText('body of two')).not.toBeInTheDocument();
  });

  it('asks to switch on a click and with the arrow keys', async () => {
    const user = userEvent.setup();
    const onSelect = mount('one');
    await user.click(screen.getByRole('tab', { name: 'Part two' }));
    expect(onSelect).toHaveBeenCalledWith('two');
    screen.getByRole('tab', { name: 'Part one' }).focus();
    await user.keyboard('{ArrowRight}');
    expect(onSelect).toHaveBeenLastCalledWith('two');
  });

  it('draws no strip when there is no choice, and the part is not a tabpanel then', () => {
    mount('one', vi.fn(), false);
    expect(screen.queryByRole('tablist')).not.toBeInTheDocument();
    expect(screen.queryByRole('tabpanel')).not.toBeInTheDocument();
    expect(screen.getByText('body of one')).toBeInTheDocument();
  });
});

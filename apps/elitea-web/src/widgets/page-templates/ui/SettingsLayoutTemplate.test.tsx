import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { StoryShell } from '@/test/StoryShell';

import { SettingsLayoutTemplate, type SettingsLayoutTemplateProps } from '..';

const SECTIONS: SettingsLayoutTemplateProps['sections'] = [
  { id: 'project', section: 'Project', tabs: [{ id: 'secrets', label: 'Secrets' }, { id: 'users', label: 'Users' }] },
];

function renderLayout(props: Partial<SettingsLayoutTemplateProps> = {}) {
  return renderWithTheme(
    <StoryShell path="/settings/users">
      <SettingsLayoutTemplate sections={SECTIONS} onItemClick={() => undefined} {...props}>
        <p>Section</p>
      </SettingsLayoutTemplate>
    </StoryShell>,
  );
}

describe('SettingsLayoutTemplate', () => {
  it('marks the row of the address and shows the section beside the menu', async () => {
    renderLayout();
    expect(await screen.findByRole('button', { name: 'Users' })).toHaveAttribute('aria-current', 'page');
    expect(screen.getByRole('button', { name: 'Secrets' })).not.toHaveAttribute('aria-current');
    expect(screen.getByRole('region', { name: 'Settings' })).toHaveTextContent('Section');
  });

  it('reports the row that was clicked', async () => {
    const onItemClick = vi.fn();
    renderLayout({ onItemClick });
    await userEvent.click(await screen.findByRole('button', { name: 'Secrets' }));
    expect(onItemClick).toHaveBeenCalledExactlyOnceWith('secrets');
  });

  it('takes the look of the desktop menu, which names its groups in sentence case', async () => {
    renderLayout({ variant: 'native' });
    expect(await screen.findByText('Project')).toBeInTheDocument();
    expect(screen.queryByText('PROJECT')).toBeNull();
  });
});

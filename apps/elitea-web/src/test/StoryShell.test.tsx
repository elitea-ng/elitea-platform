import { screen } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';

import { createStorage } from '@/shared/lib/storage';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { SidePanelTab } from '@/shared/ui/side-panel';

import { StoryShell } from './StoryShell';

const filters = (
  <SidePanelTab id="filters" title="Filters" subject="Credentials">
    <p>Types</p>
  </SidePanelTab>
);

const panelKeys = (): string[] => createStorage('local').keys().filter((key) => key.startsWith('sidePanel.open'));

describe('StoryShell', () => {
  afterEach(() => localStorage.clear());

  it('names the page from its address and keeps the panel closed', async () => {
    renderWithTheme(<StoryShell path="/credentials/all">{filters}</StoryShell>);
    expect(await screen.findByRole('heading', { level: 1 })).toHaveTextContent('Credentials');
    expect(screen.queryByText('Types')).toBeNull();
  });

  it('follows a changed address', async () => {
    const { rerender } = renderWithTheme(<StoryShell path="/credentials/all">Page</StoryShell>);
    expect(await screen.findByRole('heading', { level: 1, name: 'Credentials' })).toBeInTheDocument();
    rerender(<StoryShell path="/agents/all">Page</StoryShell>);
    expect(await screen.findByRole('heading', { level: 1, name: 'Agents' })).toBeInTheDocument();
  });

  it('opens the panel for a story, and forgets it when the story ends', async () => {
    const { unmount } = renderWithTheme(
      <StoryShell path="/credentials/all" sidePanelOpen>
        {filters}
      </StoryShell>,
    );
    expect(await screen.findByText('Types')).toBeInTheDocument();
    expect(panelKeys()).not.toHaveLength(0);
    unmount();
    expect(panelKeys()).toHaveLength(0);
  });
});

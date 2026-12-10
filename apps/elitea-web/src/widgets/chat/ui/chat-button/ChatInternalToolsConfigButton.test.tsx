import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { ChatInternalToolsConfigButton } from './ChatInternalToolsConfigButton';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

// Issue 3362: the agents-page Modules list had no disabled row, so a tool this deployment cannot run could be
// switched on.
describe('ChatInternalToolsConfigButton with a tool the deployment cannot run (issue 3362)', () => {
  it('shows the tool off and disabled with the reason, and does not switch it on', async () => {
    const onToolChange = vi.fn();
    render(
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <ChatInternalToolsConfigButton
          tools={[
            { key: 'image_generation', label: 'Image creation', enabled: true, available: false, unavailableReason: 'No image model is configured for this deployment' },
            { key: 'planner', label: 'Planner', enabled: false, available: true },
          ]}
          onToolChange={onToolChange}
        />
      </ThemeProvider>,
    );

    await userEvent.click(screen.getByRole('button', { name: 'internal tools config' }));

    const image = screen.getByRole('menuitem', { name: /Image creation/ });
    expect(image).toHaveAttribute('aria-disabled', 'true');
    expect(screen.getByText('No image model is configured for this deployment')).toBeInTheDocument();
    const [imageBox] = screen.getAllByRole('checkbox');
    expect(imageBox).not.toBeChecked();
    expect(imageBox).toBeDisabled();

    await userEvent.click(screen.getByRole('menuitem', { name: /Planner/ }));
    expect(onToolChange).toHaveBeenCalledWith('planner', true);
    expect(onToolChange).not.toHaveBeenCalledWith('image_generation', expect.anything());
  });
});

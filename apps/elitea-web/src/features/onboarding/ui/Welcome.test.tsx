import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';

import Welcome from './Welcome';

describe('Welcome', () => {
  it('paints the title and the message in the text role, on the background role', () => {
    renderWithTheme(<Welcome name="Dana" onShowTour={vi.fn()} />);
    const message = screen.getByText('Hello, Dana!');
    expect(getComputedStyle(screen.getByText(/^Welcome to /)).color).toBe('var(--el-palette-role-text)');
    expect(getComputedStyle(message).color).toBe('var(--el-palette-role-text)');
    const card = message.parentElement?.parentElement as HTMLElement;
    expect(getComputedStyle(card).backgroundColor).toBe('var(--el-palette-role-bg)');
  });

  it('spaces the image, the title and the card on the spacing scale', () => {
    renderWithTheme(<Welcome onShowTour={vi.fn()} />);
    const page = screen.getByText(/^Welcome to /).parentElement as HTMLElement;
    expect(getComputedStyle(page).gap).toBe(spacingStep(3));
  });
});

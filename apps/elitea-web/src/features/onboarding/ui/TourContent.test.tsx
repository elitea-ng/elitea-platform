import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';

import TourContent from './TourContent';

const renderTip = () => renderWithTheme(<TourContent currentStep={2} onNext={vi.fn()} onPrevious={vi.fn()} />);

describe('TourContent', () => {
  it('paints the tip and the arrows in the text role, and the counter in the muted one', () => {
    const { container } = renderTip();
    expect(getComputedStyle(container.querySelector('p') as HTMLElement).color).toBe('var(--el-palette-role-text)');
    expect(getComputedStyle(screen.getByRole('button', { name: 'Next tip' })).color).toBe(
      'var(--el-palette-role-text)',
    );
    expect(getComputedStyle(screen.getByText(/^2 \/ \d+$/)).color).toBe('var(--el-palette-role-textMuted)');
  });

  it('spaces the arrows and the counter on the spacing scale', () => {
    renderTip();
    const footer = screen.getByRole('button', { name: 'Next tip' }).parentElement as HTMLElement;
    expect(getComputedStyle(footer).gap).toBe(spacingStep(2));
  });
});

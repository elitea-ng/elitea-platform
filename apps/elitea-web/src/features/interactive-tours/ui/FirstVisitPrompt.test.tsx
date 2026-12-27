import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';

import FirstVisitPrompt from './FirstVisitPrompt';

describe('FirstVisitPrompt', () => {
  it('spaces the header, the text and the buttons on the spacing scale', () => {
    renderWithTheme(<FirstVisitPrompt />);

    const header = screen.getByText('New here?').parentElement as HTMLElement;
    const body = screen.getByText(/^Take a short interactive tour/).parentElement as HTMLElement;
    const footer = screen.getByRole('button', { name: 'Skip' }).parentElement as HTMLElement;
    expect(getComputedStyle(header).gap).toBe(spacingStep(1.5));
    expect(getComputedStyle(body).paddingTop).toBe(spacingStep(1.5));
    expect(getComputedStyle(footer).paddingTop).toBe(spacingStep(1.5));
    expect(getComputedStyle(footer).gap).toBe(spacingStep(1.5));
  });

  it('starts the tour, and skips it with the button or with Escape', async () => {
    const user = userEvent.setup();
    const onStart = vi.fn();
    const onSkip = vi.fn();
    renderWithTheme(<FirstVisitPrompt onStart={onStart} onSkip={onSkip} />);

    await user.click(screen.getByRole('button', { name: 'Start!' }));
    expect(onStart).toHaveBeenCalledOnce();
    await user.click(screen.getByRole('button', { name: 'Skip' }));
    await user.keyboard('{Escape}');
    expect(onSkip).toHaveBeenCalledTimes(2);
  });
});

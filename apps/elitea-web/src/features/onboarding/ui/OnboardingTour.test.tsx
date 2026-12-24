import { fireEvent, screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import OnboardingTour from './OnboardingTour';

const parentOf = (element: HTMLElement) => element.parentElement as HTMLElement;

function openFullScreen() {
  renderWithTheme(<OnboardingTour />);
  fireEvent.click(screen.getByRole('button', { name: 'View tour in full screen' }));
  return screen.getByRole('dialog');
}

describe('OnboardingTour', () => {
  it('spaces the tip on the page on the spacing scale', () => {
    renderWithTheme(<OnboardingTour />);
    const tip = parentOf(parentOf(screen.getByRole('img')));
    expect(getComputedStyle(tip).gap).toBe(spacingStep(3));
  });

  it('spaces the full-screen tour on the spacing scale', () => {
    const dialog = openFullScreen();
    const header = getComputedStyle(parentOf(within(dialog).getByText('Onboarding tips')));
    expect([header.paddingTop, header.paddingRight, header.paddingBottom, header.paddingLeft]).toEqual([
      spacingStep(3),
      spacingStep(4),
      spacingStep(3),
      spacingStep(4),
    ]);
    const tip = parentOf(parentOf(within(dialog).getByRole('img')));
    expect(getComputedStyle(tip).gap).toBe(spacingStep(4));
    // jsdom does not split a `padding` with a variable into sides: read the emitted rule.
    expect(rulesOf(parentOf(tip))).toContain(`padding: ${spacingStep(6)}`);
  });

  it('paints the full-screen tour in the background role', () => {
    const dialog = openFullScreen();
    const content = parentOf(parentOf(parentOf(within(dialog).getByRole('img'))));
    expect(getComputedStyle(dialog).backgroundColor).toBe('var(--el-palette-role-bg)');
    expect(getComputedStyle(content).backgroundColor).toBe('var(--el-palette-role-bg)');
  });
});

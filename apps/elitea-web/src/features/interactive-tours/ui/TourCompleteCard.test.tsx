import { screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';

import { initialState } from '../lib/helpers';

import TourCompleteCard from './TourCompleteCard';

const idle = { ...initialState };

// The card holds its own controller, so the state it starts from is the only way to the end of a tour.
beforeEach(() => {
  Object.assign(initialState, { phase: 'complete', tourId: 'chat' });
});

afterEach(() => {
  Object.assign(initialState, idle);
});

describe('TourCompleteCard', () => {
  it('spaces the list of other tours and the footer on the spacing scale', () => {
    renderWithTheme(<TourCompleteCard />);

    const section = screen.getByText('Keep exploring:').parentElement as HTMLElement;
    const footer = screen.getByRole('button', { name: 'Done!' }).parentElement as HTMLElement;
    expect(getComputedStyle(section).gap).toBe(spacingStep(1.5));
    expect(getComputedStyle(section).paddingTop).toBe(spacingStep(0.5));
    expect(getComputedStyle(footer).paddingTop).toBe(spacingStep(1.5));
  });

  it('paints the label of the list in the text role', () => {
    renderWithTheme(<TourCompleteCard />);

    expect(getComputedStyle(screen.getByText('Keep exploring:')).color).toBe('var(--el-palette-role-text)');
  });
});

import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';

import { initialState } from '../lib/helpers';

import InteractiveTourCard from './InteractiveTourCard';

const idle = { ...initialState };
const step = (id: string, title: string) => ({ id, target: '', placement: 'center', title, content: `About ${id}.` });

// The card holds its own controller, so the state it starts from is the only way into a running tour.
beforeEach(() => {
  Object.assign(initialState, {
    phase: 'running',
    tourId: 'chat',
    steps: [step('chat', 'What is Chat?'), step('input', 'Message input')],
  });
});

afterEach(() => {
  Object.assign(initialState, idle);
});

describe('InteractiveTourCard', () => {
  it('spaces the step, the footer and its buttons on the spacing scale', () => {
    renderWithTheme(<InteractiveTourCard />);

    const content = screen.getByText('What is Chat?').parentElement as HTMLElement;
    const buttons = screen.getByRole('button', { name: 'Next' }).parentElement as HTMLElement;
    const footer = buttons.parentElement as HTMLElement;
    expect(getComputedStyle(content).gap).toBe(spacingStep(1.5));
    expect(getComputedStyle(footer).paddingTop).toBe(spacingStep(1));
    expect(getComputedStyle(buttons).gap).toBe(spacingStep(1));
  });

  it('goes through the steps by pointer and by arrow keys', async () => {
    const user = userEvent.setup();
    renderWithTheme(<InteractiveTourCard />);

    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(screen.getByRole('dialog', { name: 'Message input' })).toBeVisible();
    expect(screen.getByText('2 / 2')).toBeVisible();
    await user.keyboard('{ArrowLeft}');
    expect(screen.getByRole('dialog', { name: 'What is Chat?' })).toBeVisible();
    await user.keyboard('{ArrowRight}');
    expect(screen.getByRole('dialog', { name: 'Message input' })).toBeVisible();
  });
});

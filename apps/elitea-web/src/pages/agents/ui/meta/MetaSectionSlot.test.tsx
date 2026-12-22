import { describe, expect, it } from 'vitest';

import { screen } from '@testing-library/react';

import { FormSection } from '@/shared/ui/form-section';
import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';

import { MetaSectionSlot } from './MetaSectionSlot';

describe('MetaSectionSlot', () => {
  it('keeps the 3-step space under a section that sets no margin of its own', () => {
    renderWithTheme(
      <MetaSectionSlot>
        <FormSection
          title="Run caps"
          headingLevel={3}
        >
          <span />
        </FormSection>
      </MetaSectionSlot>,
    );
    const section = screen.getByRole('region', { name: 'Run caps' });
    const slot = section.parentElement as HTMLElement;
    expect(getComputedStyle(slot).marginBottom).toBe(spacingStep(3));
    expect(getComputedStyle(section).marginBottom).toMatch(/^(0|0px)?$/);
  });
});

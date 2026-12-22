import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import ModelCapabilitiesSection from './ModelCapabilitiesSection';

describe('ModelCapabilitiesSection', () => {
  it('paints the chip label in role.onPrimary, because the chip fill is the brand colour', () => {
    renderWithTheme(<ModelCapabilitiesSection capabilities={['vision']} />);

    // The label's parent is the chip, which carries the fill.
    const chip = screen.getByText('vision').parentElement;
    expect(chip).not.toBeNull();
    const css = rulesOf(chip as Element);
    expect(css).toMatch(/background-color:\s*var\(--[\w-]*primary-main/);
    expect(css).toMatch(/[^-]color:\s*var\(--[\w-]*role-onPrimary/);
  });
});

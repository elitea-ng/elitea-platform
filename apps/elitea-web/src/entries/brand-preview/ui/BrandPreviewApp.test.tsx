/**
 * The colours of the previewer page (ADR-0062 stage 4): the page itself reads the roles of the app theme, the two
 * samples read the roles of the pack under preview.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import { DEFAULT_BRAND_PACK } from '@/shared/brand';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import { BrandPreviewApp } from './BrandPreviewApp';

const renderPage = () =>
  renderWithTheme(<BrandPreviewApp bootstrap={{ source: 'default', pack: DEFAULT_BRAND_PACK, issues: [] }} />);

const { light, dark } = DEFAULT_BRAND_PACK.schemes;
/** A colour that the default pack uses neither for a line nor for the ground: the value of its error fill. */
const tuned = light['error.main'] as string;

/** Loads a pack that differs from the default one only in these ids of the light scheme. */
async function loadLightScheme(ids: Record<string, string>): Promise<void> {
  const pack = { ...DEFAULT_BRAND_PACK, schemes: { light: { ...light, ...ids }, dark } };
  await userEvent.upload(
    screen.getByTestId('brand-preview-pack-input'),
    new File([JSON.stringify(pack)], 'tenant.json', { type: 'application/json' }),
  );
  expect(await screen.findByText('tenant.json loaded')).toBeInTheDocument();
}

const sampleColour = (scheme: 'light' | 'dark', role: string) =>
  getComputedStyle(screen.getByTestId(`brand-preview-${scheme}`)).getPropertyValue(`--elp-palette-role-${role}`);

describe('BrandPreviewApp', () => {
  it('paints the page in the background role and its text in the muted role', () => {
    renderPage();
    // The emitted rule, not the computed style: jsdom writes the name of a variable in lower case there.
    const page = rulesOf(screen.getByRole('main'));
    expect(page).toContain('background-color: var(--el-palette-role-bg);');
    expect(page).toMatch(/[ {]color: var\(--el-palette-role-textMuted\);/);
  });

  it('draws the drop zone, the hue picker and the swatches with the border role of the app theme', () => {
    renderPage();
    const border = 'var(--el-palette-role-border)';
    expect(rulesOf(screen.getByTestId('brand-preview-dropzone'))).toContain(`border: 0.0625rem dashed ${border}`);
    expect(rulesOf(screen.getByTestId('brand-preview-hue-picker'))).toContain(`border: 0.0625rem solid ${border}`);
    for (const scheme of ['light', 'dark']) {
      const swatch = screen.getByTestId(`brand-preview-swatches-${scheme}`).querySelector('li > div');
      expect(rulesOf(swatch as Element)).toContain(`border: 0.0625rem solid ${border}`);
    }
  });

  it('shows in the sample a colour that the loaded pack states only under the previous id', async () => {
    renderPage();
    expect(sampleColour('light', 'border')).toBe(light['role.border']);

    await loadLightScheme({ 'border.lines': tuned });
    expect(sampleColour('light', 'border')).toBe(tuned);
    expect(sampleColour('dark', 'border')).toBe(dark['role.border']);
  });

  it('shows the role in the sample and the previous id in the swatch when a pack states them apart', async () => {
    renderPage();
    await loadLightScheme({ 'role.bg': tuned });
    expect(sampleColour('light', 'bg')).toBe(tuned);
    const swatches = within(screen.getByTestId('brand-preview-swatches-light'));
    expect(swatches.getByText('Background').closest('li')).toHaveAttribute('data-value', light['background.default']);
  });
});

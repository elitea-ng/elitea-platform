/**
 * The colours of the sample (ADR-0062 stage 4). They must come from the theme of the pack under preview (`--elp-*`): a
 * read of the app theme (`--el-*`) would show the default colours for every pack.
 */
import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { DEFAULT_BRAND_PACK, PREVIEW_THEME_SCOPE, buildEliteaTheme } from '@/shared/brand';
import { rulesOf } from '@/test/rulesOf';

import { SampleSurface } from './SampleSurface';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK, PREVIEW_THEME_SCOPE);
const line = '0.0625rem solid var(--elp-palette-role-border)';

function renderSample(): HTMLElement {
  render(
    <ThemeProvider theme={theme} colorSchemeNode={null}>
      <div data-testid="sample">
        <SampleSurface pack={DEFAULT_BRAND_PACK} assets={new Map()} />
      </div>
    </ThemeProvider>,
  );
  return screen.getByTestId('sample').firstElementChild as HTMLElement;
}

describe('SampleSurface', () => {
  it('paints the shell in the background, muted text and border roles of the previewed pack', () => {
    // The emitted rule, not the computed style: jsdom writes the name of a variable in lower case there.
    const shell = rulesOf(renderSample());
    expect(shell).toContain('background-color: var(--elp-palette-role-bg);');
    expect(shell).toMatch(/[ {]color: var\(--elp-palette-role-textMuted\);/);
    expect(shell).toContain(`border: ${line}`);
  });

  it('draws the lines of the tab, the sidebar and the answer with the border role', () => {
    renderSample();
    const tab = screen.getByTestId('brand-preview-tab-title').parentElement as HTMLElement;
    expect(rulesOf(tab)).toContain(`border-bottom: ${line}`);
    expect(rulesOf(screen.getByRole('navigation', { name: 'Sample sidebar' }))).toContain(`border-right: ${line}`);
    const answer = screen.getByText(/^Three changes landed/).parentElement as HTMLElement;
    expect(rulesOf(answer)).toContain(`border: ${line}`);
  });

  it('fills the square that stands for a missing favicon with the primary role', () => {
    renderSample();
    const square = screen.getByTestId('brand-preview-tab-title').previousElementSibling as HTMLElement;
    expect(getComputedStyle(square).backgroundColor).toBe('var(--elp-palette-role-primary)');
  });
});

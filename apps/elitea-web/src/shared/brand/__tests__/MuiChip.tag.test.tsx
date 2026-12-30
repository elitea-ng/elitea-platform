import Chip from '@mui/material/Chip';
import type { Theme } from '@mui/material/styles';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

/** The value of a property in the last rule of one of the chip's own classes; `matches()` fails on vendor selectors in jsdom. */
function last(testId: string, property: string): string {
  const own = Array.from(screen.getByTestId(testId).classList, (name) => `.${name}`);
  return (
    Array.from(document.styleSheets)
      .flatMap((sheet) => Array.from(sheet.cssRules))
      .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule && own.includes(rule.selectorText))
      .map((rule) => rule.style.getPropertyValue(property))
      .findLast((value) => value !== '') ?? ''
  );
}

describe('MuiChip as a tag', () => {
  it('is a small plate only when it cannot be pressed or removed', () => {
    renderWithTheme(
      <>
        <Chip data-testid="tag" label="v2" variant="outlined" />
        <Chip data-testid="pressed" label="v2" variant="outlined" onClick={() => {}} />
        <Chip data-testid="removed" label="v2" variant="outlined" onDelete={() => {}} />
        <Chip data-testid="coloured" label="v2" variant="outlined" color="success" />
      </>,
    );
    expect(['tag', 'pressed', 'removed', 'coloured'].map((id) => last(id, 'border-radius'))).toEqual([
      'var(--el-shape-radiusSm)',
      'var(--el-shape-radiusLg)',
      'var(--el-shape-radiusLg)',
      'var(--el-shape-radiusSm)',
    ]);
    expect(last('tag', 'color')).toContain('--el-palette-role-textMuted');
    for (const id of ['pressed', 'removed', 'coloured']) expect(last(id, 'color'), id).not.toContain('role-textMuted');
  });

  it('keeps the radius and the colour that a call site gives in `sx`', () => {
    renderWithTheme(
      <Chip
        data-testid="own"
        label="Restored"
        variant="outlined"
        sx={(theme: Theme) => ({ borderRadius: theme.vars.shape.radiusPill, color: theme.vars.palette.role.text })}
      />,
    );
    expect(last('own', 'border-radius')).toContain('radiusPill');
    expect(last('own', 'color')).toBe('var(--el-palette-role-text)');
  });
});

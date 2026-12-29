import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { buildEliteaTheme } from '../buildTheme';
import { washOver } from '../contrast';
import { WCAG_AA_NORMAL_TEXT, contrastRatio } from '../preview';
import { DEFAULT_BRAND_PACK, ROLE_GROUP } from '../tokens';

const SCHEMES = ['light', 'dark'] as const;

describe('an error text', () => {
  it('is the red of a text, not the red of a fill, also in a link', () => {
    renderWithTheme(
      <>
        <Typography color="error">Not saved</Typography>
        <Link color="error" href="#trace">
          Failed trace
        </Link>
      </>,
    );
    for (const text of ['Not saved', 'Failed trace']) {
      expect(getComputedStyle(screen.getByText(text)).color, text).toBe('var(--el-palette-role-danger)');
    }
    expect(getComputedStyle(screen.getByText('Failed trace')).textDecorationColor).toBe('var(--el-palette-role-danger)');
  });

  it.each(SCHEMES)('reads on the page, a card and a dialog, bare and in a hovered row, in %s', (scheme) => {
    const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
    const palette = theme.colorSchemes[scheme]?.palette as unknown as Record<string, Record<string, string>>;
    const roles = palette[ROLE_GROUP] as Record<string, string>;
    for (const surface of ['bg', 'surface', 'elevated']) {
      const ground = roles[surface] as string;
      for (const behind of [ground, washOver(roles['hover'] as string, ground)]) {
        expect(contrastRatio(roles['danger'] as string, behind), `${scheme} ${surface} ${behind}`).toBeGreaterThanOrEqual(WCAG_AA_NORMAL_TEXT);
      }
    }
  });
});

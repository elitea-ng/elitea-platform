/**
 * The canvas colours, resolved for the element the canvas draws in, and
 * resolved AGAIN when the colour scheme or the theme changes (#3972).
 *
 * Read one frame after the change, not during render: the theme provider
 * writes the scheme attribute in its own effect, which runs after this
 * component's, so a read in the same pass would see the old scheme's values.
 */
import { useEffect, useState } from 'react';

import { useColorScheme, useTheme } from '@mui/material/styles';

import { COLOR_SCHEME_ATTRIBUTE } from '@/shared/brand';

import { activeScheme, readGraphTokens, type GraphTokens } from '../lib/graphStyle';

export function useGraphTokens(element: HTMLElement | null): GraphTokens | null {
  const theme = useTheme();
  const { mode, systemMode } = useColorScheme();
  const [tokens, setTokens] = useState<GraphTokens | null>(null);

  useEffect(() => {
    if (element === null) return undefined;
    const frame = requestAnimationFrame(() => {
      setTokens(readGraphTokens(theme, element, activeScheme(COLOR_SCHEME_ATTRIBUTE)));
    });
    return () => {
      cancelAnimationFrame(frame);
    };
  }, [theme, element, mode, systemMode]);

  return tokens;
}

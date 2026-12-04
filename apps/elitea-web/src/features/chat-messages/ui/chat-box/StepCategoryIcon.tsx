import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';

import type { SemanticStepCategory } from '../../lib/stepCategory';

export interface StepCategoryIconProps {
  readonly category: SemanticStepCategory | 'thought' | 'delegation';
}

function toneColor(theme: Theme, category: StepCategoryIconProps['category']): string {
  switch (category) {
    case 'thought':
    case 'delegation':
      return theme.vars.palette.role.ai;
    case 'context':
    case 'skill':
    case 'mcp':
      return theme.vars.palette.role.signal;
    case 'toolkit':
    default:
      return theme.vars.palette.role.textMuted;
  }
}

/** Compact calm semantic icon for timeline step rows (theme `role.*` tokens only). */
export function StepCategoryIcon({ category }: StepCategoryIconProps): ReactNode {
  return (
    <Box
      component="span"
      aria-hidden="true"
      sx={(theme: Theme) => ({
        display: 'inline-flex',
        alignItems: 'center',
        justifyContent: 'center',
        flexShrink: 0,
        color: toneColor(theme, category),
      })}
    >
      {category === 'context' && (
        <svg width={14} height={14} viewBox="0 0 16 16" fill="none">
          <path d="M3 2.5h7l3 3V13.5H3V2.5Z" stroke="currentColor" strokeWidth="1.3" strokeLinejoin="round" />
          <path d="M10 2.5v3h3" stroke="currentColor" strokeWidth="1.3" strokeLinejoin="round" />
        </svg>
      )}
      {category === 'skill' && (
        <svg width={14} height={14} viewBox="0 0 16 16" fill="none">
          <path d="M8 2L9.6 5.6L13.5 6.1L10.6 8.8L11.4 12.7L8 10.8L4.6 12.7L5.4 8.8L2.5 6.1L6.4 5.6L8 2Z" stroke="currentColor" strokeWidth="1.3" strokeLinejoin="round" />
        </svg>
      )}
      {category === 'mcp' && (
        <svg width={14} height={14} viewBox="0 0 16 16" fill="none">
          <circle cx="5" cy="5" r="2.2" stroke="currentColor" strokeWidth="1.3" />
          <circle cx="11" cy="11" r="2.2" stroke="currentColor" strokeWidth="1.3" />
          <path d="M6.8 6.4L9.2 9.6" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" />
        </svg>
      )}
      {category === 'toolkit' && (
        <svg width={14} height={14} viewBox="0 0 16 16" fill="none">
          <rect x="2.5" y="4.5" width="11" height="8.5" rx="1.5" stroke="currentColor" strokeWidth="1.3" />
          <path d="M5.5 4.5V3.5A1 1 0 0 1 6.5 2.5h3a1 1 0 0 1 1 1v1" stroke="currentColor" strokeWidth="1.3" />
        </svg>
      )}
      {category === 'thought' && (
        <svg width={14} height={14} viewBox="0 0 16 16" fill="none">
          <circle cx="8" cy="8" r="5.2" stroke="currentColor" strokeWidth="1.3" />
          <path d="M8 5v3.2l2 1.2" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" />
        </svg>
      )}
      {category === 'delegation' && (
        <svg width={14} height={14} viewBox="0 0 16 16" fill="none">
          <circle cx="4" cy="4" r="1.8" stroke="currentColor" strokeWidth="1.3" />
          <circle cx="12" cy="12" r="1.8" stroke="currentColor" strokeWidth="1.3" />
          <path d="M5.6 4.8C8.5 5.2 9.5 7 10.6 10.4" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" />
        </svg>
      )}
    </Box>
  );
}

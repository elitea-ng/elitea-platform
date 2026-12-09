import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

export type CardSize = `${number}rem` | '100%';

interface CardBaseProps {
  readonly children: ReactNode;
  readonly component?: 'div' | 'article' | 'section' | 'li' | undefined;
  /** Padding in spacing steps. A child that fills the card can supply its own padding. */
  readonly padding?: 0 | 1.5 | 2 | undefined;
  /** Gap between the children, in spacing steps. */
  readonly gap?: 0 | 0.5 | 1 | 1.5 | 2 | undefined;
  readonly width?: CardSize | undefined;
  readonly maxWidth?: CardSize | undefined;
  readonly height?: CardSize | undefined;
  readonly minHeight?: CardSize | undefined;
  readonly 'data-testid'?: string | undefined;
  readonly 'aria-labelledby'?: string | undefined;
}

interface StaticCardProps extends CardBaseProps {
  readonly interactive?: false | undefined;
  readonly focusTarget?: never;
  readonly selected?: never;
  readonly disabled?: never;
}

interface InteractiveCardProps extends CardBaseProps {
  readonly interactive: true;
  /** Select the card's open control. Its keyboard focus draws one ring on the card. */
  readonly focusTarget?: string | undefined;
  /** The control inside the card supplies the accessible selection state. */
  readonly selected?: boolean | undefined;
  /** The control inside the card must also be disabled. */
  readonly disabled?: boolean | undefined;
}

export type CardProps = StaticCardProps | InteractiveCardProps;

/** A catalogue card surface. Children supply the content and controls. */
export function Card({
  children,
  component = 'div',
  padding = 2,
  gap = 1.5,
  width,
  maxWidth,
  height,
  minHeight,
  interactive = false,
  focusTarget,
  selected,
  disabled,
  'data-testid': testId,
  'aria-labelledby': labelledBy,
}: CardProps) {
  return (
    <Box
      component={component}
      data-testid={testId}
      aria-labelledby={labelledBy}
      sx={(theme) => ({
        position: 'relative',
        boxSizing: 'border-box',
        display: 'flex',
        flexDirection: 'column',
        padding,
        gap,
        width,
        maxWidth,
        height,
        minHeight,
        borderRadius: theme.vars.shape.radiusLg,
        border: `1px solid ${theme.vars.palette.role.border}`,
        background: theme.vars.palette.background.card.default,
        ...(interactive && {
          ...(selected && {
            outline: `0.125rem solid ${theme.vars.palette.role.borderStrong}`,
            outlineOffset: '-0.125rem',
          }),
          ...(disabled
            ? { opacity: 0.5, cursor: 'default' }
            : {
                transition: theme.transitions.create(['border-color', 'box-shadow', 'transform'], {
                  duration: theme.transitions.duration.shorter,
                }),
                '&:hover': {
                  borderColor: theme.vars.palette.role.borderStrong,
                  boxShadow: theme.vars.palette.background.card.hoverShadow,
                  transform: 'translateY(-1px)',
                },
                '@media (prefers-reduced-motion: reduce)': {
                  transition: 'none',
                  '&:hover': { transform: 'none' },
                },
              }),
          ...(focusTarget && {
            [`&:has(${focusTarget}:focus-visible)`]: {
              outline: `0.125rem solid ${theme.vars.palette.focus.ring}`,
              outlineOffset: '0.125rem',
            },
            [`& ${focusTarget}:focus-visible`]: { outline: 'none' },
          }),
        }),
      })}
    >
      {children}
    </Box>
  );
}

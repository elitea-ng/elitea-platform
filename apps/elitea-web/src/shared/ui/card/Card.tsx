import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

export type CardSize = `${number}rem` | '100%';

/** The card's own size; the grid or list around it places it. */
export interface CardSizes {
  readonly width?: CardSize | undefined;
  readonly maxWidth?: CardSize | undefined;
  readonly height?: CardSize | undefined;
  readonly minHeight?: CardSize | undefined;
}

/** A name needs a role: a plain div (role generic) takes none (ARIA 1.2, axe aria-prohibited-attr). */
type CardElementProps =
  | { readonly component?: 'div' | undefined; readonly 'aria-labelledby'?: never }
  | { readonly component: 'article' | 'section' | 'li'; readonly 'aria-labelledby'?: string | undefined };

interface CardBaseProps {
  readonly children: ReactNode;
  /** Padding in spacing steps. A child that fills the card can supply its own padding. */
  readonly padding?: 0 | 1.5 | 2 | undefined;
  /** Gap between the children, in spacing steps. */
  readonly gap?: 0 | 0.5 | 1 | 1.5 | 2 | undefined;
  readonly size?: CardSizes | undefined;
  readonly 'data-testid'?: string | undefined;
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

export type CardProps = CardElementProps & (StaticCardProps | InteractiveCardProps);

/**
 * The open control's selector, trimmed and wrapped in `:is()` so a selector list (`a, button`) stays one
 * condition in `:has()` and keeps `:focus-visible` on every member. Blank → no ring rule.
 */
function targetOf(focusTarget: string | undefined): string | undefined {
  // A selector arrives at run time unchecked (K32): anything but a string means no ring rule.
  const target = typeof focusTarget === 'string' ? focusTarget.trim() : '';
  if (!target) return undefined;
  reportInvalidTarget(target);
  return `:is(${target})`;
}

/** Selectors already checked, so the dev check costs one `querySelector` per distinct selector. */
const checkedTargets = new Set<string>();

/**
 * `:is()` drops an invalid selector without an error, and the focus ring then never draws. Development and
 * tests report it once; a production build removes the branch (`import.meta.env.DEV` is false there).
 */
function reportInvalidTarget(focusTarget: string): void {
  if (!import.meta.env.DEV || checkedTargets.has(focusTarget)) return;
  checkedTargets.add(focusTarget);
  try {
    document.querySelector(focusTarget);
  } catch {
    console.error(`Card: focusTarget "${focusTarget}" is not a valid CSS selector, so the card draws no focus ring.`);
  }
}

/** A catalogue card surface. Children supply the content and controls. */
export function Card({
  children,
  component = 'div',
  padding = 2,
  gap = 1.5,
  size,
  interactive = false,
  focusTarget,
  selected,
  disabled,
  'data-testid': testId,
  'aria-labelledby': labelledBy,
}: CardProps) {
  const target = targetOf(focusTarget);
  return (
    <Box
      component={component}
      data-testid={testId}
      aria-labelledby={component === 'div' ? undefined : labelledBy}
      sx={(theme) => ({
        position: 'relative',
        boxSizing: 'border-box',
        display: 'flex',
        flexDirection: 'column',
        padding,
        gap,
        width: size?.width,
        maxWidth: size?.maxWidth,
        height: size?.height,
        minHeight: size?.minHeight,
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
                // A disabled card has no focusable control, and the control's own outline stays as it is.
                ...(target && {
                  [`&:has(${target}:focus-visible)`]: {
                    outline: `0.125rem solid ${theme.vars.palette.focus.ring}`,
                    outlineOffset: '0.125rem',
                  },
                  [`& ${target}:focus-visible`]: { outline: 'none' },
                }),
              }),
        }),
      })}
    >
      {children}
    </Box>
  );
}

/**
 * The one set of element sizes and border widths (R-T19, ADR-0062 Amendment 7).
 *
 * A constant of the design system, not a brand token: it is the same for each
 * brand pack and in both densities, so it stands beside the pack and not in it.
 * The width of a page comes from its template, and the shell dimensions stay in
 * `shared/lib/layout.ts`.
 *
 * A module of its own, as `typeScale.ts` is: lazy chunks that take a size do
 * not pull the theme builder in.
 */

/**
 * The steps, named by their pixels at the 16px browser default. What each is
 * mostly for, as a guide and not a rule:
 *  - a dot: 8;
 *  - an icon: 12, 14, 16, 20, 24;
 *  - a control, an avatar, a row: 28, 32, 36, 40;
 *  - a bar: 48, 60;
 *  - a field, a menu, a panel: 160, 192, 256, 320, 400, 500.
 */
export const SIZE_STEPS = [8, 12, 14, 16, 20, 24, 28, 32, 36, 40, 48, 60, 160, 192, 256, 320, 400, 500] as const;

type SizeStep = (typeof SIZE_STEPS)[number];

/** A height, a width or a limit of them, in rem: `height: sizeRem(28)` is `1.75rem`. */
export function sizeRem(step: SizeStep): string {
  return `${step / 16}rem`;
}

/** The width of a border: 1px and 2px at the 16px browser default. */
export const BORDER_WIDTH = { thin: '0.0625rem', thick: '0.125rem' } as const;

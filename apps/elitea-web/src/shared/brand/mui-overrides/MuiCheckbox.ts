import { sizeRem } from '../sizes';
import type { EliteaComponents } from '../theme-types';

/**
 * `MuiCheckbox` (R-T12). Ported from
 * `apps/elitea-ui/src/[fsd]/shared/ui/checkbox/BaseCheckbox.jsx`'s
 * `eliteaCheckboxVariants`. The custom checked/empty/indeterminate icons
 * (`shared/ui/BaseCheckbox`) are plain `<path>` outlines, so the checked
 * mark itself is painted via `stroke`, not `fill`.
 *
 * Deviation from the baseline: the baseline gated this on `variant="elitea"`
 * — but `Checkbox` has no typed `variant` prop in MUI 9.2 (`variant` is not
 * one of the ~20 components with a `PropsVariantOverrides` augmentation
 * point; confirmed against the installed `Checkbox.d.ts`), and it was the
 * app's only checkbox skin regardless, so `styleOverrides.root` (applies
 * unconditionally) replaces the variant gate with no behavioural change.
 */
export const MuiCheckbox: EliteaComponents['MuiCheckbox'] = {
  styleOverrides: {
    root: ({ theme }) => {
      const { palette } = theme.vars;
      return {
        // Icon size, not text: `width`/`height` (not `fontSize`, R-T11 —
        // that rule targets text sizing; SvgIcon's font-size-driven `1em`
        // default is overridden the same visual way via explicit box size).
        '& .MuiSvgIcon-root': {
          width: sizeRem(16),
          height: sizeRem(16),
        },
        '&&:not(.Mui-checked):not(.MuiCheckbox-indeterminate) .MuiSvgIcon-root': {
          color: palette.checkbox.default,
          fill: 'none',
        },
        '&&.Mui-checked .MuiSvgIcon-root': {
          color: palette.checkbox.active,
        },
        '&&.Mui-checked .MuiSvgIcon-root path, &&.MuiCheckbox-indeterminate .MuiSvgIcon-root path': {
          fill: 'none',
          stroke: palette.checkbox.mark,
        },
        '&&.MuiCheckbox-indeterminate .MuiSvgIcon-root': {
          color: palette.checkbox.active,
        },
        '&&:hover:not(.Mui-disabled)': {
          backgroundColor: 'transparent',
          '&:not(.Mui-checked):not(.MuiCheckbox-indeterminate) .MuiSvgIcon-root': {
            color: palette.checkbox.hover.off,
            fill: 'none',
          },
          '&.Mui-checked .MuiSvgIcon-root, &.MuiCheckbox-indeterminate .MuiSvgIcon-root': {
            color: palette.checkbox.hover.on,
          },
          '&.Mui-checked .MuiSvgIcon-root path, &.MuiCheckbox-indeterminate .MuiSvgIcon-root path': {
            fill: 'none',
            stroke: palette.checkbox.mark,
          },
        },
        '&&.Mui-focusVisible': {
          backgroundColor: 'transparent',
        },
        '&&.Mui-disabled': {
          '&:not(.Mui-checked):not(.MuiCheckbox-indeterminate) .MuiSvgIcon-root, &.Mui-checked .MuiSvgIcon-root, &.MuiCheckbox-indeterminate .MuiSvgIcon-root':
            {
              color: palette.checkbox.disabled,
              fill: 'none',
            },
          '&.Mui-checked .MuiSvgIcon-root path, &.MuiCheckbox-indeterminate .MuiSvgIcon-root path': {
            fill: 'none',
            stroke: palette.checkbox.mark,
          },
        },
      };
    },
  },
  variants: [
    {
      props: { size: 'xs' },
      style: ({ theme }) => ({ padding: theme.spacing(0.5), '& .MuiSvgIcon-root': { width: sizeRem(12), height: sizeRem(12) } }),
    },
    {
      props: { size: 'small' },
      style: ({ theme }) => ({ padding: theme.spacing(1), '& .MuiSvgIcon-root': { width: sizeRem(14), height: sizeRem(14) } }),
    },
    {
      props: { size: 'medium' },
      style: ({ theme }) => ({ padding: theme.spacing(1), '& .MuiSvgIcon-root': { width: sizeRem(16), height: sizeRem(16) } }),
    },
    {
      props: { size: 'large' },
      style: ({ theme }) => ({ padding: theme.spacing(1), '& .MuiSvgIcon-root': { width: sizeRem(20), height: sizeRem(20) } }),
    },
    {
      props: { size: 'xl' },
      style: ({ theme }) => ({ padding: theme.spacing(1.5), '& .MuiSvgIcon-root': { width: sizeRem(24), height: sizeRem(24) } }),
    },
  ],
};

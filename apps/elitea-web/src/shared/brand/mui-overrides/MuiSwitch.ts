import type { EliteaComponents } from '../theme-types';

/** The track that shows around the knob, on each side. */
const TRACK_EDGE = 2;
/** The track of a switch that is disabled. Its knob keeps its colour, so the two stay apart. */
const DISABLED_TRACK_OPACITY = 0.45;

/**
 * The knob inside the track, for one size of the switch. The outer box has the
 * size of MUI's own, so nothing beside a switch moves. It is written here, as
 * the place of the knob is counted from it. All lengths are in px: the knob,
 * the track and the box keep their proportions when the browser font grows.
 *
 * The box centres the track, and the round hit area (as high as the box)
 * centres the knob. No padding is set: 3px and 5px are not on the scale.
 */
function knobInside(box: { width: number; height: number }, track: { width: number; height: number }) {
  const knob = track.height - 2 * TRACK_EDGE;
  return {
    alignItems: 'center',
    justifyContent: 'center',
    width: box.width,
    height: box.height,
    padding: 0,
    '& .MuiSwitch-track': { flexShrink: 0, width: track.width, height: track.height },
    '& .MuiSwitch-thumb': { width: knob, height: knob },
    '& .MuiSwitch-switchBase': {
      left: (box.width - track.width) / 2 + TRACK_EDGE - (box.height - knob) / 2,
      width: box.height,
      height: box.height,
      padding: 0,
      '&.Mui-checked': { transform: `translateX(${track.width - track.height}px)` },
    },
  };
}

/**
 * `MuiSwitch` (R-T12). Ported from
 * `apps/elitea-ui/src/[fsd]/shared/ui/switch/BaseSwitch.jsx`'s
 * `eliteaSwitchVariants`. `Switch` has no typed `variant` prop in MUI 9.2,
 * and this was the app's only switch skin — `styleOverrides.root` replaces
 * the baseline's `variant="elitea"` gate (same reasoning as `MuiCheckbox`).
 *
 * The form is not the baseline's: MUI draws a knob that is higher than its
 * track, and a white knob is lost on a light page. Here the knob lies on the
 * track, which has 3:1 to the page (`borderStrong`).
 */
export const MuiSwitch: EliteaComponents['MuiSwitch'] = {
  styleOverrides: {
    root: ({ theme }) => {
      const { palette } = theme.vars;
      return {
        '& .MuiSwitch-switchBase': {
          color: palette.background.switch.default.off.thumb,
          '&.Mui-checked': {
            color: palette.background.switch.default.on.thumb,
            '& + .MuiSwitch-track': {
              backgroundColor: palette.background.switch.default.on.track,
              opacity: 1,
            },
          },
        },
        '& .MuiSwitch-track': {
          backgroundColor: palette.background.switch.default.off.track,
          borderRadius: theme.vars.shape.radiusPill,
          opacity: 1,
        },
        '& .MuiSwitch-thumb': {
          boxShadow: 'none',
        },
        '& .MuiSwitch-switchBase.Mui-disabled': {
          color: palette.background.switch.default.off.thumb,
          '&.Mui-checked': {
            color: palette.background.switch.default.on.thumb,
          },
        },
        '& .MuiSwitch-switchBase.Mui-disabled + .MuiSwitch-track': {
          backgroundColor: palette.background.switch.default.off.track,
          opacity: DISABLED_TRACK_OPACITY,
        },
        '& .MuiSwitch-switchBase.Mui-disabled.Mui-checked + .MuiSwitch-track': {
          backgroundColor: palette.background.switch.default.on.track,
          opacity: DISABLED_TRACK_OPACITY,
        },
      };
    },
    sizeSmall: knobInside({ width: 40, height: 24 }, { width: 30, height: 18 }),
    sizeMedium: knobInside({ width: 58, height: 38 }, { width: 38, height: 22 }),
  },
};

/**
 * Icons whose meaning is a direction (back/forward, a disclosure, the next
 * page) point the other way in RTL. MUI names each icon in `data-testid`.
 * Brands, clocks, media controls and text are never mirrored.
 */
const MIRRORED_ICONS = [
  'ChevronRight',
  'ChevronLeft',
  'ArrowBack',
  'ArrowForward',
  'ArrowBackIos',
  'ArrowForwardIos',
  'KeyboardArrowRight',
  'KeyboardArrowLeft',
  'NavigateNext',
  'NavigateBefore',
  'FirstPage',
  'LastPage',
  'Undo',
  'Redo',
  'Logout',
  'Login',
  'OpenInNew',
]
  .map((name) => `[dir='rtl'] [data-testid='${name}Icon'], [dir='rtl'] [data-testid='${name}OutlinedIcon']`)
  .join(', ');

/**
 * The global styles of a right-to-left page: `BrandThemeProvider` and the right-to-left stories render them.
 * `scale`, not `transform`: it composes with an icon's own rotation (an expanded disclosure).
 */
export const MIRRORED_ICON_STYLES = { [MIRRORED_ICONS]: { scale: '-1 1' } };

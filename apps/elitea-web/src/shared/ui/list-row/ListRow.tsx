import { createContext, useContext, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import ListItem from '@mui/material/ListItem';
import ListItemButton from '@mui/material/ListItemButton';
import ListItemText from '@mui/material/ListItemText';
import type { SxProps, Theme } from '@mui/material/styles';

/**
 * Whether the rows of the list around are dense. `ListRows` sets it once for all its rows; `null` means there is
 * no `ListRows` around, and the row reports it in development (an orphan `<li>` is invalid HTML).
 */
const DenseContext = createContext<boolean | null>(null);

/**
 * At most one source of the list's name: a label or the id of a visible heading. A list may have none when its
 * container already names it (a dialog named by its title).
 */
type ListRowsNameProps =
  | { readonly 'aria-label'?: string | undefined; readonly 'aria-labelledby'?: never }
  | { readonly 'aria-label'?: never; readonly 'aria-labelledby'?: string | undefined };

export type ListRowsProps = ListRowsNameProps & {
  readonly children: ReactNode;
  /** Dense rows (2rem), as in a navigation column. Default rows are 2.5rem, as a menu item. */
  readonly dense?: boolean | undefined;
  readonly 'data-testid'?: string | undefined;
};

/**
 * A plain list of `ListRow`s: a `<ul>` with no surface of its own. MUI's `<List>` is not used, because the
 * theme draws every `MuiList` as a menu (`shared/brand/mui-overrides/MuiList.ts`).
 */
export function ListRows({
  children,
  dense = false,
  'aria-label': label,
  'aria-labelledby': labelledBy,
  'data-testid': testId,
}: ListRowsProps): ReactNode {
  return (
    <DenseContext.Provider value={dense}>
      <Box
        component="ul"
        // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role -- it is a <ul>; Safari's VoiceOver drops the implicit role of a list styled with list-style: none
        role="list"
        aria-label={label}
        aria-labelledby={labelledBy}
        data-testid={testId}
        sx={listSx}
      >
        {children}
      </Box>
    </DenseContext.Provider>
  );
}

interface ListRowBaseProps {
  /** The row's main line. */
  readonly primary: ReactNode;
  /** A second, smaller line under the main one. Inline content only: the theme renders this line as a `<p>`. */
  readonly secondary?: ReactNode;
  /**
   * Before the text: an icon, an avatar. A checkbox only on a static row: on a clickable one this slot is inside
   * the row's button, and a control there would nest in it (put controls in `actions`).
   */
  readonly start?: ReactNode;
  /** After the text, inside the row: a count or a label. Not a control: it is part of the row's own click area. */
  readonly end?: ReactNode;
  /** Controls after the row (buttons, a menu). They sit outside the row's click area, so a button never nests in a button. */
  readonly actions?: ReactNode;
  readonly 'data-testid'?: string | undefined;
}

interface StaticListRowProps extends ListRowBaseProps {
  readonly onClick?: never;
  readonly selected?: never;
  readonly disabled?: never;
}

interface InteractiveListRowProps extends ListRowBaseProps {
  /** The row's action. It gets nothing: the screen knows which row it is. */
  readonly onClick: () => void;
  /** The current row of the list; announced as `aria-current`. */
  readonly selected?: boolean | undefined;
  readonly disabled?: boolean | undefined;
}

export type ListRowProps = StaticListRowProps | InteractiveListRowProps;

/**
 * A row outside `ListRows` renders an `<li>` with no list around it. Development and tests report it once; a
 * production build removes the branch (`import.meta.env.DEV` is false there).
 */
let orphanReported = false;
function reportOrphanRow(): void {
  if (!import.meta.env.DEV || orphanReported) return;
  orphanReported = true;
  console.error('ListRow: render it inside ListRows; outside a list it is an <li> with no <ul> around it.');
}

/** `null`, `false`, `undefined` and `''` draw nothing (a conditional prop must not leave an empty element). */
function present(node: ReactNode): boolean {
  return node !== undefined && node !== null && node !== false && node !== '';
}

/** One row of a `ListRows` list: static, or a button with selected and disabled states. */
export function ListRow({
  primary,
  secondary,
  start,
  end,
  actions,
  onClick,
  selected,
  disabled,
  'data-testid': testId,
}: ListRowProps): ReactNode {
  const listDense = useContext(DenseContext);
  if (listDense === null) reportOrphanRow();
  const dense = listDense === true;
  const content = (
    <>
      {present(start) && <Box sx={slotSx}>{start}</Box>}
      <ListItemText
        primary={primary}
        secondary={present(secondary) ? secondary : undefined}
        sx={textSx}
      />
      {present(end) && <Box sx={slotSx}>{end}</Box>}
    </>
  );
  return (
    <ListItem
      disablePadding
      disableGutters
      data-testid={testId}
      sx={itemSx}
    >
      {typeof onClick === 'function' ? (
        <ListItemButton
          selected={selected === true}
          disabled={disabled === true}
          aria-current={selected === true ? 'true' : undefined}
          onClick={() => {
            onClick();
          }}
          sx={buttonSx(dense, disabled === true)}
        >
          {content}
        </ListItemButton>
      ) : (
        <Box sx={staticSx(dense)}>{content}</Box>
      )}
      {present(actions) && <Box sx={actionsSx}>{actions}</Box>}
    </ListItem>
  );
}

const listSx: SxProps<Theme> = {
  listStyle: 'none',
  margin: 0,
  padding: 0,
  display: 'flex',
  flexDirection: 'column',
};

const itemSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1, minWidth: 0 };

/** Padding, height and gap shared by both kinds, so a static row lines up with a clickable one. */
function rowBoxSx(dense: boolean) {
  return {
    display: 'flex',
    alignItems: 'center',
    flexGrow: 1,
    minWidth: 0,
    boxSizing: 'border-box',
    gap: 1.5,
    py: dense ? 0.5 : 1,
    px: dense ? 1 : 2,
    minHeight: dense ? '2rem' : '2.5rem',
  } as const;
}

function staticSx(dense: boolean): SxProps<Theme> {
  return rowBoxSx(dense);
}

function buttonSx(dense: boolean, disabled: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    ...rowBoxSx(dense),
    borderRadius: theme.vars.shape.radiusSm,
    '&.Mui-selected, &.Mui-selected.Mui-focusVisible': { backgroundColor: theme.vars.palette.role.selected },
    '&.Mui-disabled': { opacity: 0.5 },
    // A disabled row cannot be hovered into a state or focused, so it carries no hover or ring rules.
    ...(!disabled && {
      '&:hover, &.Mui-focusVisible:hover': {
        backgroundColor: theme.vars.palette.role.hover,
        '@media (hover: none)': { backgroundColor: 'transparent' },
      },
      '&.Mui-selected:hover, &.Mui-selected.Mui-focusVisible:hover': {
        backgroundColor: theme.vars.palette.background.select.selected.hover,
        '@media (hover: none)': { backgroundColor: theme.vars.palette.role.selected },
      },
      // MUI tints a focused row with `action.focus`; here focus is a ring only, the fill keeps the row's state.
      // The ring sits inside the row: a scrolling list clips a ring drawn outside it.
      '&.Mui-focusVisible': {
        backgroundColor: 'transparent',
        outline: `0.125rem solid ${theme.vars.palette.focus.ring}`,
        outlineOffset: '-0.125rem',
      },
    }),
  });
}

const slotSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', flexShrink: 0 };

/** The theme sets the two lines' type (`MuiListItemText`); the row removes MUI's own vertical margin. */
const textSx: SxProps<Theme> = { my: 0, minWidth: 0 };

const actionsSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 0.5, flexShrink: 0 };

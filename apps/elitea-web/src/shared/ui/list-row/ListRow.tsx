import { createContext, useContext, type MouseEvent, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import ListItem from '@mui/material/ListItem';
import ListItemButton from '@mui/material/ListItemButton';
import ListItemText from '@mui/material/ListItemText';
import type { SxProps, Theme } from '@mui/material/styles';

import { isEmptyNode } from '../lib/isEmptyNode';
import { chosenRowFill, chosenRowForcedColors, chosenRowInk } from '../lib/rowFill';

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
  /** The rows lie on one framed surface: a list that stands alone on a page or in a panel, not in a menu or a card. */
  readonly framed?: boolean | undefined;
  readonly 'data-testid'?: string | undefined;
};

/**
 * A plain list of `ListRow`s: a `<ul>` with no surface of its own unless it is `framed`. MUI's `<List>` is not used, because the
 * theme draws every `MuiList` as a menu (`shared/brand/mui-overrides/MuiList.ts`).
 */
export function ListRows({
  children,
  dense = false,
  framed = false,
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
        sx={framed ? framedListSx : listSx}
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
  /**
   * Controls after the row (buttons, a menu). They sit outside the row's click area, so a button never nests in a
   * button, but inside the row's fill: a selected or hovered row is painted under them too. A disabled row dims them
   * and makes them inert, so nothing on a row that looks unavailable can be used.
   */
  readonly actions?: ReactNode;
  /** `data-*` attributes of the row, for a script or a test that finds it by its id. */
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>> | undefined;
  readonly 'data-testid'?: string | undefined;
}

interface StaticListRowProps extends ListRowBaseProps {
  readonly href?: never;
  readonly onClick?: never;
  readonly selected?: never;
  readonly disabled?: never;
}

interface InteractiveListRowProps extends ListRowBaseProps {
  readonly href?: never;
  /** The row's action. It gets nothing: the screen knows which row it is. */
  readonly onClick: () => void;
  /** The current row of the list; announced as `aria-current`. */
  readonly selected?: boolean | undefined;
  readonly disabled?: boolean | undefined;
}

interface LinkListRowProps extends ListRowBaseProps {
  /** The row is a link: its address can be copied, and a click with Ctrl or Cmd, or a middle click, opens it in a new tab. */
  readonly href: string;
  /**
   * Runs before the browser follows the link, for example to go there without a page load. A click that asks for a
   * new tab or a window (Ctrl, Cmd, Shift, Alt) stays the browser's and does not come here.
   */
  readonly onClick?: ((event: MouseEvent<HTMLElement>) => void) | undefined;
  /** The current row of the list; announced as `aria-current`. */
  readonly selected?: boolean | undefined;
  readonly disabled?: never;
}

export type ListRowProps = StaticListRowProps | InteractiveListRowProps | LinkListRowProps;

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

interface RowButtonProps {
  readonly href: string | undefined;
  readonly onClick: InteractiveListRowProps['onClick'] | LinkListRowProps['onClick'];
  readonly selected: boolean;
  readonly disabled: boolean;
  readonly dense: boolean;
  readonly children: ReactNode;
}

/** A click with a modifier: the browser opens a new tab or a window, or saves the page. */
function isBrowserClick(event: MouseEvent): boolean {
  return event.metaKey || event.ctrlKey || event.shiftKey || event.altKey;
}

/** The click area of a row: a link when it has an address, else a button. */
function RowButton({ href, onClick, selected, disabled, dense, children }: RowButtonProps): ReactNode {
  return (
    <ListItemButton
      {...(href === undefined ? {} : { href })}
      selected={selected}
      disabled={disabled}
      aria-current={selected ? 'true' : undefined}
      onClick={(event: MouseEvent<HTMLElement>) => {
        // A button's action gets nothing; a link's handler gets the event, so it can stop the page load.
        if (href === undefined) (onClick as () => void)();
        else if (!isBrowserClick(event)) onClick?.(event);
      }}
      sx={buttonSx(dense)}
    >
      {children}
    </ListItemButton>
  );
}

function RowActions({ disabled, children }: { readonly disabled: boolean; readonly children: ReactNode }): ReactNode {
  if (isEmptyNode(children)) return null;
  return (
    <Box
      inert={disabled}
      sx={disabled ? disabledActionsSx : actionsSx}
    >
      {children}
    </Box>
  );
}

/** One row of a `ListRows` list: static, a button with selected and disabled states, or a link. */
export function ListRow({
  primary,
  secondary,
  start,
  end,
  actions,
  dataAttributes,
  href,
  onClick,
  selected,
  disabled,
  'data-testid': testId,
}: ListRowProps): ReactNode {
  const listDense = useContext(DenseContext);
  if (listDense === null) reportOrphanRow();
  const dense = listDense === true;
  const interactive = href !== undefined || typeof onClick === 'function';
  const isSelected = interactive && selected === true;
  const isDisabled = interactive && disabled === true;
  const content = (
    <>
      {!isEmptyNode(start) && <Box sx={slotSx}>{start}</Box>}
      <ListItemText
        primary={primary}
        secondary={isEmptyNode(secondary) ? undefined : secondary}
        slotProps={{ primary: { sx: primarySx } }}
        sx={textSx}
      />
      {!isEmptyNode(end) && <Box sx={slotSx}>{end}</Box>}
    </>
  );
  return (
    <ListItem
      disablePadding
      {...dataAttributes}
      data-testid={testId}
      sx={interactive ? interactiveItemSx(isSelected, isDisabled) : itemSx}
    >
      {interactive ? (
        <RowButton
          href={href}
          onClick={onClick}
          selected={isSelected}
          disabled={isDisabled}
          dense={dense}
        >
          {content}
        </RowButton>
      ) : (
        <Box sx={staticSx(dense)}>{content}</Box>
      )}
      <RowActions disabled={isDisabled}>{actions}</RowActions>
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

const framedListSx: SxProps<Theme> = (theme: Theme) => ({
  listStyle: 'none',
  margin: 0,
  display: 'flex',
  flexDirection: 'column',
  flexShrink: 0,
  padding: 0.5,
  border: `0.0625rem solid ${theme.vars.palette.role.border}`,
  borderRadius: theme.vars.shape.radiusMd,
  background: theme.vars.palette.background.card.default,
});

const itemBaseSx = { display: 'flex', alignItems: 'center', gap: 1, minWidth: 0 } as const;
const itemSx: SxProps<Theme> = itemBaseSx;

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

/**
 * The row's fill lives on the `<li>`, so a selected or hovered row is painted under its `actions` too (they sit
 * outside the button). The button keeps the radius only so its focus ring follows the row's corners.
 */
function interactiveItemSx(selected: boolean, disabled: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    ...itemBaseSx,
    borderRadius: theme.vars.shape.radiusSm,
    ...(selected && {
      backgroundColor: chosenRowFill(theme),
      ...chosenRowForcedColors,
      ...chosenRowInk,
    }),
    // A disabled row cannot be hovered into a state, so it carries no hover rules.
    ...(!disabled && {
      '&:hover': {
        backgroundColor: selected
          ? chosenRowFill(theme)
          : theme.vars.palette.role.hover,
        '@media (hover: none)': {
          backgroundColor: selected ? chosenRowFill(theme) : 'transparent',
        },
      },
    }),
  });
}

function buttonSx(dense: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    ...rowBoxSx(dense),
    borderRadius: theme.vars.shape.radiusSm,
    // MUI paints selected, hover and focus on the button; the `<li>` paints them here, so the button stays clear.
    '&, &:hover, &.Mui-selected, &.Mui-selected:hover, &.Mui-focusVisible, &.Mui-selected.Mui-focusVisible': {
      backgroundColor: 'transparent',
    },
    '&.Mui-disabled': { opacity: 0.5 },
    // Focus is a ring only. It sits inside the row: a scrolling list clips a ring drawn outside it.
    // A disabled row cannot be focused, so the rule never applies to one.
    '&.Mui-focusVisible': {
      outline: `0.125rem solid ${theme.vars.palette.focus.ring}`,
      outlineOffset: '-0.125rem',
    },
  });
}

const slotSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', flexShrink: 0 };

/** The theme sets the two lines' type (`MuiListItemText`); the row removes MUI's own vertical margin. */
const textSx: SxProps<Theme> = { my: 0, minWidth: 0 };

const actionsBaseSx = { display: 'flex', alignItems: 'center', gap: 0.5, flexShrink: 0 } as const;
const actionsSx: SxProps<Theme> = actionsBaseSx;
/** The same dimming as the disabled button. */
const disabledActionsSx: SxProps<Theme> = { ...actionsBaseSx, opacity: 0.5 };

/** The name of the row is the strong line; the second one stays muted. */
const primarySx: SxProps<Theme> = (theme: Theme) => ({ color: theme.vars.palette.role.text });

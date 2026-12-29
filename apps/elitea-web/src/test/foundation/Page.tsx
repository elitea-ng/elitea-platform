import { Children, isValidElement, useCallback, useState, type ReactElement, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { COLOR_SCHEME_ATTRIBUTE, CSS_VAR_PREFIX } from '@/shared/brand';
import { monoFontFamily, type EliteaTypographyVariant } from '@/shared/brand/typeScale';

import { markHover, markKeyboardFocus, markPressed, TARGET, usePseudoStates } from './pseudoStates';
import { useBrandFonts } from './useBrandFonts';

/** The CSS variable of a colour role of the pack: `roleVariable('text')` is `--el-palette-role-text`. */
export const roleVariable = (role: string): string => `--${CSS_VAR_PREFIX}-palette-role-${role}`;

interface TextProps {
  readonly children: ReactNode;
  readonly variant?: EliteaTypographyVariant;
}

/** The page's own words in the main text colour. */
export function Ink({ children, variant = 'bodyMedium' }: TextProps): ReactNode {
  return (
    <Typography variant={variant} component="div" sx={inkSx}>
      {children}
    </Typography>
  );
}

/** The page's own words in the secondary text colour. */
export function Muted({ children, variant = 'bodySmall' }: TextProps): ReactNode {
  return (
    <Typography variant={variant} component="div" sx={mutedSx}>
      {children}
    </Typography>
  );
}

/** A name or a value from the code, in the colour of the text around it. */
export function Code({ children }: { readonly children: ReactNode }): ReactNode {
  return (
    <Box component="code" sx={codeSx}>
      {children}
    </Box>
  );
}

interface BrandPageProps {
  readonly title: string;
  readonly lead: ReactNode;
  readonly children: ReactNode;
}

/** The frame of a foundation page: its title, what is on it, and its content. */
export function BrandPage({ title, lead, children }: BrandPageProps): ReactNode {
  useBrandFonts();
  usePseudoStates();
  return (
    <Box sx={pageSx}>
      <Typography variant="headingLarge" sx={inkSx}>
        {title}
      </Typography>
      <Box sx={leadSx}>
        <Muted variant="bodyMedium">{lead}</Muted>
      </Box>
      {children}
    </Box>
  );
}

interface ElementPageProps {
  readonly title: string;
  /** The component in code. */
  readonly component: string;
  readonly about: string;
  readonly children: ReactNode;
}

/** The frame of a page about one element: its name in code and what it is for. */
export function ElementPage({ title, component, about, children }: ElementPageProps): ReactNode {
  return (
    <BrandPage
      title={title}
      lead={
        <>
          {about}
          <br />
          Component: <Code>{component}</Code>
        </>
      }
    >
      {children}
    </BrandPage>
  );
}

/** A colour as people read it: `#4A4DE8`, and `#4A4DE8 · 10%` for a transparent one. Other values do not change. */
function readable(value: string): string {
  if (value.startsWith('#')) return value.toUpperCase();
  const [, red, green, blue, alpha] = /^rgba\((\d+), ?(\d+), ?(\d+), ?([\d.]+)\)$/.exec(value) ?? [];
  if (alpha === undefined) return value;
  const hex = [red, green, blue].map((part) => Number(part).toString(16).padStart(2, '0')).join('');
  return `#${hex.toUpperCase()} · ${Math.round(Number(alpha) * 100)}%`;
}

/** The value a CSS variable has at this place of the page, so it is the value of the scheme around it. */
export function VariableValue({ name }: { readonly name: string }): ReactNode {
  const [value, setValue] = useState('');
  const ref = useCallback(
    (element: HTMLElement | null) => {
      if (element) setValue(getComputedStyle(element).getPropertyValue(name).trim() || 'not in the theme');
    },
    [name],
  );
  return (
    <span ref={ref} data-variable={name}>
      <Code>{readable(value)}</Code>
    </span>
  );
}

interface ExampleProps {
  readonly label: string;
  readonly children: ReactNode;
}

/** A block of a page with a label. `Schemes` reads the label. */
export function Example({ label, children }: ExampleProps): ReactNode {
  return (
    <Box sx={{ mb: 2 }}>
      <Muted>{label}</Muted>
      <Box sx={{ mt: 1 }}>{children}</Box>
    </Box>
  );
}

interface Block {
  readonly label?: string | undefined;
  readonly node: ReactNode;
}

function isExample(node: ReactNode): node is ReactElement<ExampleProps> {
  return isValidElement(node) && node.type === Example;
}

/** The blocks of a page: each `Example` with its label, any other child as it is. */
function blocksOf(children: ReactNode): Block[] {
  return Children.toArray(children).map((node) =>
    isExample(node) ? { label: node.props.label, node: node.props.children } : { node },
  );
}

/** From this number of named blocks a page is several screens long, and starts with links to them. */
const CONTENTS_FROM = 4;

/**
 * The same content in both schemes: light on the left and dark on the right,
 * or dark below light when the two do not fit. Each block has its own pair, so
 * the two copies stay next to each other on a long page. A block is drawn
 * twice, so a part in it takes a generated id, not a fixed one.
 */
export function Schemes({ children }: { readonly children: ReactNode }): ReactNode {
  const blocks = blocksOf(children);
  const labels = blocks.flatMap(({ label }, index) => (label === undefined ? [] : [{ label, index }]));
  return (
    <>
      {labels.length >= CONTENTS_FROM && <Contents labels={labels} />}
      {blocks.map(({ label, node }, index) => (
        <Box key={index} id={blockId(index)} sx={{ mb: 3 }}>
          {label !== undefined && <Muted>{label}</Muted>}
          <Box sx={pairSx}>
            {(['light', 'dark'] as const).map((scheme) => (
              <Box key={scheme} ref={leaveTabOrder} {...{ [COLOR_SCHEME_ATTRIBUTE]: scheme }} sx={halfSx}>
                {index === 0 && (
                  <Box sx={{ mb: 1.5 }}>
                    <Muted>{scheme === 'light' ? 'Light theme' : 'Dark theme'}</Muted>
                  </Box>
                )}
                {node}
              </Box>
            ))}
          </Box>
        </Box>
      ))}
    </>
  );
}

const TAB_STOPS =
  'a[href], button, input, select, textarea, summary, iframe, [contenteditable], audio[controls], video[controls], [tabindex]';

/**
 * The samples take no Tab stop: a page has hundreds, and none does anything.
 * That includes a sample drawn later, and a button that turns on later, which
 * gets its `tabindex` back from MUI.
 */
function leaveTabOrder(half: HTMLElement | null) {
  if (!half) return undefined;
  const leave = () =>
    half.querySelectorAll<HTMLElement>(TAB_STOPS).forEach((element) => {
      if (element.tabIndex !== -1) element.tabIndex = -1;
    });
  leave();
  const observer = new MutationObserver(leave);
  observer.observe(half, { childList: true, subtree: true, attributeFilter: ['tabindex'] });
  return () => observer.disconnect();
}

const blockId = (index: number): string => `block-${index}`;

function Contents({ labels }: { readonly labels: readonly { label: string; index: number }[] }): ReactNode {
  return (
    <Box component="nav" aria-label="Blocks of the page" sx={contentsSx}>
      <Muted>On this page:</Muted>
      {labels.map(({ label, index }) => (
        <Link
          key={index}
          href={`#${blockId(index)}`}
          variant="bodySmall"
          sx={inkSx}
          onClick={(event) => {
            event.preventDefault();
            document.getElementById(blockId(index))?.scrollIntoView({ block: 'start' });
          }}
        >
          {label}
        </Link>
      ))}
    </Box>
  );
}

/**
 * For a page whose element is a landmark (a region, a navigation). It stands on
 * the page many times with one name; a screen of the app has it once. Only this
 * rule is off.
 */
export const REPEATED_LANDMARKS = {
  a11y: { config: { rules: [{ id: 'landmark-unique', enabled: false }] } },
} as const;

const ROW_ATTRIBUTE = 'data-row';
const STATE_ATTRIBUTE = 'data-state';

/** The selector of a cell of a state grid, or of every cell of a row when no state is given. */
export const cellSelector = (row: string, state?: string): string =>
  `[${ROW_ATTRIBUTE}="${row}"]` + (state === undefined ? '' : `[${STATE_ATTRIBUTE}="${state}"]`);

export const POINTER_STATES = ['default', 'hover', 'keyboard focus', 'pressed'] as const;

const CELL_REF: Readonly<Record<string, typeof markHover>> = {
  hover: markHover,
  'keyboard focus': markKeyboardFocus,
  pressed: markPressed,
};

export interface StateGridRow {
  readonly label: string;
  readonly cell: (state: string) => ReactNode;
  /** The selector of the element that hover, focus and press are drawn on, when it is not the first control. */
  readonly target?: string;
}

interface StateGridProps {
  readonly states: readonly string[];
  readonly rows: readonly StateGridRow[];
  /** The states go down and the variants across, for a wide control with many states. */
  readonly transpose?: boolean;
}

function Cell({ row, state }: { readonly row: StateGridRow; readonly state: string }): ReactNode {
  return (
    <div {...{ [STATE_ATTRIBUTE]: state, [ROW_ATTRIBUTE]: row.label, [TARGET]: row.target }} ref={CELL_REF[state]}>
      {row.cell(state)}
    </div>
  );
}

/** One row for each variant and one column for each state, or the other way with `transpose`. */
export function StateGrid({ states, rows, transpose = false }: StateGridProps): ReactNode {
  const across = transpose ? rows.map(({ label }) => label) : states;
  const lines = transpose
    ? states.map((state) => ({ label: state, cells: rows.map((row) => ({ row, state })) }))
    : rows.map((row) => ({ label: row.label, cells: states.map((state) => ({ row, state })) }));
  const column = transpose ? 'max-content' : 'minmax(max-content, 1fr)';
  return (
    <Box sx={{ ...gridSx, gridTemplateColumns: `minmax(120px, max-content) repeat(${across.length}, ${column})` }}>
      <span />
      {across.map((label) => (
        <Muted key={label}>{label}</Muted>
      ))}
      {lines.map(({ label, cells }) => (
        <Box key={label} sx={{ display: 'contents' }}>
          <Muted>{label}</Muted>
          {cells.map(({ row, state }) => (
            <Cell key={`${row.label} ${state}`} row={row} state={state} />
          ))}
        </Box>
      ))}
    </Box>
  );
}

const inkSx: SxProps<Theme> = { color: (theme) => theme.vars.palette.role.text };
const mutedSx: SxProps<Theme> = { color: (theme) => theme.vars.palette.role.textMuted };
const codeSx: SxProps<Theme> = { fontFamily: monoFontFamily };
const pageSx: SxProps<Theme> = {
  p: 3,
  minHeight: '100vh',
  boxSizing: 'border-box',
  color: (theme) => theme.vars.palette.role.text,
  backgroundColor: (theme) => theme.vars.palette.role.bg,
};
const leadSx: SxProps<Theme> = { mt: 1, mb: 3, maxWidth: 760 };
const contentsSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', rowGap: 0.5, columnGap: 2, mb: 3 };
const pairSx: SxProps<Theme> = {
  display: 'flex',
  flexWrap: 'wrap',
  mt: 1,
  border: 1,
  borderColor: (theme) => theme.vars.palette.role.border,
};
const halfSx: SxProps<Theme> = {
  flex: '1 1 0',
  // A half does not scroll sideways: a state out of view is a state nobody sees.
  minWidth: 'max-content',
  p: 1.5,
  color: (theme) => theme.vars.palette.role.text,
  backgroundColor: (theme) => theme.vars.palette.role.bg,
};
const gridSx = { display: 'grid', rowGap: 1.5, columnGap: 2, alignItems: 'center' } as const;

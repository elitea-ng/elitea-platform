import type { ReactNode } from 'react';

import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, waitFor, within } from 'storybook/test';

import SmartToyOutlinedIcon from '@mui/icons-material/SmartToyOutlined';
import Alert, { type AlertProps } from '@mui/material/Alert';
import AlertTitle from '@mui/material/AlertTitle';
import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import LinearProgress from '@mui/material/LinearProgress';
import Skeleton from '@mui/material/Skeleton';
import Snackbar from '@mui/material/Snackbar';
import SnackbarContent from '@mui/material/SnackbarContent';
import Tooltip from '@mui/material/Tooltip';

import { AnimatedLoadingText } from '@/shared/ui/AnimatedLoadingText';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { ConditionalTooltip } from '@/shared/ui/ConditionalTooltip';
import { EmptyState, type EmptyStateProps } from '@/shared/ui/empty-state';
import { ErrorToast } from '@/shared/ui/ErrorToast';
import { InfoTooltip } from '@/shared/ui/InfoTooltip';
import { NoResultsMessage } from '@/shared/ui/NoResultsMessage';
import { NoticeToast } from '@/shared/ui/NoticeToast';
import { cellOf, lookOf } from '@/test/foundation/look';
import { OverlayFrame } from '@/test/foundation/OverlayFrame';
import {
  cellSelector,
  ElementPage,
  Example,
  POINTER_STATES,
  Schemes,
  StateGrid,
  type StateGridRow,
} from '@/test/foundation/Page';

/** What the app says to the person: a message on the page, a hint, a result, work in progress, nothing to show. */
const meta = {
  title: 'Foundation/Messages and states',
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

const noop = () => undefined;

/** An example text that fits each severity. */
const ALERTS = [
  { severity: 'success', title: 'Agent saved', message: 'The team can see the changes.' },
  { severity: 'info', title: 'New agent version', message: 'Open it to see the changes.' },
  { severity: 'warning', title: 'Not everything was saved', message: 'Two files did not upload.' },
  { severity: 'error', title: 'Could not save', message: 'Check your connection.' },
] as const;
const ALERT_VARIANTS = ['standard', 'outlined', 'filled'] as const;

const RETRY = (
  <BaseBtn color="inherit" size="small">
    Retry
  </BaseBtn>
);
const ALERT_EXTRAS: Readonly<Record<string, AlertProps>> = {
  'with an action': { action: RETRY },
  closable: { onClose: noop, closeText: 'Close' },
};

const alertRows = (variant: (typeof ALERT_VARIANTS)[number]): readonly StateGridRow[] =>
  ALERTS.map(({ severity, title, message }) => ({
    label: `${variant} · ${severity}`,
    cell: (state) => (
      <Alert severity={severity} variant={variant} sx={{ width: 270 }} {...ALERT_EXTRAS[state]}>
        {state === 'with a title' && <AlertTitle>{title}</AlertTitle>}
        {message}
      </Alert>
    ),
  }));
const alertControlRows = (variant: (typeof ALERT_VARIANTS)[number]): readonly StateGridRow[] =>
  ALERTS.flatMap(({ severity, message }) =>
    Object.entries(ALERT_EXTRAS).map(([extra, props]) => ({
      label: `${variant} · ${severity} · ${extra}`,
      cell: () => (
        <Alert severity={severity} variant={variant} sx={{ width: 270 }} {...props}>
          {message}
        </Alert>
      ),
    })),
  );
const ALERT_BLOCKS = ALERT_VARIANTS.flatMap((variant) => [
  {
    label: `Alert · ${variant}`,
    states: ['message', 'with a title', 'with an action', 'closable'],
    rows: alertRows(variant),
  },
  {
    label: `Alert · ${variant} · states of its controls`,
    states: POINTER_STATES,
    rows: alertControlRows(variant),
  },
]);

const BANNER_TEXT = 'Could not save the agent. Check your connection and save again.';
/** The banner opens its full text on a click, as in the app. */
const expandBanner = (cell: HTMLElement | null) =>
  cell?.querySelector<HTMLElement>('button[aria-expanded="false"]')?.click();
const BANNER_VARIANTS = ['warning', 'error', 'info'] as const;
const BANNER_ROWS: readonly StateGridRow[] = BANNER_VARIANTS.map((variant) => ({
  label: variant,
  cell: (state) => (
    <Box ref={state === 'expanded' ? expandBanner : undefined} sx={{ width: 210 }}>
      <BannerMessage variant={variant} message={BANNER_TEXT} />
    </Box>
  ),
}));

export const BannerPage: Story = {
  name: 'Banner, page error',
  // A known defect: the text of the warning banner is 4.49:1 in light (4.5:1 is necessary). Only its row is out.
  parameters: { a11y: { context: { exclude: [cellSelector('warning')] } } },
  render: () => (
    <ElementPage
      title="Banner, page error"
      component="BannerMessage, Alert (MUI)"
      about="A message that stays on the page until it is resolved or closed."
    >
      <Schemes>
        <Example label="BannerMessage · collapsed and expanded">
          <StateGrid states={[...POINTER_STATES, 'expanded']} rows={BANNER_ROWS} />
        </Example>
        <Example label="BannerMessage · the full message in a tooltip">
          <OverlayFrame open="tooltip" sx={{ pt: 9, px: 6, width: 306 }}>
            <BannerMessage variant="error" message={BANNER_TEXT} />
          </OverlayFrame>
        </Example>
        {ALERT_BLOCKS.map(({ label, states, rows }) => (
          <Example key={label} label={label}>
            <StateGrid states={states} rows={rows} />
          </Example>
        ))}
      </Schemes>
    </ElementPage>
  ),
  // An expanded banner shows more than one line, and the four severities differ in each variant.
  play: async ({ canvasElement }) => {
    const textOf = (state: string) => within(cellOf(canvasElement, 'warning', state)).getByText(BANNER_TEXT);
    await waitFor(() => expect(textOf('expanded').clientHeight).toBeGreaterThan(textOf('default').clientHeight));
    for (const variant of ALERT_VARIANTS) {
      const looks = ALERTS.map(({ severity }) => lookOf(canvasElement, `${variant} · ${severity}`, 'message'));
      await expect(new Set(looks).size, variant).toBe(ALERTS.length);
    }
  },
};

const HINT_ROOM = { pt: 6, px: 8, pb: 1 };
const INFO_ROWS: readonly StateGridRow[] = [
  { label: 'icon · 16', hint: <InfoTooltip title="The team sees the name" /> },
  {
    label: 'link · 24',
    hint: <InfoTooltip title="Open documentation" href="#documentation" size={{ width: 24, height: 24 }} />,
  },
  {
    label: 'formatted text',
    hint: (
      <InfoTooltip
        title={
          <span>
            <strong>The name</strong> is visible to the team
          </span>
        }
        ariaLabel="About the agent name"
      />
    ),
  },
  { label: 'disableTooltip', hint: <InfoTooltip title="The team sees the name" disableTooltip /> },
].map(({ label, hint }) => ({
  label,
  cell: () => (
    <OverlayFrame open="tooltip" sx={HINT_ROOM}>
      {/* The icon takes the height of its parent; in the app that is a line of text. */}
      <Box sx={{ display: 'inline-flex' }}>{hint}</Box>
    </OverlayFrame>
  ),
}));

const CUT_ROWS: readonly StateGridRow[] = [
  { label: 'cut · arrow', width: 100, arrow: true },
  { label: 'cut · no arrow', width: 100, arrow: false },
  { label: 'fits', width: 250, arrow: true },
].map(({ label, width, arrow }) => ({
  label,
  cell: () => (
    <OverlayFrame open="tooltip" sx={HINT_ROOM}>
      <Box sx={{ width, whiteSpace: 'nowrap' }}>
        <ConditionalTooltip title="Code review agent" placement="top" arrow={arrow}>
          Code review agent
        </ConditionalTooltip>
      </Box>
    </OverlayFrame>
  ),
}));

const SIDES = ['top', 'right', 'bottom', 'left'] as const;
/** The button is larger than the tooltip, so that start, middle and end are three places. */
const sideRows = (side: (typeof SIDES)[number]): readonly StateGridRow[] =>
  ([`${side}-start`, side, `${side}-end`] as const).map((placement) => ({
    label: placement,
    cell: (state) => (
      <OverlayFrame open="tooltip" sx={{ px: 14, py: 6 }}>
        <Tooltip title="Agent name" placement={placement} arrow={state === 'with an arrow'} describeChild>
          <BaseBtn variant="secondary" sx={{ minWidth: 160, minHeight: 64 }}>
            Description
          </BaseBtn>
        </Tooltip>
      </OverlayFrame>
    ),
  }));
const SIDE_BLOCKS = SIDES.map((side) => ({ side, rows: sideRows(side) }));

export const TooltipPage: Story = {
  name: 'Tooltip',
  render: () => (
    <ElementPage
      title="Tooltip"
      component="InfoTooltip, ConditionalTooltip, Tooltip (MUI)"
      about="A short explanation on hover or keyboard focus."
    >
      <Schemes>
        <Example label="InfoTooltip · icon, link, formatted text, tooltip off">
          <StateGrid states={POINTER_STATES} rows={INFO_ROWS} />
        </Example>
        <Example label="ConditionalTooltip · shows the full text only when it is cut">
          <StateGrid states={['tooltip open']} rows={CUT_ROWS} />
        </Example>
        {SIDE_BLOCKS.map(({ side, rows }) => (
          <Example key={side} label={`Tooltip · ${side}`}>
            <StateGrid states={['no arrow', 'with an arrow']} rows={rows} />
          </Example>
        ))}
      </Schemes>
    </ElementPage>
  ),
  // Each tooltip is open on its side of the button, and a text that fits has none.
  play: async ({ canvasElement }) => {
    const boxesOf = async (placement: string) => {
      const cell = within(cellOf(canvasElement, placement, 'no arrow'));
      const tip = (await cell.findByRole('tooltip')).getBoundingClientRect();
      return { tip, button: cell.getByRole('button').getBoundingClientRect() };
    };
    const isAt = {
      top: ({ tip, button }) => tip.bottom <= button.top + 1,
      right: ({ tip, button }) => tip.left >= button.right - 1,
      bottom: ({ tip, button }) => tip.top >= button.bottom - 1,
      left: ({ tip, button }) => tip.right <= button.left + 1,
    } satisfies Record<string, (boxes: Awaited<ReturnType<typeof boxesOf>>) => boolean>;
    for (const { side, rows } of SIDE_BLOCKS) {
      for (const { label } of rows) {
        await waitFor(async () => expect(isAt[side](await boxesOf(label)), label).toBe(true));
      }
    }
    await expect(within(cellOf(canvasElement, 'fits', 'tooltip open')).queryByRole('tooltip')).toBeNull();
  },
};

/** A toast in the app stands at an edge of the window; here, at the same edge of the dashed frame. */
function ToastFrame({ children, width = 560 }: { readonly children: ReactNode; readonly width?: number }): ReactNode {
  return (
    <OverlayFrame sx={{ width, height: 130, outline: '1px dashed', outlineColor: 'divider' }}>{children}</OverlayFrame>
  );
}

const ERROR_VARIANTS = ['filled', 'standard'] as const;
const TOAST_ROWS: readonly StateGridRow[] = [
  ...ERROR_VARIANTS.map((variant) => ({
    label: `ErrorToast · ${variant}`,
    toast: <ErrorToast message="Could not save" variant={variant} onClose={noop} />,
  })),
  {
    label: 'Snackbar · with an action',
    toast: (
      <Snackbar open anchorOrigin={{ vertical: 'bottom', horizontal: 'left' }}>
        <SnackbarContent
          message="Saved"
          action={
            <BaseBtn color="inherit" size="small">
              Open
            </BaseBtn>
          }
        />
      </Snackbar>
    ),
  },
].map(({ label, toast }) => ({ label, cell: () => <ToastFrame width={340}>{toast}</ToastFrame> }));

const PLACES = (['top', 'bottom'] as const).flatMap((vertical) =>
  (['left', 'center', 'right'] as const).map((horizontal) => ({ vertical, horizontal })),
);

export const ToastPage: Story = {
  name: 'Toast',
  render: () => (
    <ElementPage
      title="Toast"
      component="NoticeToast, ErrorToast, Snackbar (MUI)"
      about="The result of an action; closes on its own."
    >
      <Schemes>
        <Example label="NoticeToast · success, at the bottom">
          <ToastFrame>
            <NoticeToast message="Agent saved" onClose={noop} />
          </ToastFrame>
        </Example>
        {ERROR_VARIANTS.map((variant) => (
          <Example key={variant} label={`ErrorToast · ${variant}, at the top`}>
            <ToastFrame>
              <ErrorToast message="Could not save the agent" variant={variant} onClose={noop} />
            </ToastFrame>
          </Example>
        ))}
        <Example label="States of the close button and the action">
          <StateGrid transpose states={POINTER_STATES} rows={TOAST_ROWS} />
        </Example>
        {PLACES.map((anchorOrigin) => {
          const place = `${anchorOrigin.vertical}, ${anchorOrigin.horizontal}`;
          return (
            <Example key={place} label={`Snackbar · ${place}`}>
              <Box data-place={place}>
                <ToastFrame>
                  <Snackbar open anchorOrigin={anchorOrigin} message="Agent saved" />
                </ToastFrame>
              </Box>
            </Example>
          );
        })}
        {ALERTS.map(({ severity, title }) => (
          <Example key={severity} label={`Snackbar with an Alert · ${severity}`}>
            <ToastFrame>
              <Snackbar open>
                <Alert severity={severity} onClose={noop} closeText="Close">
                  {title}
                </Alert>
              </Snackbar>
            </ToastFrame>
          </Example>
        ))}
      </Schemes>
    </ElementPage>
  ),
  // Each toast stands inside its frame, near the edge it is named after.
  play: async ({ canvasElement }) => {
    for (const { vertical, horizontal } of PLACES) {
      const place = `${vertical}, ${horizontal}`;
      const block = canvasElement.querySelector<HTMLElement>(`[data-place="${place}"]`);
      if (!block) throw new Error(`no block ${place}`);
      const toast = await within(block).findByRole('alert');
      await waitFor(async () => {
        const frame = block.firstElementChild?.getBoundingClientRect() ?? new DOMRect();
        const box = toast.getBoundingClientRect();
        const middle = { x: box.x + box.width / 2 - frame.x, y: box.y + box.height / 2 - frame.y };
        await expect(middle.y < frame.height / 2, place).toBe(vertical === 'top');
        await expect(box.left >= frame.left && box.right <= frame.right, place).toBe(true);
        const side =
          Math.abs(middle.x - frame.width / 2) < 2 ? 'center' : middle.x < frame.width / 2 ? 'left' : 'right';
        await expect(side, place).toBe(horizontal);
      });
    }
  },
};

const COLOURS = ['primary', 'secondary', 'error', 'info', 'success', 'warning', 'inherit'] as const;
const DONE: Readonly<Record<string, number>> = { '0%': 0, '50%': 50, '100%': 100 };
const circleRows = (size: number): readonly StateGridRow[] =>
  COLOURS.map((color) => ({
    label: `${size} · ${color}`,
    cell: (state) => (
      <CircularProgress
        size={size}
        color={color}
        aria-label="Code review"
        {...(state in DONE ? { variant: 'determinate', value: DONE[state] ?? 0 } : {})}
      />
    ),
  }));
const CIRCLE_BLOCKS = [16, 24, 40, 64].map((size) => ({ size, rows: circleRows(size) }));
const THICKNESS: Readonly<Record<string, object>> = {
  thin: { thickness: 2 },
  thick: { thickness: 6 },
  'no shrink': { disableShrink: true },
};
const THICKNESS_ROWS: readonly StateGridRow[] = [
  { label: '40', cell: (state) => <CircularProgress aria-label="Code review" {...THICKNESS[state]} /> },
];
const LINE_VARIANTS = ['indeterminate', 'determinate', 'buffer', 'query'] as const;
const LINE_ROWS: readonly StateGridRow[] = COLOURS.map((color) => ({
  label: color,
  cell: (state) => (
    <LinearProgress
      color={color}
      variant={LINE_VARIANTS.find((variant) => variant === state) ?? 'indeterminate'}
      value={50}
      valueBuffer={75}
      aria-label="Code review"
      sx={{ width: 130 }}
    />
  ),
}));
const SKELETONS: readonly StateGridRow[] = [
  { shape: 'text', width: 150, height: 24 },
  { shape: 'rectangular', width: 150, height: 40 },
  { shape: 'rounded', width: 150, height: 40 },
  { shape: 'circular', width: 40, height: 40 },
].map(({ shape, width, height }) => ({
  label: shape,
  cell: (state) => (
    <Skeleton
      variant={shape as 'text'}
      width={width}
      height={height}
      animation={state === 'no animation' ? false : (state as 'pulse')}
    />
  ),
}));

const LOADING_TEXT = 'The agent is reviewing the code…';

export const LoadingPage: Story = {
  name: 'Loading',
  render: () => (
    <ElementPage
      title="Loading"
      component="AnimatedLoadingText, CircularProgress, LinearProgress, Skeleton (MUI)"
      about="Shows that work is in progress."
    >
      <Schemes>
        <Example label="AnimatedLoadingText">
          <AnimatedLoadingText text={LOADING_TEXT} />
        </Example>
        {CIRCLE_BLOCKS.map(({ size, rows }) => (
          <Example key={size} label={`CircularProgress · size ${size}`}>
            <StateGrid states={['unknown duration', ...Object.keys(DONE)]} rows={rows} />
          </Example>
        ))}
        <Example label="CircularProgress · thickness">
          <StateGrid states={Object.keys(THICKNESS)} rows={THICKNESS_ROWS} />
        </Example>
        <Example label="LinearProgress · 50% done, 75% in the buffer">
          <StateGrid states={LINE_VARIANTS} rows={LINE_ROWS} />
        </Example>
        <Example label="Skeleton">
          <StateGrid states={['pulse', 'wave', 'no animation']} rows={SKELETONS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // The animated text keeps its words apart. A known duration is told as a value, an unknown one is not.
  play: async ({ canvasElement }) => {
    await expect(canvasElement).toHaveTextContent(LOADING_TEXT);
    const valueOf = (state: string) =>
      within(cellOf(canvasElement, '40 · primary', state))
        .getByRole('progressbar')
        .getAttribute('aria-valuenow');
    for (const [state, value] of Object.entries(DONE)) await expect(valueOf(state), state).toBe(String(value));
    await expect(valueOf('unknown duration')).toBeNull();
  },
};

const CREATE = <BaseBtn variant="contained">Create agent</BaseBtn>;
const OPEN_CATALOG = <BaseBtn variant="text">Open the catalog</BaseBtn>;
const TWO_ACTIONS = (
  <>
    {CREATE}
    {OPEN_CATALOG}
  </>
);
const NOTHING_YET = { title: 'No agents yet', description: 'Create an agent to review code.' };

const EMPTY_PAGES: readonly { readonly label: string; readonly props: EmptyStateProps }[] = [
  ...(['applications', 'skills', 'credentials'] as const).map((art) => ({
    label: `picture: ${art}`,
    props: { size: 'page', art, ...NOTHING_YET, actions: TWO_ACTIONS } as const,
  })),
  { label: 'no actions', props: { size: 'page', ...NOTHING_YET } },
  { label: 'one action', props: { size: 'page', title: NOTHING_YET.title, actions: CREATE } },
];
const EMPTY_SECTIONS: readonly { readonly label: string; readonly props: EmptyStateProps }[] = [
  { label: 'title', props: { title: NOTHING_YET.title } },
  { label: 'description', props: { description: NOTHING_YET.description } },
  { label: 'title and description', props: NOTHING_YET },
  {
    label: 'icon and one action',
    props: { icon: <SmartToyOutlinedIcon />, description: NOTHING_YET.description, actions: OPEN_CATALOG },
  },
  { label: 'two actions', props: { title: NOTHING_YET.title, actions: TWO_ACTIONS } },
];

export const EmptyStatePage: Story = {
  name: 'Empty state',
  // A known defect: `NoResultsMessage` gives its description the colour of disabled text, 2.67:1 in light.
  parameters: { a11y: { context: { exclude: ['[data-sample="no results"]'] } } },
  render: () => (
    <ElementPage
      title="Empty state"
      component="EmptyState, NoResultsMessage"
      about="What to show when a page, a section or a search has no content."
    >
      <Schemes>
        {EMPTY_PAGES.map(({ label, props }) => (
          <Example key={label} label={`EmptyState · page · ${label}`}>
            <Box sx={{ width: 560 }}>
              <EmptyState {...props} />
            </Box>
          </Example>
        ))}
        {EMPTY_SECTIONS.map(({ label, props }) => (
          <Example key={label} label={`EmptyState · section · ${label}`}>
            <Box sx={{ display: 'flex', width: 560 }}>
              <EmptyState {...props} />
            </Box>
          </Example>
        ))}
        <Example label="NoResultsMessage">
          <Box data-sample="no results" sx={{ width: 560 }}>
            <NoResultsMessage title="No agents found" description="Change the name or reset the filters." />
          </Box>
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // Every page and section says that it is empty, or what to do next.
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const count = (props: keyof EmptyStateProps) =>
      2 * [...EMPTY_PAGES, ...EMPTY_SECTIONS].filter((sample) => sample.props[props] !== undefined).length;
    await expect(canvas.getAllByText(NOTHING_YET.title)).toHaveLength(count('title'));
    await expect(canvas.getAllByText(NOTHING_YET.description)).toHaveLength(count('description'));
    await expect(canvas.getAllByText('No agents found')).toHaveLength(2);
  },
};

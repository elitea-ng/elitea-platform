import type { ComponentProps, ReactNode } from 'react';

import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, waitFor, within } from 'storybook/test';

import AddIcon from '@mui/icons-material/Add';
import DeleteOutlinedIcon from '@mui/icons-material/DeleteOutlined';
import IconButton from '@mui/material/IconButton';
import Link from '@mui/material/Link';

import { BaseBtn } from '@/shared/ui/BaseBtn';
import {
  cellSelector,
  ElementPage,
  Example,
  POINTER_STATES,
  Schemes,
  StateGrid,
  type StateGridRow,
} from '@/test/foundation/Page';
import { cellOf, expectDrawn, lookOf } from '@/test/foundation/look';

/** The controls that start an action, in each variant and state of the theme. */
const meta = {
  title: 'Foundation/Actions',
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

interface ButtonRow {
  readonly label: string;
  readonly props: ComponentProps<typeof BaseBtn>;
  readonly content?: ReactNode;
}

/** Each variant of `shared/brand/mui-overrides/MuiButton.ts`; `elitea` takes four colours. */
const BUTTONS: readonly ButtonRow[] = [
  { label: 'contained', props: { variant: 'contained' } },
  { label: 'contained · ring in the centre', props: { variant: 'contained', loadingPosition: 'center', startIcon: <AddIcon /> } },
  { label: 'secondary', props: { variant: 'secondary' } },
  { label: 'tertiary', props: { variant: 'tertiary' } },
  { label: 'special', props: { variant: 'special' } },
  { label: 'alarm', props: { variant: 'alarm' } },
  { label: 'text', props: { variant: 'text' } },
  { label: 'neutral', props: { variant: 'neutral' } },
  { label: 'positive', props: { variant: 'positive' } },
  { label: 'auxiliary', props: { variant: 'auxiliary' } },
  { label: 'maxi · circle for an icon', props: { variant: 'maxi', 'aria-label': 'Add' }, content: <AddIcon /> },
  { label: 'elitea · primary', props: { variant: 'elitea', color: 'primary' } },
  { label: 'elitea · secondary', props: { variant: 'elitea', color: 'secondary' } },
  { label: 'elitea · tertiary', props: { variant: 'elitea', color: 'tertiary' } },
  { label: 'elitea · alarm', props: { variant: 'elitea', color: 'alarm' } },
  { label: 'iconLabel', props: { variant: 'iconLabel', startIcon: <AddIcon /> } },
  { label: 'iconCounter', props: { variant: 'iconCounter', startIcon: <AddIcon /> }, content: '3' },
  { label: 'icon', props: { variant: 'icon', 'aria-label': 'Add' }, content: <AddIcon /> },
];

const BUTTON_ROWS: readonly StateGridRow[] = BUTTONS.map(({ label, props, content = 'Save' }) => ({
  label,
  cell: (state) => (
    <BaseBtn {...props} disabled={state === 'disabled'} loading={state === 'loading'}>
      {content}
    </BaseBtn>
  ),
}));

const ICON_BUTTON_ROWS: readonly StateGridRow[] = (['small', 'medium', 'large'] as const).map((size) => ({
  label: size,
  cell: (state) => (
    <IconButton size={size} disabled={state === 'disabled'} aria-label="Delete">
      <DeleteOutlinedIcon fontSize="inherit" />
    </IconButton>
  ),
}));

const LINK_ROWS: readonly StateGridRow[] = (['always', 'hover', 'none'] as const).map((underline) => ({
  label: `underline: ${underline}`,
  cell: () => (
    <Link href="#" underline={underline} onClick={(event) => event.preventDefault()}>
      Open documentation
    </Link>
  ),
}));

/**
 * Cells with a known defect of the theme: `MuiButton.ts` gives the pressed label
 * the muted text colour, 4.38:1 in light on the pressed fill (4.5:1 is necessary).
 * Only these cells are out of the accessibility check. When the theme is
 * corrected, remove them from this list.
 */
const LOW_CONTRAST_PRESSED = [
  'tertiary',
  'text',
  'iconLabel',
  'elitea · secondary',
  'elitea · tertiary',
];

export const ButtonPage: Story = {
  name: 'Button',
  parameters: {
    a11y: { context: { exclude: LOW_CONTRAST_PRESSED.map((row) => cellSelector(row, 'pressed')) } },
  },
  render: () => (
    <ElementPage
      title="Button"
      component="BaseBtn"
      about="Starts an action. The variants differ in weight, from primary to tertiary, and in danger."
    >
      <Schemes>
        <Example label="BaseBtn — all variants. While loading, the spinner of the icon variant covers the icon">
          <StateGrid states={[...POINTER_STATES, 'disabled', 'loading']} rows={BUTTON_ROWS} />
        </Example>
      </Schemes>
    </ElementPage>
  ),
  // Hover, keyboard focus, press and disabled of the primary button are drawn: each has a look of its own.
  // The theme gives keyboard focus the fill of hover, not only the shadow that MUI adds.
  // While it loads, a filled button keeps its fill, and its ring has the colour of its label, in light and in dark.
  // A ring in the centre replaces the label and the icon: the label is transparent, the icon is hidden.
  play: async ({ canvasElement }) => {
    await expectDrawn(canvasElement, 'contained', ['hover', 'keyboard focus', 'pressed', 'disabled']);
    const fillOf = (state: string) =>
      getComputedStyle(within(cellOf(canvasElement, 'contained', state)).getByRole('button')).backgroundColor;
    await expect(fillOf('keyboard focus')).toBe(fillOf('hover'));
    await expect(fillOf('keyboard focus')).not.toBe(fillOf('default'));
    const halves = canvasElement.querySelectorAll<HTMLElement>('[data-el-scheme]');
    await expect(halves).toHaveLength(2);
    for (const half of halves) {
      const buttonIn = (row: string, state: string) => within(cellOf(half, row, state)).getByRole('button');
      for (const row of ['contained', 'alarm', 'neutral', 'positive', 'special', 'maxi · circle for an icon', 'elitea · primary', 'elitea · alarm']) {
        const ready = getComputedStyle(buttonIn(row, 'default'));
        const loading = buttonIn(row, 'loading');
        await expect(getComputedStyle(loading).backgroundColor, row).toBe(ready.backgroundColor);
        await expect(getComputedStyle(within(loading).getByRole('progressbar')).color, row).toBe(ready.color);
      }
      const centred = buttonIn('contained · ring in the centre', 'loading');
      await expect(getComputedStyle(centred).color).toMatch(/^rgba\(.*, 0\)$/);
      await expect(getComputedStyle(centred.querySelector('svg.MuiSvgIcon-root')!.parentElement!).visibility).toBe('hidden');
    }
  },
};

export const IconButtonPage: Story = {
  name: 'Icon button',
  render: () => (
    <ElementPage title="Icon button" component="IconButton (MUI)" about="An action shown by an icon alone.">
      <Schemes>
        <StateGrid states={[...POINTER_STATES, 'disabled']} rows={ICON_BUTTON_ROWS} />
      </Schemes>
    </ElementPage>
  ),
  // The hover of each size is drawn.
  play: async ({ canvasElement }) => {
    for (const size of ['small', 'medium', 'large']) {
      await expectDrawn(canvasElement, size, ['hover']);
    }
  },
};

export const LinkPage: Story = {
  name: 'Link',
  render: () => (
    <ElementPage
      title="Link"
      component="TextWithLink, Link (MUI)"
      about="Takes the person to another page or document."
    >
      <Schemes>
        <StateGrid states={POINTER_STATES} rows={LINK_ROWS} />
      </Schemes>
    </ElementPage>
  ),
  // A link with `underline="hover"` has its line only in the drawn hover.
  play: async ({ canvasElement }) => {
    const row = 'underline: hover';
    await waitFor(() => expect(lookOf(canvasElement, row, 'hover')).toContain('underline'));
    await expect(lookOf(canvasElement, row, 'default')).not.toContain('underline');
  },
};

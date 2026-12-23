import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fireEvent, userEvent, waitFor, within } from 'storybook/test';

import { DiagramViewport } from '.';

/** A drawing with a size of its own, in the colour of the text. The part takes each diagram as `children`. */
const drawing = (
  <Box
    component="svg"
    viewBox="0 0 400 160"
    sx={{ display: 'block', width: '100%', fill: 'none', stroke: 'currentColor' }}
  >
    <rect x="20" y="50" width="120" height="60" rx="8" />
    <rect x="260" y="50" width="120" height="60" rx="8" />
    <path d="M140 80h112m-10-8 10 8-10 8" />
  </Box>
);

const meta = {
  title: 'shared/ui/DiagramViewport',
  component: DiagramViewport,
  parameters: { a11y: { test: 'error' } },
  args: { label: 'Request flow', children: drawing, 'data-testid': 'viewport' },
} satisfies Meta<typeof DiagramViewport>;

export default meta;
type Story = StoryObj<typeof meta>;

const transformOf = (surface: HTMLElement) => within(surface).getByTestId('diagram-content').style.transform;

export const Default: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('toolbar', { name: 'Diagram controls' })).toBeVisible();
    await expect(canvas.getByTestId('diagram-zoom-level')).toHaveTextContent('100%');
    await expect(canvas.getByRole('application', { name: 'Request flow' })).toBeVisible();
  },
};

/** The buttons change the level. Fit returns to the whole diagram. */
export const ZoomedFromTheToolbar: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const level = canvas.getByTestId('diagram-zoom-level');
    await userEvent.click(canvas.getByRole('button', { name: 'Zoom out (−)' }));
    await expect(level).toHaveTextContent('83%');
    await userEvent.click(canvas.getByRole('button', { name: 'Fit (0)' }));
    await expect(level).toHaveTextContent('100%');
    await userEvent.click(canvas.getByRole('button', { name: 'Zoom in (+)' }));
    await userEvent.click(canvas.getByRole('button', { name: 'Zoom in (+)' }));
    await expect(level).toHaveTextContent('144%');
  },
};

/** The surface is one stop after the four buttons. Its keys zoom, move and fit the diagram. */
export const ByKeyboard: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    for (const name of ['Zoom out (−)', 'Zoom in (+)', 'Fit (0)', 'Fullscreen (F)']) {
      await userEvent.tab();
      await expect(canvas.getByRole('button', { name })).toHaveFocus();
    }
    const surface = canvas.getByRole('application', { name: 'Request flow' });
    await userEvent.tab();
    await expect(surface).toHaveFocus();
    await userEvent.keyboard('++');
    await expect(canvas.getByTestId('diagram-zoom-level')).toHaveTextContent('144%');
    const zoomed = transformOf(surface);
    await userEvent.keyboard('{ArrowRight}');
    await expect(transformOf(surface)).not.toBe(zoomed);
    await userEvent.keyboard('0');
    await expect(canvas.getByTestId('diagram-zoom-level')).toHaveTextContent('100%');
  },
};

/** Ctrl or ⌘ with the wheel zooms. The wheel alone scrolls the page. */
export const ZoomedByWheel: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const surface = canvas.getByRole('application', { name: 'Request flow' });
    // `fireEvent` returns false when the part keeps the event from the browser.
    await expect(fireEvent.wheel(surface, { deltaY: -100 })).toBe(true);
    await expect(canvas.getByTestId('diagram-zoom-level')).toHaveTextContent('100%');
    await expect(fireEvent.wheel(surface, { deltaY: -100, ctrlKey: true })).toBe(false);
    await waitFor(() => expect(canvas.getByTestId('diagram-zoom-level')).toHaveTextContent('120%'));
  },
};

/** The same diagram and controls in a dialog. Escape closes it. */
export const Fullscreen: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const body = within(canvasElement.ownerDocument.body);
    // A click on the drawing puts the focus on the surface, and its keys work.
    const surface = canvas.getByRole('application', { name: 'Request flow' });
    await userEvent.click(surface);
    await expect(surface).toHaveFocus();
    await userEvent.keyboard('f');
    const dialog = await body.findByRole('dialog', { name: 'Request flow' });
    await expect(within(dialog).getByRole('button', { name: 'Exit fullscreen' })).toBeInTheDocument();
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(body.queryByRole('dialog')).not.toBeInTheDocument());
    // Open it again: the picture of this story is the dialog.
    await userEvent.click(canvas.getByRole('button', { name: 'Fullscreen (F)' }));
    const again = await body.findByRole('dialog', { name: 'Request flow' });
    await waitFor(() => expect(again).toBeVisible());
  },
};

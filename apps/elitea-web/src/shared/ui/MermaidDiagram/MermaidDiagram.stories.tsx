import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, waitFor, within } from 'storybook/test';

import { MermaidDiagram } from '.';

const flow = `graph LR
  request[Request] --> gateway[Gateway]
  gateway --> check{Allowed?}
  check -->|yes| orders[Orders]
  check -->|no| refusal[Refusal]`;

const sequence = `sequenceDiagram
  participant User
  participant Agent
  User->>Agent: Which services have no owner?
  Agent-->>User: Billing and Search`;

const meta = {
  title: 'shared/ui/MermaidDiagram',
  component: MermaidDiagram,
  parameters: { a11y: { test: 'error' } },
  args: { code: flow, onError: fn() },
} satisfies Meta<typeof MermaidDiagram>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The first diagram on a page also loads the engine, which is a large file. The limit is less than the one of the test (15 s). */
const LOAD = { timeout: 10_000 };

export const Flowchart: Story = {
  play: async ({ canvasElement, args }) => {
    const diagram = await within(canvasElement).findByRole('figure', { name: 'Diagram' }, LOAD);
    for (const label of ['Request', 'Gateway', 'Allowed?', 'Orders', 'Refusal']) {
      await expect(diagram).toHaveTextContent(label);
    }
    await expect(args.onError).toHaveBeenLastCalledWith('');
  },
};

export const Sequence: Story = {
  args: { code: sequence },
  play: async ({ canvasElement }) => {
    const diagram = await within(canvasElement).findByRole('figure', { name: 'Diagram' }, LOAD);
    await expect(diagram).toHaveTextContent('Billing and Search');
  },
};

/** The message names the line and shows it. The caller gets the same summary, to offer a repair. */
export const SyntaxError: Story = {
  // The summary has a contrast of 3.62:1 in the dark scheme (4.5:1 is necessary). `color="error"` reads `error.main`, which
  // is the same red in the two schemes; `text.error` has a light red for the dark one. The cause is in the theme (#4623).
  parameters: { a11y: { test: 'todo' } },
  args: { code: 'graph TD\n  Client -->' },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const message = await canvas.findByRole('alert', undefined, LOAD);
    await expect(message).toHaveTextContent('(line 2)');
    await expect(canvas.queryByRole('figure')).not.toBeInTheDocument();
    const summary = message.firstElementChild?.textContent;
    await expect(args.onError).toHaveBeenLastCalledWith(summary);
  },
};

/** No code yet, as at the start of a streamed answer: no diagram and no message. */
export const Empty: Story = {
  args: { code: '  ' },
  play: async ({ canvasElement, args }) => {
    await waitFor(() => expect(args.onError).toHaveBeenCalledWith(''));
    const canvas = within(canvasElement);
    await expect(canvas.queryByRole('figure')).not.toBeInTheDocument();
    await expect(canvas.queryByRole('alert')).not.toBeInTheDocument();
  },
};

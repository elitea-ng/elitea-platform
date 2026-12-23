import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import hostPage from '../../../../public/preview-sandbox.html?raw';

import { IsolatedHtmlPreview } from '.';

/** The previewed file tells the story what it sees: its own heading. */
const report = `<h1>Weekly report</h1><p>Two services have no owner.</p>
<script>parent.postMessage({ preview: document.querySelector('h1').textContent }, '*')</script>`;

const tooLarge = 'a'.repeat(2 * 1024 * 1024 + 1);

const said: unknown[] = [];

/** The web server gives the host page of the sandbox. Storybook has no such server, so the frame gets the same file as data. */
function serveHostPage(): () => void {
  const frame = HTMLIFrameElement.prototype;
  frame.setAttribute = function setAttribute(this: HTMLIFrameElement, name: string, value: string) {
    const isHostPage = name === 'src' && value === '/app/preview-sandbox.html';
    Element.prototype.setAttribute.call(
      this,
      name,
      isHostPage ? `data:text/html,${encodeURIComponent(hostPage)}` : value,
    );
  };
  const listen = (event: MessageEvent<unknown>) => {
    if (typeof event.data === 'object' && event.data !== null && 'preview' in event.data) said.push(event.data);
  };
  said.length = 0;
  window.addEventListener('message', listen);
  return () => {
    window.removeEventListener('message', listen);
    // The method of `Element` is visible again.
    Reflect.deleteProperty(frame, 'setAttribute');
  };
}

const meta = {
  title: 'shared/ui/IsolatedHtmlPreview',
  component: IsolatedHtmlPreview,
  beforeEach: serveHostPage,
  parameters: { a11y: { test: 'error' } },
  args: {
    html: report,
    title: 'Weekly report',
    onDownload: fn(),
  },
} satisfies Meta<typeof IsolatedHtmlPreview>;

export default meta;
type Story = StoryObj<typeof meta>;

/**
 * The file runs in a sandboxed frame. The `sandbox` value is the guard: `allow-same-origin` would give the file the origin
 * of the page. The story does not check the origin itself, because the host page is a `data:` document here.
 */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const frame = within(canvasElement).getByTitle('Weekly report');
    await expect(frame).toHaveAttribute('sandbox', 'allow-scripts');
    await waitFor(() => expect(said.at(-1)).toEqual({ preview: 'Weekly report' }), { timeout: 10_000 });
  },
};

/** Over the limit of 2 MiB: no preview. The download is the way to the file, also by keyboard. */
export const TooLarge: Story = {
  // Not in `args`: the Controls panel would show all of the text.
  render: (args) => <IsolatedHtmlPreview {...args} html={tooLarge} />,
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText(/^HTML preview is limited to 2 MiB\./)).toBeVisible();
    await expect(canvas.queryByTitle('Weekly report')).not.toBeInTheDocument();
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Download HTML' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onDownload).toHaveBeenCalledTimes(1);
  },
};

export const EmptyFile: Story = {
  args: { html: '' },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByText('The HTML file is empty and cannot be previewed.')).toBeVisible();
  },
};

/** The file has a zero byte, so it is not text. */
export const NotText: Story = {
  args: { html: 'PK\0\0' },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByText('Unsupported binary payload for HTML preview.')).toBeVisible();
  },
};

/** The caller gives no download, so the message stands alone. */
export const WithoutDownload: Story = {
  render: ({ title }) => <IsolatedHtmlPreview html="" title={title} />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('The HTML file is empty and cannot be previewed.')).toBeVisible();
    await expect(canvas.queryByRole('button')).not.toBeInTheDocument();
  },
};

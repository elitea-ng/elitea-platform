import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, spyOn, userEvent, waitFor, within } from 'storybook/test';

import { setNativeTransport } from '@/shared/api/nativeTransport';
import { resetConfigForTests } from '@/shared/config/get-config';
import { CONFIG_KEYS } from '@/shared/config/schema';
import trace from '@/shared/lib/fixtures/code-debug-public-trace.json';
import snapshot from '@/shared/lib/fixtures/code-debug-snapshot.json?raw';

import { CodeDebugArtifact, CodeDebugTraceArtifact } from './CodeDebugArtifact';

const committed = trace.first_attempt_history.metadata.code_debug_v1;
const notExported = trace.retry_current_warning.metadata.code_debug_v1;

/** The storage, with no server: each read of the artifact gets `answer`, through the transport seam of the desktop app. */
function serveArtifact(answer: () => Promise<Response>): () => void {
  const page = window as unknown as Record<string, unknown>;
  const previous = page['elitea_ui_config'];
  // The read needs a full config, and uses only the address of the server.
  const anyValue = Object.fromEntries(CONFIG_KEYS.map((key) => [key, 'story']));
  page['elitea_ui_config'] = { ...anyValue, vite_server_url: '/api/v2' };
  resetConfigForTests();
  setNativeTransport({
    accessToken: () => Promise.resolve(undefined),
    refresh: () => Promise.resolve('unavailable'),
    signOut: () => undefined,
    fetch: answer,
  });
  return () => {
    setNativeTransport(undefined);
    if (previous === undefined) Reflect.deleteProperty(page, 'elitea_ui_config');
    else page['elitea_ui_config'] = previous;
    resetConfigForTests();
  };
}

const meta = {
  title: 'shared/ui/CodeDebugArtifact',
  component: CodeDebugArtifact,
  parameters: { a11y: { test: 'error' } },
  args: { value: committed, projectId: '00000007-0000-4000-8001-000000000000', scopeKey: 'story' },
} satisfies Meta<typeof CodeDebugArtifact>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Code debug · run · attempt 1')).toBeVisible();
    await expect(canvas.getByText(/^148 bytes · SHA-256 f3fd6aa1/)).toBeVisible();
    await expect(canvas.getByRole('button', { name: 'Download verified snapshot' })).toBeEnabled();
  },
};

/** The bytes agree with the reference, so the browser saves the file. */
export const DownloadsByKeyboard: Story = {
  beforeEach: () => serveArtifact(() => Promise.resolve(new Response(snapshot))),
  play: async ({ canvasElement }) => {
    const saved: string[] = [];
    // The test keeps the name of the file in place of a real download.
    const click = spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function click(
      this: HTMLAnchorElement,
    ) {
      saved.push(this.download);
    });
    try {
      await userEvent.tab();
      await expect(within(canvasElement).getByRole('button', { name: 'Download verified snapshot' })).toHaveFocus();
      await userEvent.keyboard('{Enter}');
      await waitFor(() => expect(saved).toEqual(['code-debug-attempt-1.json']));
    } finally {
      click.mockRestore();
    }
    await expect(within(canvasElement).queryByRole('alert')).not.toBeInTheDocument();
  },
};

/** The read is in progress: a second click is not possible. */
export const Verifying: Story = {
  beforeEach: () => serveArtifact(() => new Promise<Response>(() => undefined)),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByRole('button', { name: 'Download verified snapshot' }));
    await expect(await canvas.findByRole('button', { name: 'Verifying...' })).toBeDisabled();
  },
};

export const AccessDenied: Story = {
  beforeEach: () => serveArtifact(() => Promise.resolve(new Response(null, { status: 403 }))),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByRole('button', { name: 'Download verified snapshot' }));
    await expect(await canvas.findByRole('alert')).toHaveTextContent('Access is denied.');
  },
};

/** The stored bytes are not the ones of the reference: no file. */
export const ChangedBytes: Story = {
  beforeEach: () => serveArtifact(() => Promise.resolve(new Response(snapshot.replace('hello', 'HELLO')))),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByRole('button', { name: 'Download verified snapshot' }));
    await expect(await canvas.findByRole('alert')).toHaveTextContent('The artifact bytes do not match this reference.');
  },
};

export const ExportDenied: Story = {
  args: { value: { ...notExported, status: 'denied' } },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('status')).toHaveTextContent('The Code debug export was denied.');
    await expect(canvas.queryByRole('button')).not.toBeInTheDocument();
  },
};

export const ExportUnavailable: Story = {
  args: { value: { ...notExported, status: 'unavailable' } },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('status')).toHaveTextContent('The Code debug artifact is unavailable.');
    await expect(canvas.queryByRole('button')).not.toBeInTheDocument();
  },
};

/** The artifact is of another project than the one on screen. */
export const OtherProject: Story = {
  args: { projectId: '00000008-0000-4000-8001-000000000000' },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('status')).toHaveTextContent('does not match the selected project');
    await expect(canvas.queryByRole('button')).not.toBeInTheDocument();
  },
};

/** The two copies in a trace step do not agree, so the reference is not used. */
export const InvalidReferenceInATrace: Story = {
  render: ({ projectId, scopeKey }) => {
    const attrs = structuredClone(trace.first_attempt_history);
    attrs.tool_meta.metadata.code_debug_v1.attempt = 2;
    return <CodeDebugTraceArtifact attrs={attrs} projectId={projectId} scopeKey={scopeKey} />;
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('status')).toHaveTextContent('The Code debug reference is invalid.');
    await expect(canvas.queryByRole('button')).not.toBeInTheDocument();
  },
};

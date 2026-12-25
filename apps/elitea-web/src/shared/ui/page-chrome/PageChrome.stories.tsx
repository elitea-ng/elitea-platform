import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { PageChromeProvider, PageCrumbFallback, usePageCrumbs, useShellCrumbs, type PageCrumb } from '.';

const crumbs: readonly PageCrumb[] = [{ label: 'Research helper', to: '/agents/00000007-0000-4000-8001-000000000000' }, { label: 'Run history' }];

/** A page that names itself, as an editor or an archive does. */
function Page() {
  usePageCrumbs(crumbs);
  return (
    <>
      <PageCrumbFallback title="Run history" />
      <Typography variant="bodyMedium">The content of the page.</Typography>
    </>
  );
}

/** The title row of a shell, cut to what the parts give it: the section, then the crumbs of the page. */
function ShellTitle() {
  const page = useShellCrumbs();
  const labels = ['Agents', ...page.map(({ label }) => label)];
  return (
    <Typography component="h1" variant="headingMedium">
      {labels.join(' / ')}
    </Typography>
  );
}

function Demo({ shell }: { readonly shell: boolean }): ReactNode {
  if (!shell) return <Page />;
  return (
    <PageChromeProvider>
      <ShellTitle />
      <Page />
    </PageChromeProvider>
  );
}

const meta = {
  title: 'shared/ui/PageChrome',
  component: Demo,
  parameters: { a11y: { test: 'error' } },
} satisfies Meta<typeof Demo>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The shell draws the title, so the page draws none: one heading on the screen. */
export const InsideAShell: Story = {
  args: { shell: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    // The page registers its crumbs in an effect, so the shell shows its section alone first.
    await canvas.findByRole('heading', { level: 1, name: 'Agents / Research helper / Run history' });
    await expect(canvas.getAllByRole('heading', { level: 1 })).toHaveLength(1);
  },
};

/** No shell around the page (the desktop Settings dialog): the page draws its own heading. */
export const WithoutAShell: Story = {
  args: { shell: false },
  play: async ({ canvasElement }) => {
    const headings = within(canvasElement).getAllByRole('heading', { level: 1 });
    await expect(headings).toHaveLength(1);
    await expect(headings[0]).toHaveTextContent('Run history');
  },
};

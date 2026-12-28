import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { SourceChipList, type SourceChipModel } from '.';

const openEntity = fn();

const wikiPage: SourceChipModel = {
  id: 'wiki',
  kind: 'wiki',
  label: 'Release process',
  href: '/deepwiki/00000001-0000-4000-8001-000000000000?page=release',
  internal: true,
};
const codeFile: SourceChipModel = {
  id: 'code',
  kind: 'code',
  label: 'release.go',
  tooltip: 'services/build/release.go',
  href: 'https://github.com/example/build/blob/main/release.go',
};
const entity: SourceChipModel = { id: 'entity', kind: 'entity', label: 'Build service', onClick: openEntity };
const documentFile: SourceChipModel = {
  id: 'document',
  kind: 'document',
  label: 'Checklist.docx',
  tooltip: 'Team files / Release / Checklist.docx',
};

const meta = {
  title: 'shared/ui/SourceChipList',
  component: SourceChipList,
  parameters: { a11y: { test: 'error' } },
  args: { sources: [wikiPage, codeFile, entity, documentFile] },
  beforeEach: () => {
    openEntity.mockClear();
  },
} satisfies Meta<typeof SourceChipList>;

export default meta;
type Story = StoryObj<typeof meta>;

/** A page of this app, a file on another site, a source that acts, and a source with no known place. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Sources')).toBeVisible();
    const inApp = canvas.getByRole('link', { name: 'Release process' });
    await expect(inApp).toHaveAttribute('href', '/deepwiki/00000001-0000-4000-8001-000000000000?page=release');
    await expect(inApp).not.toHaveAttribute('target');
    const external = canvas.getByRole('link', { name: /release\.go$/ });
    await expect(external).toHaveAttribute('target', '_blank');
    await expect(external).toHaveAttribute('rel', 'noopener noreferrer');
    await userEvent.click(canvas.getByRole('button', { name: 'Build service' }));
    await expect(openEntity).toHaveBeenCalledTimes(1);
    await expect(canvas.queryByRole('link', { name: /Checklist/ })).not.toBeInTheDocument();
  },
};

/** A chip with no link takes the focus too, so the full path is not for the mouse only. */
export const PathByKeyboard: Story = {
  args: { sources: [documentFile] },
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.tab();
    await expect(await body.findByRole('tooltip')).toHaveTextContent('Team files / Release / Checklist.docx');
  },
};

/** A source that the user cannot open: the chip is off, the path still shows on hover. */
export const Disabled: Story = {
  args: { sources: [{ ...codeFile, disabled: true }] },
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    const chip = body.getByText('release.go').closest('a');
    await expect(chip).toHaveAttribute('aria-disabled', 'true');
    if (chip?.parentElement == null) throw new Error('the chip has no wrapper');
    await userEvent.hover(chip.parentElement);
    await expect(await body.findByRole('tooltip')).toHaveTextContent('services/build/release.go');
  },
};

export const WithoutCaption: Story = {
  args: { caption: false },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.queryByText('Sources')).not.toBeInTheDocument();
    await expect(canvas.getByRole('link', { name: 'Release process' })).toBeVisible();
  },
};

/** A name longer than the answer is cut, and the chips go to the next line. */
export const LongNames: Story = {
  args: {
    sources: [
      { ...wikiPage, label: 'How we prepare, check and publish a release of the platform' },
      { ...documentFile, label: 'Checklist of the release manager for the last week before a release.docx' },
    ],
  },
  decorators: [
    (Story) => (
      <Box sx={{ width: '18rem' }}>
        <Story />
      </Box>
    ),
  ],
  play: async ({ canvasElement }) => {
    const list = within(canvasElement).getByTestId('source-chip-list');
    await expect(list.scrollWidth).toBeLessThanOrEqual(list.clientWidth);
  },
};

/** An answer with no sources: no row. */
export const NoSources: Story = {
  args: { sources: [] },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).queryByTestId('source-chip-list')).not.toBeInTheDocument();
  },
};

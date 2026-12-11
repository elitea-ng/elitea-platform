import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { BaseBtn } from '../BaseBtn';
import { UnavailableIcon } from '../icons/unavailable-icon';
import { EmptyState, type EmptyStateProps } from '.';

function Frame({ children, narrow = false }: { readonly children: ReactNode; readonly narrow?: boolean }) {
  return (
    <Box data-testid="frame" sx={{ display: 'flex', width: narrow ? '20rem' : '48rem', height: '32rem' }}>
      {children}
    </Box>
  );
}

const twoActions = (createLabel = 'Create skill') => (
  <>
    <BaseBtn variant="special">{createLabel}</BaseBtn>
    <BaseBtn variant="secondary">Browse catalogue</BaseBtn>
  </>
);

interface DemoProps {
  /** One set of props; the union of forms stays out of Storybook's args (as in StatusChip's stories). */
  readonly example: EmptyStateProps;
  readonly narrow?: boolean;
}

/** The empty state in a fixed frame, as the area that holds it would give it room. */
function Demo({ example, narrow = false }: DemoProps) {
  return (
    <Frame narrow={narrow}>
      <EmptyState {...example} />
    </Frame>
  );
}

const meta = {
  title: 'shared/ui/EmptyState',
  component: Demo,
  parameters: { a11y: { test: 'error' }, layout: 'centered' },
  play: async ({ canvasElement }) => {
    const root = within(canvasElement).getByTestId('frame').firstElementChild!;
    const style = getComputedStyle(root);
    const page = root.querySelector('img') !== null;
    await expect(style.gap).toBe('16px');
    await expect(style.paddingTop).toBe('48px');
    await expect(style.paddingBottom).toBe('48px');
    await expect(style.paddingLeft).toBe(page ? '24px' : '48px');
    await expect(style.paddingRight).toBe(page ? '24px' : '48px');
  },
} satisfies Meta<typeof Demo>;

export default meta;
type Story = StoryObj<typeof meta>;

export const PageApplications: Story = {
  args: {
    example: {
      size: 'page',
      art: 'applications',
      title: 'No agents yet',
      description: 'Agents you create appear here.',
      actions: twoActions('Create agent'),
    },
  },
};

export const PageSkills: Story = {
  args: {
    example: {
      size: 'page',
      art: 'skills',
      title: 'No skills yet',
      description: 'Skills you create appear here.',
      actions: twoActions(),
    },
  },
};

export const PageCredentials: Story = {
  args: {
    example: {
      size: 'page',
      art: 'credentials',
      title: 'No credentials yet',
      description: 'Credentials you add appear here.',
      actions: twoActions('Add credential'),
    },
  },
};

export const PageWithoutActions: Story = {
  args: { example: { size: 'page', title: 'No agents yet', description: 'Agents you create appear here.' } },
};

export const SectionWithIcon: Story = {
  play: async ({ canvasElement }) => {
    const root = within(canvasElement).getByTestId('frame').firstElementChild!;
    const icon = root.querySelector('svg')!;
    const probe = canvasElement.ownerDocument.createElement('span');
    probe.style.color = 'var(--el-palette-role-textMuted)';
    root.append(probe);
    const expectedColor = getComputedStyle(probe).color;
    probe.remove();
    await expect(getComputedStyle(icon).color).toBe(expectedColor);
    await expect(getComputedStyle(icon).width).toBe('32px');
    await expect(getComputedStyle(icon).height).toBe('32px');
  },
  args: {
    example: {
      icon: <UnavailableIcon />,
      description: 'No files in this bucket',
      actions: (
        <BaseBtn variant="elitea" color="secondary">
          Upload files
        </BaseBtn>
      ),
    },
  },
};

export const SectionWithTitle: Story = {
  args: { example: { title: 'No files yet', description: 'Files you upload appear here.' } },
};

export const SectionLongDescription: Story = {
  args: {
    example: {
      title: 'No files yet',
      description:
        'Files you upload to this bucket appear here. You can upload documents, images, and other files for your agents to use.',
    },
  },
};

export const SectionTwoActions: Story = {
  args: { example: { title: 'No skills yet', description: 'Skills you create appear here.', actions: twoActions() } },
};

export const NarrowActionsWrap: Story = {
  args: {
    example: { title: 'No skills yet', description: 'Skills you create appear here.', actions: twoActions() },
    narrow: true,
  },
  play: async ({ canvasElement }) => {
    const buttons = within(canvasElement).getAllByRole('button');
    await expect(buttons[1]!.getBoundingClientRect().top).toBeGreaterThan(buttons[0]!.getBoundingClientRect().bottom);
  },
};

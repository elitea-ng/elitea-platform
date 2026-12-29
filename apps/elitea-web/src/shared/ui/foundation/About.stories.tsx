import type { ReactNode } from 'react';

import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { BrandPage, Ink } from '@/test/foundation/Page';

/** What the foundation pages show, and how to read them. */
const meta = {
  title: 'Foundation/About',
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

const sectionSx: SxProps<Theme> = { mt: 3, maxWidth: 760 };
const listSx: SxProps<Theme> = { my: 1, paddingInlineStart: 3 };

function Section({ title, points }: { readonly title: string; readonly points: readonly ReactNode[] }) {
  return (
    <Box component="section" aria-label={title} sx={sectionSx}>
      <Ink variant="headingSmall">{title}</Ink>
      <Box component="ul" sx={listSx}>
        {points.map((point, index) => (
          <li key={index}>
            <Ink>{point}</Ink>
          </li>
        ))}
      </Box>
    </Box>
  );
}

export const AboutPage: Story = {
  name: 'About',
  render: () => (
    <BrandPage
      title="Foundation"
      lead="The look of the web app: colours, typography, spacing and the elements that screens are built from. The code and the theme of the app draw each page, so a page shows what the product shows."
    >
      <Section
        title="What is here"
        points={[
          'Colours, Typography, and Spacing, radius, shadow: the brand itself, with the values the theme uses.',
          'Page and layout, Actions, Fields and selection, Messages and states, Dialogs and menus, Data: the elements, in all their variants and states.',
          'The stories of each component are next to the component in the code, for example shared/ui/BaseBtn.',
        ]}
      />
      <Section
        title="How to read an element page"
        points={[
          'The line under the title names the component in code and says what it is for.',
          'Each block shows the same content twice: the light theme, then the dark one, side by side or one under the other.',
          'States go across: default, hover, keyboard focus, pressed, then disabled, error and others. For a wide element, such as a field, states go down and variants go across.',
          'Hover, focus and pressed are drawn in advance, no pointer needed. A state that looks like the default has no look of its own in the theme.',
          'Icon buttons, tabs and close buttons show keyboard focus in the app as a pulsing circle, which is not drawn here.',
          'Dialogs, side panels, menus, tooltips and toasts are shown open inside their block.',
        ]}
      />
    </BrandPage>
  ),
  // The two sections a reader starts from, each with its points.
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('heading', { level: 1, name: 'Foundation' })).toBeVisible();
    for (const [name, points] of [
      ['What is here', 3],
      ['How to read an element page', 6],
    ] as const) {
      await expect(within(canvas.getByRole('region', { name })).getAllByRole('listitem')).toHaveLength(points);
    }
  },
};

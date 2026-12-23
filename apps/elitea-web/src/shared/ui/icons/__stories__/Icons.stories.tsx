import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import type { SvgIconComponent } from '../svg-icon.types';

/**
 * Every icon module of the folder above, found as `icons.smoke.test.tsx` finds them: a new icon joins the gallery on its
 * own. The story is not next to them, because that test takes each `.tsx` file there for an icon.
 */
const modules = import.meta.glob<Record<string, SvgIconComponent>>('../*.tsx', { eager: true });

const icons = Object.values(modules)
  .flatMap((module) => Object.entries(module))
  .sort(([a], [b]) => a.localeCompare(b));

/** The whole icon set with the name to import. */
function Gallery() {
  return (
    <Box
      component="ul"
      sx={{
        display: 'grid',
        gridTemplateColumns: 'repeat(auto-fill, minmax(12rem, 1fr))',
        gap: 2,
        listStyle: 'none',
        p: 0,
      }}
    >
      {icons.map(([name, Icon]) => (
        <Box component="li" key={name} sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
          <Icon aria-hidden="true" width="1.25rem" height="1.25rem" />
          <Typography variant="bodySmall">{name}</Typography>
        </Box>
      ))}
    </Box>
  );
}

const meta = {
  title: 'shared/ui/Icons',
  component: Gallery,
  parameters: { a11y: { test: 'error' } },
} satisfies Meta<typeof Gallery>;

export default meta;
type Story = StoryObj<typeof meta>;

export const AllIcons: Story = {
  play: async ({ canvasElement }) => {
    const items = within(canvasElement).getAllByRole('listitem');
    await expect(items).toHaveLength(icons.length);
    for (const item of items) {
      const box = item.querySelector('svg')?.getBoundingClientRect();
      await expect(box?.width, item.textContent).toBeGreaterThan(0);
    }
  },
};

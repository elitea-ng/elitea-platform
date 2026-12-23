import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { BRAND_PACK_GLOBAL, DEFAULT_BRAND_PACK } from '@/shared/brand';

import { BrandLogoFull, BrandLogoMark } from '.';

const page = window as unknown as Record<string, unknown>;

/** The artwork of a client's own pack, small enough to live in the story. */
const CLIENT_LOGO = `data:image/svg+xml,${encodeURIComponent(
  '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><circle cx="16" cy="16" r="14" fill="orange"/></svg>',
)}`;

/** A deployment that serves its own pack: another product name, another logo. */
function serveClientPack(): () => void {
  const before = page[BRAND_PACK_GLOBAL];
  page[BRAND_PACK_GLOBAL] = {
    ...DEFAULT_BRAND_PACK,
    product: { ...DEFAULT_BRAND_PACK.product, name: 'Acme Assistant' },
    assets: { ...DEFAULT_BRAND_PACK.assets, logoFull: CLIENT_LOGO, logoMark: CLIENT_LOGO },
  };
  return () => {
    if (before === undefined) delete page[BRAND_PACK_GLOBAL];
    else page[BRAND_PACK_GLOBAL] = before;
  };
}

const meta = {
  title: 'shared/ui/BrandLogo',
  component: BrandLogoMark,
  parameters: { a11y: { test: 'error' } },
  args: { style: { width: '2rem', height: '2rem' } },
} satisfies Meta<typeof BrandLogoMark>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Mark: Story = {
  play: async ({ canvasElement }) => {
    const logo = within(canvasElement).getByTestId('brand-logo-mark');
    await expect(logo.tagName.toLowerCase()).toBe('svg');
    await expect(getComputedStyle(logo).width).toBe('32px');
  },
};

export const Full: Story = {
  args: { style: { height: '1.75rem', width: 'auto' } },
  render: (args) => <BrandLogoFull {...args} />,
  play: async ({ canvasElement }) => {
    const logo = within(canvasElement).getByTestId('brand-logo-full');
    await expect(logo.tagName.toLowerCase()).toBe('svg');
    await expect(getComputedStyle(logo).height).toBe('28px');
  },
};

/** The client's image takes the place of the compiled logo, and the product name is its text. */
export const ClientMark: Story = {
  beforeEach: serveClientPack,
  play: async ({ canvasElement }) => {
    const logo = within(canvasElement).getByRole('img', { name: 'Acme Assistant' });
    await expect(logo).toHaveAttribute('src', CLIENT_LOGO);
  },
};

export const ClientFull: Story = {
  beforeEach: serveClientPack,
  args: { style: { height: '1.75rem', width: 'auto' } },
  render: (args) => <BrandLogoFull {...args} />,
  play: async ({ canvasElement }) => {
    const logo = within(canvasElement).getByRole('img', { name: 'Acme Assistant' });
    await expect(logo).toHaveAttribute('data-testid', 'brand-logo-full');
  },
};
